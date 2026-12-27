package downloader

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

// xlsx 单元格样式索引常量（对应 styles.xml 中 cellXfs 下标）。
const (
	xlsxStyleTitle        = 1 // 深海蓝主标题横幅
	xlsxStyleMeta         = 2 // 浅蓝灰元信息栏
	xlsxStyleHeader       = 3 // 蓝底白字加粗表头
	xlsxStyleTextEven     = 4 // 斑马纹偶数行左对齐文本
	xlsxStyleTextOdd      = 5 // 斑马纹奇数行左对齐文本
	xlsxStyleIntEven      = 6 // 偶数行千分位整数
	xlsxStyleIntOdd       = 7 // 奇数行千分位整数
	xlsxStyleGBEven       = 8 // 偶数行两位小数 GB
	xlsxStyleGBOdd        = 9 // 奇数行两位小数 GB
	xlsxStylePctEven      = 10 // 偶数行百分比
	xlsxStylePctOdd       = 11 // 奇数行百分比
	xlsxStyleSubText      = 12 // 盘小计行左对齐文本
	xlsxStyleSubInt       = 13 // 盘小计行整数
	xlsxStyleSubGB        = 14 // 盘小计行 GB
	xlsxStyleSubPct       = 15 // 盘小计行百分比
	xlsxStyleTotalText    = 16 // 全批次合计行左对齐文本
	xlsxStyleTotalInt     = 17 // 全批次合计行整数
	xlsxStyleTotalGB      = 18 // 全批次合计行 GB
	xlsxStyleTotalPct     = 19 // 全批次合计行百分比
	xlsxStyleBadgeOK      = 20 // 绿色已同盘徽章
	xlsxStyleBadgeWarn    = 21 // 橙色跨盘拆分徽章
	xlsxStyleCenterEven   = 22 // 偶数行居中文本
	xlsxStyleCenterOdd    = 23 // 奇数行居中文本
	xlsxStyleSubCenter    = 24 // 小计行居中文本
	xlsxStyleTotalCenter  = 25 // 合计行居中文本
)

// xlsxCell 单个 Excel 单元格定义。
type xlsxCell struct {
	style   int     // cellXfs 样式索引
	isNum   bool    // true 为原生数值，false 为内联字符串
	numVal  float64 // 数值内容
	strVal  string  // 文本内容
}

// xlsxRow 单行 Excel 数据定义。
type xlsxRow struct {
	height float64    // 行高（0 表示默认）
	cells  []xlsxCell // 单元格列表
}

// xlsxMergeRange 合并单元格区域（如 A1:G1）。
type xlsxMergeRange struct {
	startCol int // 起始列号（从 1 开始）
	startRow int // 起始行号（从 1 开始）
	endCol   int // 结束列号（从 1 开始）
	endRow   int // 结束行号（从 1 开始）
}

// xlsxSheet 单个工作表构建器数据。
type xlsxSheet struct {
	name       string           // 工作表页签名称
	colCount   int              // 总列数
	freezeRows int              // 顶部冻结行数
	merges     []xlsxMergeRange // 合并单元格区域
	rows       []xlsxRow        // 行数据列表
}

// diskReportGroup Excel 报表按盘归组的任务明细集合。
type diskReportGroup struct {
	diskUUID      string                         // 磁盘 UUID
	label         string                         // 磁盘备注名
	mountPoint    string                         // 挂载点
	runtimeState  string                         // 运行状态
	priorityOrder int                            // 排序优先级
	rows          []model.DiskTaskGroupReportRow // 该盘下各任务组统计行
	totalItems    int64                          // 盘内总条数
	completed     int64                          // 盘内已完成条数
	totalBytes    int64                          // 盘内有效总字节
}

// ExportRunReportExcel 生成包含「各盘任务明细 / 各盘汇总 / 任务聚拢分布」三张美观样式工作表的原生 .xlsx 报表。
func (m *Manager) ExportRunReportExcel(ctx context.Context, runID string) ([]byte, string, error) {
	detail, err := m.store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		return nil, "", err
	}
	if m.IsRunActive(runID) {
		m.EnrichActiveRunDetail(ctx, &detail)
	}
	reportRows, err := m.store.GetRunDiskTaskGroupReportStats(ctx, runID)
	if err != nil {
		return nil, "", err
	}

	sheets := buildRunExcelSheets(detail, reportRows, time.Now())
	data, err := encodeXLSXWorkbook(sheets)
	if err != nil {
		return nil, "", err
	}
	safeName := disk.SanitizePathSegment(detail.Run.RunName, 48)
	if safeName == "" {
		safeName = disk.SanitizePathSegment(detail.Run.RunID, 48)
	}
	filename := fmt.Sprintf("%s_各盘任务统计_%s.xlsx", safeName, time.Now().Format("20060102_1504"))
	return data, filename, nil
}

// buildRunExcelSheets 根据批次详情与聚合明细构建三张标准统计工作表。
func buildRunExcelSheets(detail model.DownloadRunDetail, reportRows []model.DiskTaskGroupReportRow, exportAt time.Time) []xlsxSheet {
	diskMeta := make(map[string]*diskReportGroup, len(detail.Disks))
	diskOrder := make([]*diskReportGroup, 0, len(detail.Disks)+1)
	for _, d := range detail.Disks {
		lbl := d.Label
		if lbl == "" {
			lbl = d.DiskUUID
		}
		grp := &diskReportGroup{
			diskUUID:      d.DiskUUID,
			label:         lbl,
			mountPoint:    d.MountPoint,
			runtimeState:  d.RuntimeState,
			priorityOrder: d.PriorityOrder,
		}
		diskMeta[d.DiskUUID] = grp
		diskOrder = append(diskOrder, grp)
	}
	sort.SliceStable(diskOrder, func(i, j int) bool {
		return diskOrder[i].priorityOrder < diskOrder[j].priorityOrder
	})

	var unassignedGroup *diskReportGroup
	var grandItems, grandCompleted, grandBytes int64
	uniqueTasks := make(map[string]struct{})
	type taskDistItem struct {
		diskLabel string
		items     int64
		bytes     int64
	}
	type taskAggregate struct {
		taskGroup  string
		totalItems int64
		totalBytes int64
		dists      []taskDistItem
	}
	taskMap := make(map[string]*taskAggregate)
	taskList := make([]*taskAggregate, 0)

	for _, r := range reportRows {
		uniqueTasks[r.TaskGroup] = struct{}{}
		grandItems += r.AssignedItems
		grandCompleted += r.CompletedItems
		grandBytes += r.EffectiveBytes

		if r.DiskUUID == "" {
			if unassignedGroup == nil {
				unassignedGroup = &diskReportGroup{
					diskUUID:     "",
					label:        "待分配（未归属磁盘）",
					mountPoint:   "-",
					runtimeState: "UNASSIGNED",
				}
			}
			unassignedGroup.rows = append(unassignedGroup.rows, r)
			unassignedGroup.totalItems += r.AssignedItems
			unassignedGroup.completed += r.CompletedItems
			unassignedGroup.totalBytes += r.EffectiveBytes
			continue
		}

		grp, ok := diskMeta[r.DiskUUID]
		if !ok {
			grp = &diskReportGroup{
				diskUUID:     r.DiskUUID,
				label:        r.DiskUUID,
				mountPoint:   "-",
				runtimeState: "UNKNOWN",
			}
			diskMeta[r.DiskUUID] = grp
			diskOrder = append(diskOrder, grp)
		}
		grp.rows = append(grp.rows, r)
		grp.totalItems += r.AssignedItems
		grp.completed += r.CompletedItems
		grp.totalBytes += r.EffectiveBytes

		ta, exists := taskMap[r.TaskGroup]
		if !exists {
			ta = &taskAggregate{taskGroup: r.TaskGroup}
			taskMap[r.TaskGroup] = ta
			taskList = append(taskList, ta)
		}
		ta.totalItems += r.AssignedItems
		ta.totalBytes += r.EffectiveBytes
		ta.dists = append(ta.dists, taskDistItem{
			diskLabel: grp.label,
			items:     r.AssignedItems,
			bytes:     r.EffectiveBytes,
		})
	}
	if unassignedGroup != nil {
		diskOrder = append(diskOrder, unassignedGroup)
	}

	metaLine := fmt.Sprintf("来源清单：%s   |   批次状态：%s   |   涉及磁盘：%d 块   |   导出时间：%s",
		detail.Run.ManifestName, runStatusZh(detail.Run.Status), len(diskOrder), exportAt.Format("2006-01-02 15:04:05"))
	safeRatio := func(part, total int64) float64 {
		if total <= 0 {
			return 0
		}
		return float64(part) / float64(total)
	}
	bytesToGB := func(b int64) float64 {
		return float64(b) / (1024.0 * 1024.0 * 1024.0)
	}

	// Sheet 1：各盘任务明细（每盘任务列表 + 盘小计 + 底部全批次合计）
	s1 := xlsxSheet{
		name:       "各盘任务明细",
		colCount:   7,
		freezeRows: 3,
		merges: []xlsxMergeRange{
			{startCol: 1, startRow: 1, endCol: 7, endRow: 1},
			{startCol: 1, startRow: 2, endCol: 7, endRow: 2},
		},
	}
	s1.rows = append(s1.rows,
		xlsxRow{height: 30, cells: buildBannerRow(fmt.Sprintf("批次磁盘任务统计报表 — %s", detail.Run.RunName), 7, xlsxStyleTitle)},
		xlsxRow{height: 21, cells: buildBannerRow(metaLine, 7, xlsxStyleMeta)},
		xlsxRow{height: 24, cells: buildHeaderRow([]string{"磁盘名称", "挂载路径", "任务名称", "数据条数", "数据大小 (GB)", "可读大小", "大小占比"})},
	)

	rowIdx := 0
	for _, grp := range diskOrder {
		if len(grp.rows) == 0 {
			continue
		}
		for _, r := range grp.rows {
			even := rowIdx%2 == 0
			rowIdx++
			s1.rows = append(s1.rows, xlsxRow{
				height: 20,
				cells: []xlsxCell{
					{style: pickStyle(even, xlsxStyleTextEven, xlsxStyleTextOdd), strVal: grp.label},
					{style: pickStyle(even, xlsxStyleTextEven, xlsxStyleTextOdd), strVal: grp.mountPoint},
					{style: pickStyle(even, xlsxStyleTextEven, xlsxStyleTextOdd), strVal: r.TaskGroup},
					{style: pickStyle(even, xlsxStyleIntEven, xlsxStyleIntOdd), isNum: true, numVal: float64(r.AssignedItems)},
					{style: pickStyle(even, xlsxStyleGBEven, xlsxStyleGBOdd), isNum: true, numVal: bytesToGB(r.EffectiveBytes)},
					{style: pickStyle(even, xlsxStyleCenterEven, xlsxStyleCenterOdd), strVal: formatHumanBytes(r.EffectiveBytes)},
					{style: pickStyle(even, xlsxStylePctEven, xlsxStylePctOdd), isNum: true, numVal: safeRatio(r.EffectiveBytes, grandBytes)},
				},
			})
		}
		// 单盘高亮小计行
		s1.rows = append(s1.rows, xlsxRow{
			height: 22,
			cells: []xlsxCell{
				{style: xlsxStyleSubText, strVal: fmt.Sprintf("%s 小计", grp.label)},
				{style: xlsxStyleSubText, strVal: grp.mountPoint},
				{style: xlsxStyleSubText, strVal: fmt.Sprintf("共 %d 个任务", len(grp.rows))},
				{style: xlsxStyleSubInt, isNum: true, numVal: float64(grp.totalItems)},
				{style: xlsxStyleSubGB, isNum: true, numVal: bytesToGB(grp.totalBytes)},
				{style: xlsxStyleSubCenter, strVal: formatHumanBytes(grp.totalBytes)},
				{style: xlsxStyleSubPct, isNum: true, numVal: safeRatio(grp.totalBytes, grandBytes)},
			},
		})
	}
	s1.rows = append(s1.rows, xlsxRow{
		height: 26,
		cells: []xlsxCell{
			{style: xlsxStyleTotalText, strVal: "全批次合计"},
			{style: xlsxStyleTotalText, strVal: fmt.Sprintf("共 %d 块盘", len(diskOrder))},
			{style: xlsxStyleTotalText, strVal: fmt.Sprintf("不重复任务 %d 个", len(uniqueTasks))},
			{style: xlsxStyleTotalInt, isNum: true, numVal: float64(grandItems)},
			{style: xlsxStyleTotalGB, isNum: true, numVal: bytesToGB(grandBytes)},
			{style: xlsxStyleTotalCenter, strVal: formatHumanBytes(grandBytes)},
			{style: xlsxStyleTotalPct, isNum: true, numVal: 1.0},
		},
	})

	// Sheet 2：各盘汇总
	s2 := xlsxSheet{
		name:       "各盘汇总",
		colCount:   10,
		freezeRows: 3,
		merges: []xlsxMergeRange{
			{startCol: 1, startRow: 1, endCol: 10, endRow: 1},
			{startCol: 1, startRow: 2, endCol: 10, endRow: 2},
		},
	}
	s2.rows = append(s2.rows,
		xlsxRow{height: 30, cells: buildBannerRow(fmt.Sprintf("各盘数据汇总 — %s", detail.Run.RunName), 10, xlsxStyleTitle)},
		xlsxRow{height: 21, cells: buildBannerRow(metaLine, 10, xlsxStyleMeta)},
		xlsxRow{height: 24, cells: buildHeaderRow([]string{"序号", "磁盘名称", "挂载路径", "状态", "任务数", "已完成条数", "分配总条数", "数据大小 (GB)", "可读大小", "大小占比"})},
	)
	for i, grp := range diskOrder {
		even := i%2 == 0
		s2.rows = append(s2.rows, xlsxRow{
			height: 20,
			cells: []xlsxCell{
				{style: pickStyle(even, xlsxStyleCenterEven, xlsxStyleCenterOdd), isNum: true, numVal: float64(i + 1)},
				{style: pickStyle(even, xlsxStyleTextEven, xlsxStyleTextOdd), strVal: grp.label},
				{style: pickStyle(even, xlsxStyleTextEven, xlsxStyleTextOdd), strVal: grp.mountPoint},
				{style: pickStyle(even, xlsxStyleCenterEven, xlsxStyleCenterOdd), strVal: diskStateZh(grp.runtimeState)},
				{style: pickStyle(even, xlsxStyleIntEven, xlsxStyleIntOdd), isNum: true, numVal: float64(len(grp.rows))},
				{style: pickStyle(even, xlsxStyleIntEven, xlsxStyleIntOdd), isNum: true, numVal: float64(grp.completed)},
				{style: pickStyle(even, xlsxStyleIntEven, xlsxStyleIntOdd), isNum: true, numVal: float64(grp.totalItems)},
				{style: pickStyle(even, xlsxStyleGBEven, xlsxStyleGBOdd), isNum: true, numVal: bytesToGB(grp.totalBytes)},
				{style: pickStyle(even, xlsxStyleCenterEven, xlsxStyleCenterOdd), strVal: formatHumanBytes(grp.totalBytes)},
				{style: pickStyle(even, xlsxStylePctEven, xlsxStylePctOdd), isNum: true, numVal: safeRatio(grp.totalBytes, grandBytes)},
			},
		})
	}
	s2.rows = append(s2.rows, xlsxRow{
		height: 26,
		cells: []xlsxCell{
			{style: xlsxStyleTotalCenter, strVal: ""},
			{style: xlsxStyleTotalText, strVal: "全批次合计"},
			{style: xlsxStyleTotalText, strVal: ""},
			{style: xlsxStyleTotalCenter, strVal: fmt.Sprintf("%d 块盘", len(diskOrder))},
			{style: xlsxStyleTotalInt, isNum: true, numVal: float64(len(uniqueTasks))},
			{style: xlsxStyleTotalInt, isNum: true, numVal: float64(grandCompleted)},
			{style: xlsxStyleTotalInt, isNum: true, numVal: float64(grandItems)},
			{style: xlsxStyleTotalGB, isNum: true, numVal: bytesToGB(grandBytes)},
			{style: xlsxStyleTotalCenter, strVal: formatHumanBytes(grandBytes)},
			{style: xlsxStyleTotalPct, isNum: true, numVal: 1.0},
		},
	})

	// Sheet 3：任务聚拢分布（直观核对归类前后的跨盘情况）
	sort.Slice(taskList, func(i, j int) bool {
		if len(taskList[i].dists) != len(taskList[j].dists) {
			return len(taskList[i].dists) > len(taskList[j].dists)
		}
		if taskList[i].totalBytes != taskList[j].totalBytes {
			return taskList[i].totalBytes > taskList[j].totalBytes
		}
		return taskList[i].taskGroup < taskList[j].taskGroup
	})
	s3 := xlsxSheet{
		name:       "任务聚拢分布",
		colCount:   7,
		freezeRows: 3,
		merges: []xlsxMergeRange{
			{startCol: 1, startRow: 1, endCol: 7, endRow: 1},
			{startCol: 1, startRow: 2, endCol: 7, endRow: 2},
		},
	}
	s3.rows = append(s3.rows,
		xlsxRow{height: 30, cells: buildBannerRow(fmt.Sprintf("任务聚拢分布统计 — %s", detail.Run.RunName), 7, xlsxStyleTitle)},
		xlsxRow{height: 21, cells: buildBannerRow(metaLine, 7, xlsxStyleMeta)},
		xlsxRow{height: 24, cells: buildHeaderRow([]string{"任务名称", "总条数", "数据大小 (GB)", "可读大小", "分布盘数", "聚拢状态", "所在磁盘分布明细"})},
	)
	var sumTaskItems, sumTaskBytes int64
	singleDiskTasks := 0
	for i, ta := range taskList {
		even := i%2 == 0
		sumTaskItems += ta.totalItems
		sumTaskBytes += ta.totalBytes
		sort.Slice(ta.dists, func(a, b int) bool {
			return ta.dists[a].bytes > ta.dists[b].bytes
		})
		distParts := make([]string, 0, len(ta.dists))
		for _, dd := range ta.dists {
			distParts = append(distParts, fmt.Sprintf("%s: %d条 (%s)", dd.diskLabel, dd.items, formatHumanBytes(dd.bytes)))
		}
		badgeStyle := xlsxStyleBadgeOK
		badgeText := "已同盘"
		if len(ta.dists) > 1 {
			badgeStyle = xlsxStyleBadgeWarn
			badgeText = fmt.Sprintf("跨 %d 盘", len(ta.dists))
		} else {
			singleDiskTasks++
		}
		s3.rows = append(s3.rows, xlsxRow{
			height: 20,
			cells: []xlsxCell{
				{style: pickStyle(even, xlsxStyleTextEven, xlsxStyleTextOdd), strVal: ta.taskGroup},
				{style: pickStyle(even, xlsxStyleIntEven, xlsxStyleIntOdd), isNum: true, numVal: float64(ta.totalItems)},
				{style: pickStyle(even, xlsxStyleGBEven, xlsxStyleGBOdd), isNum: true, numVal: bytesToGB(ta.totalBytes)},
				{style: pickStyle(even, xlsxStyleCenterEven, xlsxStyleCenterOdd), strVal: formatHumanBytes(ta.totalBytes)},
				{style: pickStyle(even, xlsxStyleIntEven, xlsxStyleIntOdd), isNum: true, numVal: float64(len(ta.dists))},
				{style: badgeStyle, strVal: badgeText},
				{style: pickStyle(even, xlsxStyleTextEven, xlsxStyleTextOdd), strVal: strings.Join(distParts, "  /  ")},
			},
		})
	}
	rateText := "100.0%"
	if len(taskList) > 0 {
		rateText = fmt.Sprintf("整组同盘率 %.1f%%", float64(singleDiskTasks)/float64(len(taskList))*100.0)
	}
	s3.rows = append(s3.rows, xlsxRow{
		height: 26,
		cells: []xlsxCell{
			{style: xlsxStyleTotalText, strVal: fmt.Sprintf("合计（共 %d 个已分配任务）", len(taskList))},
			{style: xlsxStyleTotalInt, isNum: true, numVal: float64(sumTaskItems)},
			{style: xlsxStyleTotalGB, isNum: true, numVal: bytesToGB(sumTaskBytes)},
			{style: xlsxStyleTotalCenter, strVal: formatHumanBytes(sumTaskBytes)},
			{style: xlsxStyleTotalInt, isNum: true, numVal: float64(singleDiskTasks)},
			{style: xlsxStyleTotalCenter, strVal: "同盘任务数"},
			{style: xlsxStyleTotalText, strVal: rateText},
		},
	})

	return []xlsxSheet{s1, s2, s3}
}

func pickStyle(even bool, evenStyle, oddStyle int) int {
	if even {
		return evenStyle
	}
	return oddStyle
}

func buildBannerRow(text string, colCount, style int) []xlsxCell {
	cells := make([]xlsxCell, colCount)
	cells[0] = xlsxCell{style: style, strVal: text}
	for i := 1; i < colCount; i++ {
		cells[i] = xlsxCell{style: style}
	}
	return cells
}

func buildHeaderRow(headers []string) []xlsxCell {
	cells := make([]xlsxCell, len(headers))
	for i, h := range headers {
		cells[i] = xlsxCell{style: xlsxStyleHeader, strVal: h}
	}
	return cells
}

func formatHumanBytes(b int64) string {
	if b <= 0 {
		return "0 B"
	}
	const (
		kb = 1024.0
		mb = kb * 1024.0
		gb = mb * 1024.0
		tb = gb * 1024.0
	)
	fb := float64(b)
	switch {
	case fb >= tb:
		return fmt.Sprintf("%.2f TB", fb/tb)
	case fb >= gb:
		return fmt.Sprintf("%.2f GB", fb/gb)
	case fb >= mb:
		return fmt.Sprintf("%.1f MB", fb/mb)
	case fb >= kb:
		return fmt.Sprintf("%.1f KB", fb/kb)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func runStatusZh(status string) string {
	switch status {
	case model.RunStatusRunning:
		return "运行中"
	case model.RunStatusPaused:
		return "已暂停"
	case model.RunStatusPausedWaitDisk:
		return "等待换盘"
	case model.RunStatusCompleted:
		return "已完成"
	case model.RunStatusPartialFailed:
		return "部分失败"
	case model.RunStatusCancelled:
		return "已取消"
	default:
		return status
	}
}

func diskStateZh(state string) string {
	switch state {
	case model.DiskStateOnline:
		return "在线"
	case model.DiskStatePaused:
		return "已暂停"
	case model.DiskStateWaitingReconnect:
		return "等待重连"
	case model.DiskStateOffline:
		return "离线"
	case model.DiskStateFull:
		return "已满"
	case "UNASSIGNED":
		return "待分配"
	default:
		return state
	}
}

// encodeXLSXWorkbook 使用纯 Go 标准库将多个工作表打包为合法的 OpenXML .xlsx 文件字节流。
func encodeXLSXWorkbook(sheets []xlsxSheet) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	addFile := func(name string, content string) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(content))
		return err
	}

	if err := addFile("[Content_Types].xml", buildContentTypesXML(len(sheets))); err != nil {
		return nil, err
	}
	if err := addFile("_rels/.rels", buildRootRelsXML()); err != nil {
		return nil, err
	}
	if err := addFile("xl/workbook.xml", buildWorkbookXML(sheets)); err != nil {
		return nil, err
	}
	if err := addFile("xl/_rels/workbook.xml.rels", buildWorkbookRelsXML(len(sheets))); err != nil {
		return nil, err
	}
	if err := addFile("xl/styles.xml", buildStylesXML()); err != nil {
		return nil, err
	}
	for i, sh := range sheets {
		if err := addFile(fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), buildWorksheetXML(sh)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildContentTypesXML(sheetCount int) string {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sb.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`)
	sb.WriteString(`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`)
	sb.WriteString(`<Default Extension="xml" ContentType="application/xml"/>`)
	sb.WriteString(`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`)
	sb.WriteString(`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	for i := 1; i <= sheetCount; i++ {
		fmt.Fprintf(&sb, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, i)
	}
	sb.WriteString(`</Types>`)
	return sb.String()
}

func buildRootRelsXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
		`</Relationships>`
}

func buildWorkbookXML(sheets []xlsxSheet) string {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sb.WriteString(`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">`)
	sb.WriteString(`<sheets>`)
	for i, sh := range sheets {
		fmt.Fprintf(&sb, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, xmlEscapeAttr(sh.name), i+1, i+1)
	}
	sb.WriteString(`</sheets></workbook>`)
	return sb.String()
}

func buildWorkbookRelsXML(sheetCount int) string {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sb.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	for i := 1; i <= sheetCount; i++ {
		fmt.Fprintf(&sb, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, i, i)
	}
	fmt.Fprintf(&sb, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`, sheetCount+1)
	sb.WriteString(`</Relationships>`)
	return sb.String()
}

// buildStylesXML 生成符合 OpenXML 规范的配色、微软雅黑字体、数字格式与边框样式表（fills 前 2 项固定 none/gray125）。
func buildStylesXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		`<numFmts count="3">` +
		`<numFmt numFmtId="164" formatCode="#,##0"/>` +
		`<numFmt numFmtId="165" formatCode="#,##0.00"/>` +
		`<numFmt numFmtId="166" formatCode="0.0%"/>` +
		`</numFmts>` +
		`<fonts count="6">` +
		`<font><sz val="10"/><color rgb="FF1F2937"/><name val="微软雅黑"/></font>` +
		`<font><b/><sz val="14"/><color rgb="FFFFFFFF"/><name val="微软雅黑"/></font>` +
		`<font><sz val="9"/><color rgb="FF475569"/><name val="微软雅黑"/></font>` +
		`<font><b/><sz val="10"/><color rgb="FFFFFFFF"/><name val="微软雅黑"/></font>` +
		`<font><b/><sz val="10"/><color rgb="FF1E3A5F"/><name val="微软雅黑"/></font>` +
		`<font><b/><sz val="10"/><color rgb="FF166534"/><name val="微软雅黑"/></font>` +
		`</fonts>` +
		`<fills count="10">` +
		`<fill><patternFill patternType="none"/></fill>` +
		`<fill><patternFill patternType="gray125"/></fill>` +
		`<fill><patternFill patternType="solid"><fgColor rgb="FF1F4E78"/><bgColor indexed="64"/></patternFill></fill>` +
		`<fill><patternFill patternType="solid"><fgColor rgb="FFEDF2FA"/><bgColor indexed="64"/></patternFill></fill>` +
		`<fill><patternFill patternType="solid"><fgColor rgb="FF2F5597"/><bgColor indexed="64"/></patternFill></fill>` +
		`<fill><patternFill patternType="solid"><fgColor rgb="FFFFFFFF"/><bgColor indexed="64"/></patternFill></fill>` +
		`<fill><patternFill patternType="solid"><fgColor rgb="FFF7F9FC"/><bgColor indexed="64"/></patternFill></fill>` +
		`<fill><patternFill patternType="solid"><fgColor rgb="FFD9E8FB"/><bgColor indexed="64"/></patternFill></fill>` +
		`<fill><patternFill patternType="solid"><fgColor rgb="FFDCFCE7"/><bgColor indexed="64"/></patternFill></fill>` +
		`<fill><patternFill patternType="solid"><fgColor rgb="FFFFEDD5"/><bgColor indexed="64"/></patternFill></fill>` +
		`</fills>` +
		`<borders count="4">` +
		`<border><left/><right/><top/><bottom/><diagonal/></border>` +
		`<border><left style="thin"><color rgb="FFE2E8F0"/></left><right style="thin"><color rgb="FFE2E8F0"/></right><top style="thin"><color rgb="FFE2E8F0"/></top><bottom style="thin"><color rgb="FFE2E8F0"/></bottom><diagonal/></border>` +
		`<border><left style="thin"><color rgb="FFBFDBFE"/></left><right style="thin"><color rgb="FFBFDBFE"/></right><top style="thin"><color rgb="FF60A5FA"/></top><bottom style="medium"><color rgb="FF3B82F6"/></bottom><diagonal/></border>` +
		`<border><left style="thin"><color rgb="FF1F4E78"/></left><right style="thin"><color rgb="FF1F4E78"/></right><top style="medium"><color rgb="FF1F4E78"/></top><bottom style="double"><color rgb="FF0F2C4C"/></bottom><diagonal/></border>` +
		`</borders>` +
		`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
		`<cellXfs count="26">` +
		`<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/>` +
		// 1: 标题横幅
		`<xf numFmtId="0" fontId="1" fillId="2" borderId="0" xfId="0" applyFont="1" applyFill="1" applyAlignment="1"><alignment horizontal="left" vertical="center" indent="1"/></xf>` +
		// 2: 元信息栏
		`<xf numFmtId="0" fontId="2" fillId="3" borderId="1" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="left" vertical="center" indent="1"/></xf>` +
		// 3: 表头
		`<xf numFmtId="0" fontId="3" fillId="4" borderId="1" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="center" vertical="center"/></xf>` +
		// 4,5: 文本偶/奇
		`<xf numFmtId="0" fontId="0" fillId="5" borderId="1" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="left" vertical="center"/></xf>` +
		`<xf numFmtId="0" fontId="0" fillId="6" borderId="1" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="left" vertical="center"/></xf>` +
		// 6,7: 整数偶/奇
		`<xf numFmtId="164" fontId="0" fillId="5" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		`<xf numFmtId="164" fontId="0" fillId="6" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		// 8,9: GB 偶/奇
		`<xf numFmtId="165" fontId="0" fillId="5" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		`<xf numFmtId="165" fontId="0" fillId="6" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		// 10,11: 百分比偶/奇
		`<xf numFmtId="166" fontId="0" fillId="5" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		`<xf numFmtId="166" fontId="0" fillId="6" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		// 12..15: 盘小计行 文本/整数/GB/百分比
		`<xf numFmtId="0" fontId="4" fillId="7" borderId="2" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="left" vertical="center"/></xf>` +
		`<xf numFmtId="164" fontId="4" fillId="7" borderId="2" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		`<xf numFmtId="165" fontId="4" fillId="7" borderId="2" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		`<xf numFmtId="166" fontId="4" fillId="7" borderId="2" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		// 16..19: 全批次合计行 文本/整数/GB/百分比
		`<xf numFmtId="0" fontId="3" fillId="2" borderId="3" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="left" vertical="center"/></xf>` +
		`<xf numFmtId="164" fontId="3" fillId="2" borderId="3" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		`<xf numFmtId="165" fontId="3" fillId="2" borderId="3" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		`<xf numFmtId="166" fontId="3" fillId="2" borderId="3" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="right" vertical="center"/></xf>` +
		// 20,21: 状态徽章 绿/橙
		`<xf numFmtId="0" fontId="5" fillId="8" borderId="1" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="center" vertical="center"/></xf>` +
		`<xf numFmtId="0" fontId="4" fillId="9" borderId="1" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="center" vertical="center"/></xf>` +
		// 22..25: 居中文本偶/奇/小计/合计
		`<xf numFmtId="0" fontId="0" fillId="5" borderId="1" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="center" vertical="center"/></xf>` +
		`<xf numFmtId="0" fontId="0" fillId="6" borderId="1" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="center" vertical="center"/></xf>` +
		`<xf numFmtId="0" fontId="4" fillId="7" borderId="2" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="center" vertical="center"/></xf>` +
		`<xf numFmtId="0" fontId="3" fillId="2" borderId="3" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="center" vertical="center"/></xf>` +
		`</cellXfs>` +
		`<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>` +
		`</styleSheet>`
}

func buildWorksheetXML(sh xlsxSheet) string {
	// 根据中英文字符显示宽度自动估算各列最优列宽
	colWidths := make([]float64, sh.colCount)
	for i := range colWidths {
		colWidths[i] = 10
	}
	for rIdx, row := range sh.rows {
		// 跳过顶部合并横幅行避免拉宽首列
		if rIdx < 2 {
			continue
		}
		for cIdx, c := range row.cells {
			if cIdx >= sh.colCount {
				continue
			}
			var txt string
			if c.isNum {
				txt = fmt.Sprintf("%.2f", c.numVal)
			} else {
				txt = c.strVal
			}
			w := estimateDisplayWidth(txt) + 4
			if w > colWidths[cIdx] {
				colWidths[cIdx] = w
			}
		}
	}
	for i := range colWidths {
		if colWidths[i] > 64 {
			colWidths[i] = 64
		}
	}

	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sb.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	sb.WriteString(`<sheetViews><sheetView workbookViewId="0">`)
	if sh.freezeRows > 0 {
		fmt.Fprintf(&sb, `<pane ySplit="%d" topLeftCell="A%d" activePane="bottomLeft" state="frozen"/>`, sh.freezeRows, sh.freezeRows+1)
	}
	sb.WriteString(`</sheetView></sheetViews>`)
	sb.WriteString(`<cols>`)
	for i, w := range colWidths {
		fmt.Fprintf(&sb, `<col min="%d" max="%d" width="%.1f" customWidth="1"/>`, i+1, i+1, w)
	}
	sb.WriteString(`</cols>`)
	sb.WriteString(`<sheetData>`)
	for rIdx, row := range sh.rows {
		rowNum := rIdx + 1
		if row.height > 0 {
			fmt.Fprintf(&sb, `<row r="%d" ht="%.1f" customHeight="1">`, rowNum, row.height)
		} else {
			fmt.Fprintf(&sb, `<row r="%d">`, rowNum)
		}
		for cIdx, cell := range row.cells {
			ref := fmt.Sprintf("%s%d", xlsxColName(cIdx+1), rowNum)
			if cell.isNum {
				fmt.Fprintf(&sb, `<c r="%s" s="%d"><v>%s</v></c>`, ref, cell.style, strconv.FormatFloat(cell.numVal, 'f', -1, 64))
			} else if cell.strVal == "" {
				fmt.Fprintf(&sb, `<c r="%s" s="%d"/>`, ref, cell.style)
			} else {
				fmt.Fprintf(&sb, `<c r="%s" s="%d" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, ref, cell.style, xmlEscapeText(cell.strVal))
			}
		}
		sb.WriteString(`</row>`)
	}
	sb.WriteString(`</sheetData>`)
	if len(sh.merges) > 0 {
		fmt.Fprintf(&sb, `<mergeCells count="%d">`, len(sh.merges))
		for _, mg := range sh.merges {
			fmt.Fprintf(&sb, `<mergeCell ref="%s%d:%s%d"/>`, xlsxColName(mg.startCol), mg.startRow, xlsxColName(mg.endCol), mg.endRow)
		}
		sb.WriteString(`</mergeCells>`)
	}
	sb.WriteString(`</worksheet>`)
	return sb.String()
}

func estimateDisplayWidth(s string) float64 {
	var w float64
	for _, r := range s {
		if r < utf8.RuneSelf {
			w += 1.15
		} else {
			w += 2.2
		}
	}
	return w
}

func xlsxColName(col int) string {
	var buf [8]byte
	pos := len(buf)
	for col > 0 {
		col--
		pos--
		buf[pos] = byte('A' + (col % 26))
		col /= 26
	}
	return string(buf[pos:])
}

func xmlEscapeText(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func xmlEscapeAttr(s string) string {
	r := strings.NewReplacer("&", "&amp;", `"`, "&quot;", "<", "&lt;", ">", "&gt;", "'", "&apos;")
	return r.Replace(s)
}
