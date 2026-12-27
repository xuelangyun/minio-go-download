package downloader

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"minio-downloader/internal/model"
)

func TestExportRunReportExcelValidOpenXMLAndTotals(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmp := t.TempDir()
	dirA := filepath.Join(tmp, "disk_a")
	dirB := filepath.Join(tmp, "disk_b")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirB, 0o755); err != nil {
		t.Fatal(err)
	}
	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "盘A-4T", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dB, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirB, Label: "盘B-4T", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_excel_1", Name: "导出测试清单", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "抓杯子", FolderName: "ep_1", LocalRelPath: "抓杯子/ep_1", ExpectedSize: 1024 * 1024 * 100},
		{EpisodeID: "ep_2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "抓杯子", FolderName: "ep_2", LocalRelPath: "抓杯子/ep_2", ExpectedSize: 1024 * 1024 * 200},
		{EpisodeID: "ep_3", Bucket: "b", MinioPrefix: "p/3/", TaskGroup: "叠衣服", FolderName: "ep_3", LocalRelPath: "叠衣服/ep_3", ExpectedSize: 1024 * 1024 * 300},
	})
	if err != nil {
		t.Fatal(err)
	}
	items, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_excel_1"
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "Excel导出批次",
		Status: model.RunStatusCompleted, TotalItems: 3, CompletedItems: 2, SkippedEmptyItems: 1, ExpectedBytes: 600 * 1024 * 1024, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 2, CompletedItems: 2, AssignedBytes: 300 * 1024 * 1024, WrittenBytes: 320 * 1024 * 1024},
		{RunID: runID, DiskUUID: dB.DiskUUID, Label: dB.Label, MountPoint: dB.MountPoint, DataRoot: dB.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: 300 * 1024 * 1024, WrittenBytes: 0},
	}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: items.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "抓杯子/ep_1", Status: model.ItemStatusCompleted, ExpectedBytes: 100 * 1024 * 1024, ActualBytes: 120 * 1024 * 1024, TaskGroup: "抓杯子"},
		{RunID: runID, ManifestItemID: items.Items[1].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "抓杯子/ep_2", Status: model.ItemStatusCompleted, ExpectedBytes: 200 * 1024 * 1024, ActualBytes: 200 * 1024 * 1024, TaskGroup: "抓杯子"},
		{RunID: runID, ManifestItemID: items.Items[2].ID, AssignedDiskUUID: dB.DiskUUID, LocalRelPath: "叠衣服/ep_3", Status: model.ItemStatusSkippedEmpty, ExpectedBytes: 300 * 1024 * 1024, ActualBytes: 0, TaskGroup: "叠衣服"},
	}); err != nil {
		t.Fatal(err)
	}

	raw, filename, err := dlMgr.ExportRunReportExcel(ctx, runID)
	if err != nil {
		t.Fatalf("导出 Excel 失败: %v", err)
	}
	if !strings.HasSuffix(filename, ".xlsx") {
		t.Fatalf("导出文件名应为 .xlsx 后缀，实际: %s", filename)
	}

	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("Excel 不是合法 zip/xlsx 包: %v", err)
	}
	files := make(map[string]string, len(zr.File))
	for _, f := range zr.File {
		rc, oErr := f.Open()
		if oErr != nil {
			t.Fatal(oErr)
		}
		b, rErr := io.ReadAll(rc)
		_ = rc.Close()
		if rErr != nil {
			t.Fatal(rErr)
		}
		if strings.HasSuffix(f.Name, ".xml") || strings.HasSuffix(f.Name, ".rels") {
			// 严格校验每个 XML 文件语法合法
			var node any
			if xErr := xml.Unmarshal(b, &node); xErr != nil {
				t.Fatalf("XML 文件 %s 解析失败: %v", f.Name, xErr)
			}
		}
		files[f.Name] = string(b)
	}

	for _, req := range []string{"[Content_Types].xml", "_rels/.rels", "xl/workbook.xml", "xl/styles.xml", "xl/worksheets/sheet1.xml", "xl/worksheets/sheet2.xml", "xl/worksheets/sheet3.xml"} {
		if _, ok := files[req]; !ok {
			t.Fatalf("缺少必需的 OpenXML 组件: %s", req)
		}
	}
	sheet1 := files["xl/worksheets/sheet1.xml"]
	for _, must := range []string{"盘A-4T", "盘B-4T", "抓杯子", "叠衣服", "小计", "全批次合计"} {
		if !strings.Contains(sheet1, must) {
			t.Fatalf("sheet1 缺少预期内容 %q", must)
		}
	}
	sheet3 := files["xl/worksheets/sheet3.xml"]
	if !strings.Contains(sheet3, "已同盘") || !strings.Contains(sheet3, "整组同盘率 100.0%") {
		t.Fatalf("sheet3 聚拢状态异常: %s", sheet3)
	}
}
