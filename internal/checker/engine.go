package checker

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/minio/minio-go/v7"

	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
	"minio-downloader/internal/pg"
	"minio-downloader/internal/sqlite"
	"minio-downloader/internal/videoprobe"
)

// EvaluateCheckStatus 根据目录真实对象统计判定核查状态枚举。
func EvaluateCheckStatus(totalFileCount, mcapCount, videoCount int, errMsg string) string {
	if errMsg != "" {
		return "error"
	}
	if totalFileCount == 0 {
		return "empty"
	}
	if mcapCount > 0 && videoCount > 0 {
		return "normal"
	}
	if mcapCount == 0 && videoCount > 0 {
		return "missing_mcap"
	}
	if mcapCount > 0 && videoCount == 0 {
		return "missing_video"
	}
	return "partial_other"
}

// Engine 并发 MinIO 核查引擎，同时仅允许运行一个核查任务以保护源库与 MinIO 元数据压力。
type Engine struct {
	pgClient    *pg.Client
	minioClient *minioext.Client
	store       *sqlite.Store

	mu         sync.RWMutex
	starting   bool
	activeJob  *model.CheckJobSummary
	cancelFunc context.CancelFunc
	jobDone    chan struct{}
}

// NewEngine 创建 MinIO 核查并发引擎。
func NewEngine(pgClient *pg.Client, minioClient *minioext.Client, store *sqlite.Store) *Engine {
	return &Engine{
		pgClient:    pgClient,
		minioClient: minioClient,
		store:       store,
	}
}

// ActiveJobSnapshot 返回当前正在运行的核查任务快照（供 SSE 每 500ms 采样）。
func (e *Engine) ActiveJobSnapshot() *model.CheckJobSummary {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.activeJob == nil {
		return nil
	}
	cp := *e.activeJob
	return &cp
}

// GetTableStats 查询银河2.2 与 银河2.1 两张 PG 核查表当前各状态计数。
func (e *Engine) GetTableStats(ctx context.Context) ([]model.CheckerTableStats, error) {
	pool, err := e.pgClient.Pool(ctx)
	if err != nil {
		return nil, err
	}
	adapters := []DatasetAdapter{&GalbotV22Adapter{}, &KupasiV21Adapter{}}
	out := make([]model.CheckerTableStats, 0, len(adapters))

	for _, adp := range adapters {
		stat := model.CheckerTableStats{
			DatasetType: adp.DatasetType(),
			TableName:   adp.CheckTableName(),
		}
		// 统计源表估算或精确总数
		_ = pool.QueryRow(ctx, "SELECT COUNT(1) FROM "+adp.SourceTableName()).Scan(&stat.SourceTotal)

		rows, err := pool.Query(ctx, fmt.Sprintf(`
			SELECT COALESCE(check_status, ''), COUNT(1)
			FROM %s
			GROUP BY check_status
		`, adp.CheckTableName()))
		if err == nil {
			for rows.Next() {
				var st string
				var cnt int64
				if sErr := rows.Scan(&st, &cnt); sErr == nil {
					stat.TotalChecked += cnt
					switch st {
					case "normal":
						stat.NormalCount = cnt
					case "missing_mcap":
						stat.MissingMcap = cnt
					case "missing_video":
						stat.MissingVideo = cnt
					case "partial_other":
						stat.PartialOther = cnt
					case "empty":
						stat.EmptyCount = cnt
					case "error":
						stat.ErrorCount = cnt
					}
				}
			}
			rows.Close()
		}
		out = append(out, stat)
	}
	return out, nil
}

// StartJob 启动指定数据集的核查任务（异步运行，立即返回初始任务摘要）。
func (e *Engine) StartJob(ctx context.Context, req model.StartCheckJobRequest) (model.CheckJobSummary, error) {
	adp, err := selectAdapter(req.DatasetType)
	if err != nil {
		return model.CheckJobSummary{}, err
	}
	if req.Mode == "" {
		req.Mode = model.CheckModeIncremental
	}
	if req.Mode != model.CheckModeIncremental && req.Mode != model.CheckModeStale && req.Mode != model.CheckModeForce {
		return model.CheckJobSummary{}, fmt.Errorf("不支持的核查模式: %s", req.Mode)
	}
	if req.Workers <= 0 {
		req.Workers = 12
	} else if req.Workers > 64 {
		req.Workers = 64
	}
	if req.BatchSize <= 0 {
		req.BatchSize = 200
	} else if req.BatchSize > 1000 {
		req.BatchSize = 1000
	}
	if req.StaleDays <= 0 {
		req.StaleDays = 7
	}

	// 仅在内存态占位防重，避免持锁执行 PG/MinIO/SQLite I/O 阻塞 SSE ActiveJobSnapshot
	e.mu.Lock()
	if e.activeJob != nil {
		activeID := e.activeJob.CheckJobID
		e.mu.Unlock()
		return model.CheckJobSummary{}, fmt.Errorf("已有正在运行的核查任务 (%s)，请先等待完成或优雅停止", activeID)
	}
	if e.starting {
		e.mu.Unlock()
		return model.CheckJobSummary{}, fmt.Errorf("核查任务正在初始化启动中，请稍候重试")
	}
	e.starting = true
	e.mu.Unlock()

	started := false
	defer func() {
		if !started {
			e.mu.Lock()
			e.starting = false
			e.mu.Unlock()
		}
	}()

	// 无锁执行启动前网络与存储初始化
	pool, err := e.pgClient.Pool(ctx)
	if err != nil {
		return model.CheckJobSummary{}, err
	}
	if err := adp.EnsureCheckTable(ctx, pool); err != nil {
		return model.CheckJobSummary{}, fmt.Errorf("确保核查表结构失败: %w", err)
	}
	if _, err := e.minioClient.RefreshBuckets(ctx); err != nil {
		return model.CheckJobSummary{}, fmt.Errorf("刷新 MinIO 桶列表失败: %w", err)
	}

	jobCtx, cancel := context.WithCancel(context.Background())
	job := model.CheckJobSummary{
		CheckJobID:     "chk_" + uuid.NewString(),
		DatasetType:    adp.DatasetType(),
		Mode:           req.Mode,
		StaleDays:      req.StaleDays,
		IncludeDeleted: req.IncludeDeleted,
		RetryErrors:    req.RetryErrors,
		Workers:        req.Workers,
		BatchSize:      req.BatchSize,
		StartTime:      strings.TrimSpace(req.StartTime),
		EndTime:        strings.TrimSpace(req.EndTime),
		LimitCount:     req.LimitCount,
		Status:         model.CheckJobRunning,
		StartedAt:      time.Now().Format(time.RFC3339),
	}
	if err := e.store.CreateCheckJob(ctx, job); err != nil {
		cancel()
		return model.CheckJobSummary{}, err
	}

	doneCh := make(chan struct{})
	e.mu.Lock()
	e.starting = false
	e.activeJob = &job
	e.cancelFunc = cancel
	e.jobDone = doneCh
	started = true
	e.mu.Unlock()

	go e.runLoop(jobCtx, adp, req, job.CheckJobID, doneCh)
	return job, nil
}

// StopJob 优雅停止当前正在运行的核查任务（等待在途批次提交 PG 后退出）。
func (e *Engine) StopJob(jobID string) error {
	e.mu.RLock()
	active := e.activeJob
	cancel := e.cancelFunc
	e.mu.RUnlock()
	if active == nil {
		return fmt.Errorf("当前没有运行中的核查任务")
	}
	if jobID != "" && active.CheckJobID != jobID {
		return fmt.Errorf("核查任务 %s 未在运行中", jobID)
	}
	if cancel != nil {
		cancel()
	}
	return nil
}

// defaultStopAllTimeout 停机等待在途核查批量 Upsert 与 SQLite 落库的默认超时（高于单批 30s 写超时）。
const defaultStopAllTimeout = 35 * time.Second

// StopAll 在服务优雅停机时中止在途核查任务，并等待最后一批 PG/SQLite 落库完成。
func (e *Engine) StopAll() {
	e.StopAllWithTimeout(defaultStopAllTimeout)
}

// StopAllWithTimeout 中止在途核查任务并在超时前等待其完成优雅收尾；返回 true 表示已彻底退出。
func (e *Engine) StopAllWithTimeout(timeout time.Duration) bool {
	e.mu.RLock()
	cancel := e.cancelFunc
	done := e.jobDone
	e.mu.RUnlock()
	if cancel != nil {
		cancel()
	}
	if done == nil {
		return true
	}
	if timeout <= 0 {
		<-done
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func selectAdapter(datasetType string) (DatasetAdapter, error) {
	switch datasetType {
	case model.DatasetGalbotV22:
		return &GalbotV22Adapter{}, nil
	case model.DatasetKupasiV21:
		return &KupasiV21Adapter{}, nil
	default:
		return nil, fmt.Errorf("仅支持 galbot_v22 与 kupasi_v21 核查任务，收到: %s", datasetType)
	}
}

// runLoop 双连接流式游标 + Worker Pool + 批量 Upsert 执行循环。
func (e *Engine) runLoop(ctx context.Context, adp DatasetAdapter, req model.StartCheckJobRequest, jobID string, doneCh chan struct{}) {
	finalStatus := model.CheckJobCompleted
	finalErr := ""

	defer func() {
		// 先在锁内更新终态并拷出快照，锁外落库 SQLite，再清理状态并通知 StopAll 等待者
		var cp model.CheckJobSummary
		hasSnapshot := false
		e.mu.Lock()
		if e.activeJob != nil && e.activeJob.CheckJobID == jobID {
			e.activeJob.Status = finalStatus
			e.activeJob.LastError = finalErr
			e.activeJob.FinishedAt = time.Now().Format(time.RFC3339)
			cp = *e.activeJob
			hasSnapshot = true
		}
		e.mu.Unlock()

		if hasSnapshot {
			_ = e.store.UpdateCheckJobProgress(context.Background(), cp)
		}

		e.mu.Lock()
		if e.activeJob != nil && e.activeJob.CheckJobID == jobID {
			e.activeJob = nil
			e.cancelFunc = nil
			e.jobDone = nil
		}
		e.mu.Unlock()

		if doneCh != nil {
			close(doneCh)
		}
	}()

	pool, err := e.pgClient.Pool(ctx)
	if err != nil {
		finalStatus = model.CheckJobFailed
		finalErr = err.Error()
		return
	}
	rawMinio, err := e.minioClient.Raw()
	if err != nil {
		finalStatus = model.CheckJobFailed
		finalErr = err.Error()
		return
	}
	bucketLookup := e.minioClient.BucketLookup(ctx)

	selectSQL, args := adp.BuildSelectQuery(req)

	// 先估算目标总数供前端进度条展示
	countSQL := fmt.Sprintf("SELECT COUNT(1) FROM (%s) AS _cnt", selectSQL)
	var totalTarget int64
	if err := pool.QueryRow(ctx, countSQL, args...).Scan(&totalTarget); err == nil {
		e.mu.Lock()
		if e.activeJob != nil {
			e.activeJob.TotalTarget = totalTarget
		}
		e.mu.Unlock()
	}

	// 独立只读连接开启服务端游标，按 2000 行分批 FETCH 防止 35 万行打爆内存
	readTx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		finalStatus = model.CheckJobFailed
		finalErr = fmt.Sprintf("开启核查只读游标事务失败: %v", err)
		return
	}
	defer func() {
		_ = readTx.Rollback(context.Background())
	}()

	cursorSQL := "DECLARE chk_cursor NO SCROLL CURSOR FOR " + selectSQL
	if _, err := readTx.Exec(ctx, cursorSQL, args...); err != nil {
		finalStatus = model.CheckJobFailed
		finalErr = fmt.Sprintf("声明服务端游标失败: %v", err)
		return
	}

	targetCh := make(chan CheckTarget, req.Workers*4)
	resultCh := make(chan CheckRecord, req.BatchSize*2)

	var workerWG sync.WaitGroup
	for i := 0; i < req.Workers; i++ {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			for target := range targetCh {
				if ctx.Err() != nil {
					continue
				}
				rec := inspectSingleEpisode(ctx, rawMinio, adp, target, bucketLookup)
				if ctx.Err() != nil && rec.CheckStatus == "error" {
					continue
				}
				resultCh <- rec
			}
		}()
	}

	// 汇总落库协程：按 batch_size 批量 Upsert 到 PG，并刷新 SQLite check_jobs
	var writerWG sync.WaitGroup
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		batch := make([]CheckRecord, 0, req.BatchSize)
		flush := func() {
			if len(batch) == 0 {
				return
			}
			// 优雅停止期间使用独立短超时上下文确保在途结果落库不丢
			writeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := adp.BatchUpsert(writeCtx, pool, batch)
			cancel()

			var cp model.CheckJobSummary
			hasSnapshot := false
			e.mu.Lock()
			if e.activeJob != nil {
				if err != nil {
					e.activeJob.LastError = err.Error()
				}
				for _, rec := range batch {
					e.activeJob.ScannedCount++
					switch rec.CheckStatus {
					case "normal":
						e.activeJob.NormalCount++
					case "missing_mcap":
						e.activeJob.MissingMcap++
					case "missing_video":
						e.activeJob.MissingVideo++
					case "partial_other":
						e.activeJob.PartialOther++
					case "empty":
						e.activeJob.EmptyCount++
					default:
						e.activeJob.ErrorCount++
					}
				}
				cp = *e.activeJob
				hasSnapshot = true
			}
			e.mu.Unlock()
			if hasSnapshot {
				_ = e.store.UpdateCheckJobProgress(context.Background(), cp)
			}
			batch = batch[:0]
		}

		for rec := range resultCh {
			batch = append(batch, rec)
			if len(batch) >= req.BatchSize {
				flush()
			}
		}
		flush()
	}()

	// 主循环：每次从服务端游标拉取 2000 条派发给 Worker Pool
	stoppedByCancel := false
	for {
		if ctx.Err() != nil {
			stoppedByCancel = true
			break
		}
		rows, err := readTx.Query(ctx, "FETCH 2000 FROM chk_cursor")
		if err != nil {
			if ctx.Err() != nil {
				stoppedByCancel = true
			} else {
				finalStatus = model.CheckJobFailed
				finalErr = fmt.Sprintf("游标 FETCH 失败: %v", err)
			}
			break
		}
		fetched := 0
		for rows.Next() {
			var t CheckTarget
			if err := rows.Scan(&t.EpisodeID, &t.ParentKey); err != nil {
				continue
			}
			fetched++
			select {
			case targetCh <- t:
			case <-ctx.Done():
				stoppedByCancel = true
			}
			if stoppedByCancel {
				break
			}
		}
		rows.Close()
		if stoppedByCancel || fetched == 0 {
			break
		}
	}

	close(targetCh)
	workerWG.Wait()
	close(resultCh)
	writerWG.Wait()

	if stoppedByCancel && finalStatus == model.CheckJobCompleted {
		finalStatus = model.CheckJobStopped
	}
}

// inspectSingleEpisode 扫描单条 episode 的 MinIO 目录并探测代表视频时长。
func inspectSingleEpisode(
	ctx context.Context,
	cli *minio.Client,
	adp DatasetAdapter,
	target CheckTarget,
	lookup minioext.BucketLookup,
) CheckRecord {
	rec := CheckRecord{
		EpisodeID: target.EpisodeID,
		CheckedAt: time.Now(),
	}

	resolved := adp.ResolveTarget(target, lookup)
	if resolved.Bucket == "" || resolved.Prefix == "" {
		rec.ErrorMsg = fmt.Sprintf("无法解析 MinIO 桶或前缀: parent_key=%s", target.ParentKey)
		rec.CheckStatus = EvaluateCheckStatus(0, 0, 0, rec.ErrorMsg)
		return rec
	}

	listCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	var videos []videoprobe.VideoCandidate
	objCh := cli.ListObjects(listCtx, resolved.Bucket, minio.ListObjectsOptions{
		Prefix:    resolved.Prefix,
		Recursive: true,
	})
	for obj := range objCh {
		if obj.Err != nil {
			rec.ErrorMsg = fmt.Sprintf("列举 MinIO 对象失败(%s/%s): %v", resolved.Bucket, resolved.Prefix, obj.Err)
			rec.CheckStatus = EvaluateCheckStatus(rec.TotalFileCount, rec.McapCount, rec.VideoCount, rec.ErrorMsg)
			return rec
		}
		// 跳过以 '/' 结尾的伪目录对象
		if strings.HasSuffix(obj.Key, "/") {
			continue
		}
		rec.TotalFileCount++
		rec.TotalSize += obj.Size
		if adp.IsValidMcap(obj.Key) {
			rec.McapCount++
			rec.McapSize += obj.Size
		}
		if videoprobe.IsVideoFile(obj.Key) {
			rec.VideoCount++
			rec.VideoSize += obj.Size
			videos = append(videos, videoprobe.VideoCandidate{
				Key:  obj.Key,
				Size: obj.Size,
			})
		}
	}

	if rep, ok := videoprobe.SelectRepresentativeVideo(adp.DatasetType(), videos); ok {
		probeCtx, pCancel := context.WithTimeout(ctx, 15*time.Second)
		probeRes := videoprobe.ProbeMinioVideo(probeCtx, cli, resolved.Bucket, rep)
		pCancel()
		rec.VideoSourceFile = probeRes.SourceFile
		if probeRes.ErrorMsg != "" {
			rec.ErrorMsg = probeRes.ErrorMsg
		} else {
			dur := probeRes.DurationSec
			rec.VideoDuration = &dur
		}
	}

	rec.CheckStatus = EvaluateCheckStatus(rec.TotalFileCount, rec.McapCount, rec.VideoCount, rec.ErrorMsg)
	return rec
}
