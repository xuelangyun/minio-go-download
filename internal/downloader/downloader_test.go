package downloader

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
	"minio-downloader/internal/sqlite"
)

func TestDiskCSVWriterAtomicBOMDedupAndCleanTmp(t *testing.T) {
	dir := t.TempDir()
	w := NewDiskCSVWriter(dir, "run_001")

	// 1. 空列表不应生成空 CSV
	n, err := w.ExportAtomicFromItems(nil, "disk-uuid-1")
	if err != nil || n != 0 {
		t.Fatalf("空列表期望 (0, nil)，实际 (%d, %v)", n, err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "manifest_run_001.csv")); !os.IsNotExist(statErr) {
		t.Fatalf("无已完成项时不应创建空 CSV 文件")
	}

	item := model.DownloadRunItemView{
		ID:            1,
		EpisodeID:     "ep_1001",
		DatasetType:   "galbot_v22",
		TaskGroup:     "抓取开关",
		ParentDir:     "抓取开关/job_1",
		FolderName:    "7483ed4270cb4b59b905ccad050c21eb",
		Bucket:        "rocp-data",
		MinioPrefix:   "collect-data/1001/",
		LocalRelPath:  "抓取开关/job_1/7483ed4270cb4b59b905ccad050c21eb",
		FileCount:     4,
		ActualBytes:   4096,
		DurationSec:   12.345,
		UpdatedAt:     "2026-12-23T12:00:00Z",
		ExtraMetaJSON: `{"sn_code":"SN01"}`,
	}

	// 2. 含重复项时自动去重并原子落盘
	n, err = w.ExportAtomicFromItems([]model.DownloadRunItemView{item, item}, "disk-uuid-1")
	if err != nil {
		t.Fatalf("原子导出 CSV 失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("去重后期望导出 1 条，实际=%d", n)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "manifest_run_001.csv"))
	if err != nil {
		t.Fatalf("读取 CSV 失败: %v", err)
	}
	if !bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("随盘 CSV 必须包含 UTF-8 BOM 头")
	}
	lines := strings.Split(strings.TrimSpace(string(raw[3:])), "\n")
	if len(lines) != 2 {
		t.Fatalf("去重后期望 2 行（表头+1条数据），实际 %d 行", len(lines))
	}
	if !strings.Contains(lines[1], "2026-12-23T12:00:00Z") {
		t.Fatalf("completed_at 应优先使用 SQLite updated_at，实际=%s", lines[1])
	}

	// 3. 确认目录下无残留 .tmp 临时文件
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取目录失败: %v", err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp.") {
			t.Fatalf("原子导出后不应残留临时文件: %s", e.Name())
		}
	}
}

func TestDiskCSVWriterExportAtomicFromSQLiteStore(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	// 准备清单与批次（2 条 COMPLETED 归属 d1，1 条 PENDING 归属 d1，1 条 COMPLETED 归属 d2）
	mItems := []model.ManifestItem{
		{EpisodeID: "ep_1", DatasetType: "v22", TaskGroup: "tg1", FolderName: "f1", LocalRelPath: "tg1/f1", Bucket: "b", MinioPrefix: "p1/", ExpectedSize: 100},
		{EpisodeID: "ep_2", DatasetType: "v22", TaskGroup: "tg1", FolderName: "f2", LocalRelPath: "tg1/f2", Bucket: "b", MinioPrefix: "p2/", ExpectedSize: 200},
		{EpisodeID: "ep_3", DatasetType: "v22", TaskGroup: "tg1", FolderName: "f3", LocalRelPath: "tg1/f3", Bucket: "b", MinioPrefix: "p3/", ExpectedSize: 300},
		{EpisodeID: "ep_4", DatasetType: "v22", TaskGroup: "tg2", FolderName: "f4", LocalRelPath: "tg2/f4", Bucket: "b", MinioPrefix: "p4/", ExpectedSize: 400},
	}
	manifestSummary := model.ManifestSummary{
		ManifestID:  "m_csv_1",
		Name:        "csv_test",
		SourceSQL:   "SELECT 1",
		DatasetType: "v22",
		TotalItems:  int64(len(mItems)),
	}
	if _, err := store.CreateManifestWithItems(ctx, manifestSummary, mItems); err != nil {
		t.Fatalf("创建清单失败: %v", err)
	}

	runSummary := model.DownloadRunSummary{
		RunID:      "run_csv_1",
		RunName:    "csv_run",
		ManifestID: "m_csv_1",
		Status:     model.RunStatusRunning,
		TotalItems: 4,
	}
	d1Dir := t.TempDir()
	d2Dir := t.TempDir()
	runDisks := []model.DownloadRunDisk{
		{RunID: "run_csv_1", DiskUUID: "d1", Label: "D1", MountPoint: d1Dir, DataRoot: d1Dir, RuntimeState: model.DiskStateOnline, AssignedItems: 3},
		{RunID: "run_csv_1", DiskUUID: "d2", Label: "D2", MountPoint: d2Dir, DataRoot: d2Dir, RuntimeState: model.DiskStateOnline, AssignedItems: 1},
	}
	runItems := []model.DownloadRunItemView{
		{ManifestItemID: 1, EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p1/", TaskGroup: "tg1", AssignedDiskUUID: "d1", Status: model.ItemStatusCompleted, LocalRelPath: "tg1/f1", FileCount: 2, ActualBytes: 100},
		{ManifestItemID: 2, EpisodeID: "ep_2", Bucket: "b", MinioPrefix: "p2/", TaskGroup: "tg1", AssignedDiskUUID: "d1", Status: model.ItemStatusCompleted, LocalRelPath: "tg1/f2", FileCount: 3, ActualBytes: 200},
		{ManifestItemID: 3, EpisodeID: "ep_3", Bucket: "b", MinioPrefix: "p3/", TaskGroup: "tg1", AssignedDiskUUID: "d1", Status: model.ItemStatusPending, LocalRelPath: "tg1/f3"},
		{ManifestItemID: 4, EpisodeID: "ep_4", Bucket: "b", MinioPrefix: "p4/", TaskGroup: "tg2", AssignedDiskUUID: "d2", Status: model.ItemStatusCompleted, LocalRelPath: "tg2/f4", FileCount: 1, ActualBytes: 400},
	}
	if err := store.CreateDownloadRun(ctx, runSummary, runDisks, runItems); err != nil {
		t.Fatalf("创建批次失败: %v", err)
	}

	w1 := NewDiskCSVWriter(d1Dir, "run_csv_1")
	exported, err := w1.ExportAtomicFromStore(ctx, store, "run_csv_1", "d1")
	if err != nil {
		t.Fatalf("从 SQLite 原子导出 d1 清单失败: %v", err)
	}
	if exported != 2 {
		t.Fatalf("d1 仅应导出 2 条 COMPLETED 记录，实际=%d", exported)
	}

	raw, err := os.ReadFile(filepath.Join(d1Dir, "manifest_run_csv_1.csv"))
	if err != nil {
		t.Fatalf("读取 d1 CSV 失败: %v", err)
	}
	content := string(raw[3:])
	if !strings.Contains(content, "ep_1") || !strings.Contains(content, "ep_2") {
		t.Fatalf("d1 CSV 缺少已完成记录: %s", content)
	}
	if strings.Contains(content, "ep_3") || strings.Contains(content, "ep_4") {
		t.Fatalf("d1 CSV 不应包含 PENDING 或其他盘记录: %s", content)
	}
}

func TestDiskWorkerResumeChecksOnlineAndRefreshesMount(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "resume_test.db")
	store, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	diskMgr := disk.NewManager(store)
	mountDir := t.TempDir()
	regView, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint:     mountDir,
		Label:          "HDD-Resume",
		DataSubdir:     "minio_data",
		ReserveBytes:   0,
		MaxConcurrency: 2,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("注册测试盘失败: %v", err)
	}

	mgr := &Manager{store: store, diskMgr: diskMgr}
	ar := &activeRun{mgr: mgr, runID: "run_resume_1"}
	w := NewDiskWorker(ar, model.DownloadRunDisk{
		RunID:        "run_resume_1",
		DiskUUID:     regView.DiskUUID,
		Label:        regView.Label,
		MountPoint:   mountDir,
		DataRoot:     regView.DataRoot,
		RuntimeState: model.DiskStatePaused,
	}, 0, 2, nil)

	// 1. 模拟暂停期间盘被拔出（身份文件不可访问）：Resume 应拒绝并保持 PAUSED
	idFile := filepath.Join(mountDir, disk.IdentityFileName)
	idBackup, err := os.ReadFile(idFile)
	if err != nil {
		t.Fatalf("读取身份文件失败: %v", err)
	}
	_ = os.Remove(idFile)

	if err := w.Resume(); err == nil {
		t.Fatalf("磁盘拔出未接回时 Resume 应返回错误")
	}
	if st, _, _, _ := w.StateSnapshot(); st != model.DiskStatePaused {
		t.Fatalf("离线拒绝恢复后应保持 PAUSED，实际=%s", st)
	}

	// 2. 模拟盘重新插回，且旧设备号失效 + 有残留 .staging：Resume 应成功刷新设备号并清理残片
	if err := os.WriteFile(idFile, idBackup, 0o644); err != nil {
		t.Fatalf("恢复身份文件失败: %v", err)
	}
	stagingLeftover := filepath.Join(regView.DataRoot, ".staging", "run_resume_1", "ep_old_1")
	if err := os.MkdirAll(stagingLeftover, 0o755); err != nil {
		t.Fatalf("创建残留 .staging 失败: %v", err)
	}
	w.mu.Lock()
	w.expectedDevID = 999999999 // 故意置为过期设备号
	w.mu.Unlock()

	if err := w.Resume(); err != nil {
		t.Fatalf("磁盘重新插回后 Resume 应成功，实际失败: %v", err)
	}
	if st, _, _, _ := w.StateSnapshot(); st != model.DiskStateOnline {
		t.Fatalf("恢复后期望 ONLINE，实际=%s", st)
	}
	if _, statErr := os.Stat(stagingLeftover); !os.IsNotExist(statErr) {
		t.Fatalf("Resume 恢复前应清理旧批次 .staging 残片")
	}
	w.mu.Lock()
	refreshedDev := w.expectedDevID
	w.mu.Unlock()
	if refreshedDev == 999999999 {
		t.Fatalf("Resume 应刷新 expectedDevID，避免后续 CheckMountIntegrity 误报掉盘")
	}
}

func TestIsSinglePartMD5ETag(t *testing.T) {
	if !isSinglePartMD5ETag("d41d8cd98f00b204e9800998ecf8427e") {
		t.Fatalf("合法 32 位 MD5 ETag 校验应返回 true")
	}
	if isSinglePartMD5ETag("d41d8cd98f00b204e9800998ecf8427e-4") {
		t.Fatalf("多分片 ETag 不应作为整文件 MD5 校验")
	}
}

func TestSelectWriteBufBucketUpTo64MB(t *testing.T) {
	_, sz32 := selectWriteBufBucket(32*1024*1024, 200*1024*1024)
	if sz32 != 32*1024*1024 {
		t.Fatalf("32MB 配置期望命中 32MB 档位，实际=%d", sz32)
	}
	_, sz64 := selectWriteBufBucket(64*1024*1024, 512*1024*1024)
	if sz64 != 64*1024*1024 {
		t.Fatalf("64MB 配置期望命中 64MB 档位，实际=%d", sz64)
	}
	_, szClamped := selectWriteBufBucket(128*1024*1024, 512*1024*1024)
	if szClamped != 64*1024*1024 {
		t.Fatalf("超上限配置期望钳制到 64MB 档位，实际=%d", szClamped)
	}
	_, szSmall := selectWriteBufBucket(64*1024*1024, 128*1024)
	if szSmall != 256*1024 {
		t.Fatalf("128KB 小文件期望降档至 256KB，实际=%d", szSmall)
	}
}
