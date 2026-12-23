package query

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
	"minio-downloader/internal/pg"
	"minio-downloader/internal/sqlite"
)

// Service 提供 PG SQL 只读预览与流式固化为 SQLite 清单服务。
type Service struct {
	pgClient    *pg.Client
	minioClient *minioext.Client
	store       *sqlite.Store
}

// NewService 创建查询工作台服务。
func NewService(pgClient *pg.Client, minioClient *minioext.Client, store *sqlite.Store) *Service {
	return &Service{
		pgClient:    pgClient,
		minioClient: minioClient,
		store:       store,
	}
}

// Preview 在只读事务下执行 SQL 预览，返回强类型列+行矩阵、契约检查与配额/全量预估。
func (s *Service) Preview(ctx context.Context, req model.SqlPreviewRequest) (model.SqlPreviewResult, error) {
	start := time.Now()
	cleanSQL, err := ValidateReadOnlySQL(req.SQLText)
	if err != nil {
		return model.SqlPreviewResult{}, err
	}

	page := req.Page
	if page < 1 {
		page = 1
	}
	pageSize := req.PageSize
	if pageSize < 1 {
		pageSize = 50
	} else if pageSize > 500 {
		pageSize = 500
	}
	offset := (page - 1) * pageSize

	tx, err := s.pgClient.BeginReadOnlyTx(ctx, 30)
	if err != nil {
		return model.SqlPreviewResult{}, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	limiter := NewQuotaLimiter(req.Quota)
	// 若启用了配额截断器，则采用流式读取精准模拟截断后的结果集与分页切片
	if limiter.HasAnyLimit() {
		return s.previewWithQuota(ctx, tx, cleanSQL, req.Quota, page, pageSize, start)
	}

	wrappedSQL := fmt.Sprintf("SELECT * FROM (%s) AS _sub LIMIT $1 OFFSET $2", cleanSQL)
	rows, err := tx.Query(ctx, wrappedSQL, pageSize, offset)
	if err != nil {
		return model.SqlPreviewResult{}, fmt.Errorf("执行 SQL 预览失败: %w", err)
	}
	defer rows.Close()

	descs := rows.FieldDescriptions()
	colNames := make([]string, len(descs))
	for i, fd := range descs {
		colNames[i] = string(fd.Name)
	}
	contract := CheckContractColumns(colNames)
	columns := make([]model.SqlPreviewColumn, len(descs))
	for i, fd := range descs {
		columns[i] = model.SqlPreviewColumn{
			Name:         string(fd.Name),
			DataType:     pgOIDToTypeName(fd.DataTypeOID),
			ContractRole: contract.Roles[i],
		}
	}

	matrix := make([][]model.SqlPreviewCell, 0, pageSize)
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return model.SqlPreviewResult{}, fmt.Errorf("读取行数据失败: %w", err)
		}
		rowCells := make([]model.SqlPreviewCell, len(vals))
		for i, v := range vals {
			rowCells[i] = formatPreviewCell(v)
		}
		matrix = append(matrix, rowCells)
	}
	if err := rows.Err(); err != nil {
		return model.SqlPreviewResult{}, err
	}

	result := model.SqlPreviewResult{
		Columns:             columns,
		Rows:                matrix,
		MissingRequiredCols: contract.MissingRequiredCols,
		ContractValid:       contract.Valid,
		EstimatedTotalRows:  int64(len(matrix)),
		ElapsedMs:           time.Since(start).Milliseconds(),
		ExecutedSQL:         cleanSQL,
	}

	if req.WithStats {
		s.fillAggregateStats(ctx, tx, cleanSQL, contract, &result)
	}
	result.ElapsedMs = time.Since(start).Milliseconds()
	return result, nil
}

// previewWithQuota 使用服务端流式游标读取并应用配额截断，返回指定页数据与精确汇总。
func (s *Service) previewWithQuota(
	ctx context.Context,
	tx pgx.Tx,
	cleanSQL string,
	quota model.QuotaOptions,
	page int,
	pageSize int,
	start time.Time,
) (model.SqlPreviewResult, error) {
	rows, err := tx.Query(ctx, cleanSQL)
	if err != nil {
		return model.SqlPreviewResult{}, fmt.Errorf("执行配额预览 SQL 失败: %w", err)
	}
	defer rows.Close()

	descs := rows.FieldDescriptions()
	colNames := make([]string, len(descs))
	for i, fd := range descs {
		colNames[i] = string(fd.Name)
	}
	contract := CheckContractColumns(colNames)
	columns := make([]model.SqlPreviewColumn, len(descs))
	for i, fd := range descs {
		columns[i] = model.SqlPreviewColumn{
			Name:         string(fd.Name),
			DataType:     pgOIDToTypeName(fd.DataTypeOID),
			ContractRole: contract.Roles[i],
		}
	}

	limiter := NewQuotaLimiter(quota)
	startIdx := int64((page - 1) * pageSize)
	endIdx := startIdx + int64(pageSize)
	matrix := make([][]model.SqlPreviewCell, 0, pageSize)

	var acceptedIdx int64
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return model.SqlPreviewResult{}, err
		}
		if quota.SkipEmptyPath && contract.Valid {
			if !hasNonEmptyPathValue(vals, contract) {
				continue
			}
		}
		var rowBytes int64
		if contract.ExpectedSizeIdx >= 0 {
			rowBytes = valueToInt64(vals[contract.ExpectedSizeIdx])
		}
		var rowDur float64
		if contract.DurationIdx >= 0 {
			rowDur = valueToFloat64(vals[contract.DurationIdx])
		}

		decision := limiter.TryAccept(rowBytes, rowDur)
		if decision == QuotaStop {
			break
		}
		if acceptedIdx >= startIdx && acceptedIdx < endIdx {
			rowCells := make([]model.SqlPreviewCell, len(vals))
			for i, v := range vals {
				rowCells[i] = formatPreviewCell(v)
			}
			matrix = append(matrix, rowCells)
		}
		acceptedIdx++
		if decision == QuotaAcceptAndStop {
			break
		}
	}
	// 提前关闭游标后忽略取消型错误
	rows.Close()

	estRows, estBytes, estDur, _ := limiter.Stats()
	return model.SqlPreviewResult{
		Columns:             columns,
		Rows:                matrix,
		MissingRequiredCols: contract.MissingRequiredCols,
		ContractValid:       contract.Valid,
		EstimatedTotalRows:  estRows,
		EstimatedTotalBytes: estBytes,
		EstimatedDuration:   estDur,
		ElapsedMs:           time.Since(start).Milliseconds(),
		ExecutedSQL:         cleanSQL,
	}, nil
}

// fillAggregateStats 对无配额查询聚合总行数、预估总字节与总时长。
func (s *Service) fillAggregateStats(
	ctx context.Context,
	tx pgx.Tx,
	cleanSQL string,
	contract ContractCheckResult,
	out *model.SqlPreviewResult,
) {
	sizeExpr := "0::bigint"
	if contract.ExpectedSizeIdx >= 0 {
		sizeExpr = fmt.Sprintf("COALESCE(SUM(COALESCE(%s, 0)::numeric)::bigint, 0)", pgx.Identifier{contract.Columns[contract.ExpectedSizeIdx]}.Sanitize())
	}
	durExpr := "0::double precision"
	if contract.DurationIdx >= 0 {
		durExpr = fmt.Sprintf("COALESCE(SUM(COALESCE(%s, 0)::double precision), 0)", pgx.Identifier{contract.Columns[contract.DurationIdx]}.Sanitize())
	}
	aggSQL := fmt.Sprintf("SELECT COUNT(1), %s, %s FROM (%s) AS _agg", sizeExpr, durExpr, cleanSQL)
	var totalRows, totalBytes int64
	var totalDur float64
	if err := tx.QueryRow(ctx, aggSQL).Scan(&totalRows, &totalBytes, &totalDur); err == nil {
		out.EstimatedTotalRows = totalRows
		out.EstimatedTotalBytes = totalBytes
		out.EstimatedDuration = totalDur
	}
}

// CommitManifest 流式读取 PG 查询结果，按配额截断并固化到 SQLite manifests + manifest_items。
func (s *Service) CommitManifest(ctx context.Context, req model.CommitManifestRequest) (model.ManifestSummary, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return model.ManifestSummary{}, fmt.Errorf("清单名称不能为空")
	}
	cleanSQL, err := ValidateReadOnlySQL(req.SQLText)
	if err != nil {
		return model.ManifestSummary{}, err
	}

	// 预先拉取 MinIO 桶集合以支撑动态多桶首段剥离
	var bucketLookup minioext.BucketLookup
	if s.minioClient != nil {
		bucketLookup = s.minioClient.BucketLookup(ctx)
	}

	tx, err := s.pgClient.BeginReadOnlyTx(ctx, 180)
	if err != nil {
		return model.ManifestSummary{}, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	rows, err := tx.Query(ctx, cleanSQL)
	if err != nil {
		return model.ManifestSummary{}, fmt.Errorf("执行固化 SQL 失败: %w", err)
	}
	defer rows.Close()

	descs := rows.FieldDescriptions()
	colNames := make([]string, len(descs))
	for i, fd := range descs {
		colNames[i] = string(fd.Name)
	}
	contract := CheckContractColumns(colNames)
	if !contract.Valid {
		return model.ManifestSummary{}, fmt.Errorf("SQL 输出不满足标准列契约，缺失必填列: %s", strings.Join(contract.MissingRequiredCols, ", "))
	}

	quota := req.Quota
	limiter := NewQuotaLimiter(quota)
	manifestID := "man_" + uuid.NewString()
	items := make([]model.ManifestItem, 0, 256)
	seenKeys := make(map[string]struct{})
	seenLocalPaths := make(map[string]string)
	var duplicateSkipped int64
	detectedDataset := strings.TrimSpace(req.DatasetType)

	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return model.ManifestSummary{}, fmt.Errorf("流式读取行数据失败: %w", err)
		}

		epID := strings.TrimSpace(formatPreviewCell(vals[contract.EpisodeIdx]).Text)
		if epID == "" {
			continue
		}

		var rawPath, explicitBucket string
		if contract.BucketIdx >= 0 && contract.MinioPrefixIdx >= 0 {
			explicitBucket = strings.TrimSpace(formatPreviewCell(vals[contract.BucketIdx]).Text)
			rawPath = strings.TrimSpace(formatPreviewCell(vals[contract.MinioPrefixIdx]).Text)
		}
		if rawPath == "" && contract.MinioPathIdx >= 0 {
			rawPath = strings.TrimSpace(formatPreviewCell(vals[contract.MinioPathIdx]).Text)
		}
		if rawPath == "" && quota.SkipEmptyPath {
			continue
		}

		rowDataset := detectedDataset
		if contract.DatasetTypeIdx >= 0 {
			if ds := strings.TrimSpace(formatPreviewCell(vals[contract.DatasetTypeIdx]).Text); ds != "" {
				rowDataset = ds
				if detectedDataset == "" {
					detectedDataset = ds
				}
			}
		}

		defaultBucket := ""
		if rowDataset == model.DatasetGalbotV22 {
			defaultBucket = "rocp-data"
		} else if rowDataset == model.DatasetKupasiV21 {
			defaultBucket = "kupasi-data"
		}

		resolved := minioext.ResolveBucketAndPrefix(minioext.PathResolveInput{
			RawPath:        rawPath,
			ExplicitBucket: explicitBucket,
			DefaultBucket:  defaultBucket,
			EpisodeID:      epID,
			AppendEpisode:  false,
		}, bucketLookup)
		if resolved.Bucket == "" || resolved.Prefix == "" {
			if quota.SkipEmptyPath {
				continue
			}
		}

		dedupKey := resolved.Bucket + "\x00" + resolved.Prefix
		if _, dup := seenKeys[dedupKey]; dup {
			duplicateSkipped++
			continue
		}

		var expectedSize int64
		if contract.ExpectedSizeIdx >= 0 {
			expectedSize = valueToInt64(vals[contract.ExpectedSizeIdx])
		}
		var durSec float64
		if contract.DurationIdx >= 0 {
			durSec = valueToFloat64(vals[contract.DurationIdx])
		}

		decision := limiter.TryAccept(expectedSize, durSec)
		if decision == QuotaStop {
			break
		}

		taskGroup := name
		if contract.TaskGroupIdx >= 0 {
			if tg := strings.TrimSpace(formatPreviewCell(vals[contract.TaskGroupIdx]).Text); tg != "" {
				taskGroup = tg
			}
		}

		var rawParentDir, rawFolderName, rawLocalRel string
		hasParentDir := contract.ParentDirIdx >= 0
		if hasParentDir {
			rawParentDir = strings.TrimSpace(formatPreviewCell(vals[contract.ParentDirIdx]).Text)
		}
		if contract.FolderNameIdx >= 0 {
			rawFolderName = strings.TrimSpace(formatPreviewCell(vals[contract.FolderNameIdx]).Text)
		}
		if contract.LocalRelPathIdx >= 0 {
			rawLocalRel = strings.TrimSpace(formatPreviewCell(vals[contract.LocalRelPathIdx]).Text)
		}

		localTarget := disk.ResolveLocalTarget(disk.LocalTargetInput{
			ExplicitLocalRelPath: rawLocalRel,
			HasParentDir:         hasParentDir,
			ParentDir:            rawParentDir,
			FolderName:           rawFolderName,
			TaskGroup:            taskGroup,
			EpisodeID:            epID,
			MinioPrefix:          resolved.Prefix,
		})
		// 以小写口径拦截本地目录冲突，防止在 Windows/exFAT 等大小写不敏感文件系统上相互覆盖
		normLocalKey := strings.ToLower(localTarget.LocalRelPath)
		if prevSrc, exists := seenLocalPaths[normLocalKey]; exists {
			return model.ManifestSummary{}, fmt.Errorf(
				"检测到本地目录冲突：%s/%s 与 %s 均映射到 %q；请检查 SQL 中的 folder_name / parent_dir / local_rel_path 确保单条目录唯一",
				resolved.Bucket, resolved.Prefix, prevSrc, localTarget.LocalRelPath,
			)
		}

		seenKeys[dedupKey] = struct{}{}
		seenLocalPaths[normLocalKey] = resolved.Bucket + "/" + resolved.Prefix

		extraJSON := buildExtraMetaJSON(colNames, contract.Roles, vals)
		items = append(items, model.ManifestItem{
			ManifestID:    manifestID,
			EpisodeID:     epID,
			Bucket:        resolved.Bucket,
			MinioPrefix:   resolved.Prefix,
			TaskGroup:     taskGroup,
			ParentDir:     localTarget.ParentDir,
			FolderName:    localTarget.FolderName,
			LocalRelPath:  localTarget.LocalRelPath,
			ExpectedSize:  expectedSize,
			DurationSec:   durSec,
			DatasetType:   rowDataset,
			ExtraMetaJSON: extraJSON,
		})

		if decision == QuotaAcceptAndStop {
			break
		}
	}
	rows.Close()

	if len(items) == 0 {
		return model.ManifestSummary{}, fmt.Errorf("查询结果为空（或路径全部无效），无法固化空清单")
	}

	quotaBytes, _ := json.Marshal(quota)
	summary, err := s.store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID:  manifestID,
		Name:        name,
		Description: strings.TrimSpace(req.Description),
		SourceSQL:   cleanSQL,
		QuotaJSON:   string(quotaBytes),
		DatasetType: detectedDataset,
	}, items)
	if err != nil {
		return model.ManifestSummary{}, err
	}
	summary.DuplicateSkipped += duplicateSkipped
	return summary, nil
}

// buildExtraMetaJSON 将非契约扩展列序列化为紧凑 JSON 对象字符串（不使用 map[string]any）。
func buildExtraMetaJSON(colNames []string, roles []string, vals []any) string {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	for i, role := range roles {
		if role != "extra" || i >= len(vals) {
			continue
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		keyBytes, _ := json.Marshal(colNames[i])
		buf.Write(keyBytes)
		buf.WriteByte(':')
		cell := formatPreviewCell(vals[i])
		if cell.IsNull {
			buf.WriteString("null")
		} else {
			valBytes, _ := json.Marshal(cell.Text)
			buf.Write(valBytes)
		}
	}
	buf.WriteByte('}')
	return buf.String()
}

func hasNonEmptyPathValue(vals []any, contract ContractCheckResult) bool {
	if contract.BucketIdx >= 0 && contract.MinioPrefixIdx >= 0 {
		b := strings.TrimSpace(formatPreviewCell(vals[contract.BucketIdx]).Text)
		p := strings.TrimSpace(formatPreviewCell(vals[contract.MinioPrefixIdx]).Text)
		if b != "" && p != "" {
			return true
		}
	}
	if contract.MinioPathIdx >= 0 {
		if strings.TrimSpace(formatPreviewCell(vals[contract.MinioPathIdx]).Text) != "" {
			return true
		}
	}
	return false
}

// formatPreviewCell 将 pgx 扫描值格式化为强类型 SqlPreviewCell。
func formatPreviewCell(v any) model.SqlPreviewCell {
	if v == nil {
		return model.SqlPreviewCell{IsNull: true, Text: ""}
	}
	switch val := v.(type) {
	case string:
		return model.SqlPreviewCell{Text: val}
	case []byte:
		return model.SqlPreviewCell{Text: string(val)}
	case time.Time:
		return model.SqlPreviewCell{Text: val.Format("2006-01-02 15:04:05")}
	case pgtype.Numeric:
		if !val.Valid {
			return model.SqlPreviewCell{IsNull: true}
		}
		f, err := val.Float64Value()
		if err == nil && f.Valid {
			if math.Trunc(f.Float64) == f.Float64 && math.Abs(f.Float64) < 1e15 {
				return model.SqlPreviewCell{Text: strconv.FormatInt(int64(f.Float64), 10)}
			}
			return model.SqlPreviewCell{Text: strconv.FormatFloat(f.Float64, 'f', -1, 64)}
		}
		if val.Int != nil {
			return model.SqlPreviewCell{Text: val.Int.String()}
		}
		return model.SqlPreviewCell{Text: "0"}
	case [16]byte:
		u, err := uuid.FromBytes(val[:])
		if err == nil {
			return model.SqlPreviewCell{Text: u.String()}
		}
		return model.SqlPreviewCell{Text: fmt.Sprintf("%x", val)}
	default:
		return model.SqlPreviewCell{Text: fmt.Sprint(val)}
	}
}

func valueToInt64(v any) int64 {
	if v == nil {
		return 0
	}
	switch val := v.(type) {
	case int64:
		return val
	case int32:
		return int64(val)
	case int16:
		return int64(val)
	case int:
		return int64(val)
	case uint64:
		return int64(val)
	case float64:
		return int64(val)
	case float32:
		return int64(val)
	case pgtype.Numeric:
		if !val.Valid {
			return 0
		}
		if val.Exp == 0 && val.Int != nil {
			return val.Int.Int64()
		}
		f, err := val.Float64Value()
		if err == nil && f.Valid {
			return int64(f.Float64)
		}
		return 0
	case *big.Int:
		if val == nil {
			return 0
		}
		return val.Int64()
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
		return n
	default:
		n, _ := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(val)), 10, 64)
		return n
	}
}

func valueToFloat64(v any) float64 {
	if v == nil {
		return 0
	}
	switch val := v.(type) {
	case float64:
		return val
	case float32:
		return float64(val)
	case int64:
		return float64(val)
	case int32:
		return float64(val)
	case int:
		return float64(val)
	case pgtype.Numeric:
		if !val.Valid {
			return 0
		}
		f, err := val.Float64Value()
		if err == nil && f.Valid {
			return f.Float64
		}
		return 0
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(val), 64)
		return f
	default:
		f, _ := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(val)), 64)
		return f
	}
}

// pgOIDToTypeName 将常见 PostgreSQL 字段 OID 映射为人类可读类型名。
func pgOIDToTypeName(oid uint32) string {
	switch oid {
	case pgtype.BoolOID:
		return "bool"
	case pgtype.Int2OID:
		return "int2"
	case pgtype.Int4OID:
		return "int4"
	case pgtype.Int8OID:
		return "int8"
	case pgtype.Float4OID:
		return "float4"
	case pgtype.Float8OID:
		return "float8"
	case pgtype.NumericOID:
		return "numeric"
	case pgtype.TextOID:
		return "text"
	case pgtype.VarcharOID:
		return "varchar"
	case pgtype.TimestampOID:
		return "timestamp"
	case pgtype.TimestamptzOID:
		return "timestamptz"
	case pgtype.DateOID:
		return "date"
	case pgtype.JSONOID:
		return "json"
	case pgtype.JSONBOID:
		return "jsonb"
	case pgtype.UUIDOID:
		return "uuid"
	default:
		return fmt.Sprintf("oid:%d", oid)
	}
}
