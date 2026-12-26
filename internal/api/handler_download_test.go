package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"minio-downloader/internal/checker"
	"minio-downloader/internal/config"
	"minio-downloader/internal/disk"
	"minio-downloader/internal/downloader"
	"minio-downloader/internal/manifest"
	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
	"minio-downloader/internal/pg"
	"minio-downloader/internal/query"
	"minio-downloader/internal/sqlite"
	"minio-downloader/internal/telemetry"
)

func TestDownloadDiskRemovePreviewRemoveAndSelectiveResumeHTTP(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmpDir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(tmpDir, "api_remove.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	baseCfg := config.DefaultConfig()
	baseCfg.Server.DataDir = tmpDir
	baseCfg.MinIO.Endpoint = "127.0.0.1:1"
	rtCfg, err := config.NewRuntimeManager(ctx, baseCfg, store)
	if err != nil {
		t.Fatalf("初始化运行时配置失败: %v", err)
	}
	cur := rtCfg.Get()
	pgCli := pg.NewClient(cur.PG)
	defer pgCli.Close()
	minioCli := minioext.NewClient(cur.MinIO)
	querySvc := query.NewService(pgCli, minioCli, store)
	manifestSvc := manifest.NewService(store)
	diskMgr := disk.NewManager(store)
	dlMgr := downloader.NewManager(store, manifestSvc, diskMgr, minioCli, rtCfg)
	checkerEng := checker.NewEngine(pgCli, minioCli, store)
	hub := telemetry.NewHub(&testSampler{dlMgr: dlMgr, checkerEng: checkerEng})

	srv := NewServer(rtCfg, store, pgCli, minioCli, querySvc, manifestSvc, diskMgr, dlMgr, checkerEng, hub)
	router, err := srv.NewRouter()
	if err != nil {
		t.Fatalf("构建路由失败: %v", err)
	}
	ts := httptest.NewServer(router)
	defer ts.Close()

	dirA := filepath.Join(tmpDir, "disk_a")
	dirB := filepath.Join(tmpDir, "disk_b")
	dirOther := filepath.Join(tmpDir, "disk_other")
	for _, d := range []string{dirA, dirB, dirOther} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dB, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirB, Label: "盘B", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dOther, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirOther, Label: "无关盘C", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_api_ops", Name: "HTTP路由测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_1", LocalRelPath: "g1/ep_1", ExpectedSize: 1024},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_api_ops_1"
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "HTTP测试批次",
		Status: model.RunStatusPaused, TotalItems: 1, CompletedItems: 1, ExpectedBytes: 1024, DownloadedBytes: 1024, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: 1024, WrittenBytes: 1024},
	}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/ep_1", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: 1024, ActualBytes: 1024, TaskGroup: "g1"},
	}); err != nil {
		t.Fatal(err)
	}

	epDir := filepath.Join(dA.DataRoot, "g1", "ep_1")
	if err := os.MkdirAll(epDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(epDir, "a.bin"), make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. GET /remove-preview
	respPrev, err := http.Get(ts.URL + "/api/v1/downloads/runs/" + runID + "/disks/" + dA.DiskUUID + "/remove-preview")
	if err != nil {
		t.Fatalf("调用 remove-preview 失败: %v", err)
	}
	var prevOut model.ApiResponse[model.RemoveDiskPreview]
	if err := json.NewDecoder(respPrev.Body).Decode(&prevOut); err != nil {
		t.Fatalf("解析 remove-preview 失败: %v", err)
	}
	_ = respPrev.Body.Close()
	if respPrev.StatusCode != http.StatusOK || prevOut.Code != 0 || prevOut.Data.CompletedItems != 1 || !prevOut.Data.DiskOnline {
		t.Fatalf("remove-preview 返回异常: status=%d body=%+v", respPrev.StatusCode, prevOut)
	}

	// 2. POST /remove (delete_completed_data: true)
	rmBody, _ := json.Marshal(model.RemoveDiskRequest{DeleteCompletedData: true})
	respRm, err := http.Post(ts.URL+"/api/v1/downloads/runs/"+runID+"/disks/"+dA.DiskUUID+"/remove", "application/json", bytes.NewReader(rmBody))
	if err != nil {
		t.Fatalf("调用 remove 失败: %v", err)
	}
	var rmOut model.ApiResponse[model.ReassignResult]
	if err := json.NewDecoder(respRm.Body).Decode(&rmOut); err != nil {
		t.Fatalf("解析 remove 失败: %v", err)
	}
	_ = respRm.Body.Close()
	if respRm.StatusCode != http.StatusOK || rmOut.Code != 0 || !rmOut.Data.DiskRemoved || rmOut.Data.DeletedCompletedItems != 1 || rmOut.Data.UnassignedCount != 1 {
		t.Fatalf("remove 返回异常: status=%d body=%+v", respRm.StatusCode, rmOut)
	}
	if _, err := os.Stat(epDir); !os.IsNotExist(err) {
		t.Fatalf("期望已完成目录已物理删除: err=%v", err)
	}

	// 3. POST /resume 指定仅加入 dB，验证 dOther 不被误拉入
	resumeBody, _ := json.Marshal(model.ResumeRunRequest{DiskUUIDs: []string{dB.DiskUUID}})
	respRes, err := http.Post(ts.URL+"/api/v1/downloads/runs/"+runID+"/resume", "application/json", bytes.NewReader(resumeBody))
	if err != nil {
		t.Fatalf("调用 resume(disk_uuids) 失败: %v", err)
	}
	var resOut model.ApiResponse[model.EmptyResult]
	if err := json.NewDecoder(respRes.Body).Decode(&resOut); err != nil {
		t.Fatalf("解析 resume 失败: %v", err)
	}
	_ = respRes.Body.Close()
	defer func() {
		_ = dlMgr.PauseRun(context.Background(), runID)
	}()
	if respRes.StatusCode != http.StatusOK || resOut.Code != 0 {
		t.Fatalf("resume 返回异常: status=%d body=%+v", respRes.StatusCode, resOut)
	}

	detail, err := store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Disks) != 1 || detail.Disks[0].DiskUUID != dB.DiskUUID {
		t.Fatalf("期望仅绑定目标盘B(%s)，不含无关盘C(%s)，实际=%+v", dB.DiskUUID, dOther.DiskUUID, detail.Disks)
	}
}

func TestGetDownloadRunDetailProbesDiskPresenceAfterSameMountSwap(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmpDir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(tmpDir, "api_presence.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	baseCfg := config.DefaultConfig()
	baseCfg.Server.DataDir = tmpDir
	baseCfg.MinIO.Endpoint = "127.0.0.1:1"
	rtCfg, err := config.NewRuntimeManager(ctx, baseCfg, store)
	if err != nil {
		t.Fatalf("初始化运行时配置失败: %v", err)
	}
	cur := rtCfg.Get()
	pgCli := pg.NewClient(cur.PG)
	defer pgCli.Close()
	minioCli := minioext.NewClient(cur.MinIO)
	querySvc := query.NewService(pgCli, minioCli, store)
	manifestSvc := manifest.NewService(store)
	diskMgr := disk.NewManager(store)
	dlMgr := downloader.NewManager(store, manifestSvc, diskMgr, minioCli, rtCfg)
	checkerEng := checker.NewEngine(pgCli, minioCli, store)
	hub := telemetry.NewHub(&testSampler{dlMgr: dlMgr, checkerEng: checkerEng})

	srv := NewServer(rtCfg, store, pgCli, minioCli, querySvc, manifestSvc, diskMgr, dlMgr, checkerEng, hub)
	router, err := srv.NewRouter()
	if err != nil {
		t.Fatalf("构建路由失败: %v", err)
	}
	ts := httptest.NewServer(router)
	defer ts.Close()

	slot := filepath.Join(tmpDir, "temdata1")
	if err := os.MkdirAll(slot, 0o755); err != nil {
		t.Fatal(err)
	}
	dOld, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: slot, Label: "旧盘1", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_presence", Name: "归档盘在位核验测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_1", LocalRelPath: "g1/ep_1", ExpectedSize: 1024},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	// 创建一个已完结批次（COMPLETED）与一个已暂停批次（PAUSED），均绑定旧盘且快照状态为 ONLINE
	for _, tc := range []struct {
		runID  string
		status string
	}{
		{runID: "run_done_presence", status: model.RunStatusCompleted},
		{runID: "run_paused_presence", status: model.RunStatusPaused},
	} {
		if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
			RunID: tc.runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: tc.runID,
			Status: tc.status, TotalItems: 1, CompletedItems: 1, ExpectedBytes: 1024, DownloadedBytes: 1024, CreatedAt: now, StartedAt: now,
		}, []model.DownloadRunDisk{
			{RunID: tc.runID, DiskUUID: dOld.DiskUUID, Label: dOld.Label, MountPoint: slot, DataRoot: dOld.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: 1024, WrittenBytes: 1024},
		}, []model.DownloadRunItemView{
			{RunID: tc.runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dOld.DiskUUID, LocalRelPath: "g1/ep_1", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: 1024, ActualBytes: 1024, TaskGroup: "g1"},
		}); err != nil {
			t.Fatal(err)
		}
	}

	fetchDetail := func(runID string) model.DownloadRunDetail {
		resp, err := http.Get(ts.URL + "/api/v1/downloads/runs/" + runID)
		if err != nil {
			t.Fatalf("GET detail(%s) 失败: %v", runID, err)
		}
		defer resp.Body.Close()
		var out model.ApiResponse[model.DownloadRunDetail]
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("解析 detail(%s) 失败: %v", runID, err)
		}
		if resp.StatusCode != http.StatusOK || out.Code != 0 {
			t.Fatalf("detail(%s) 返回异常: status=%d body=%+v", runID, resp.StatusCode, out)
		}
		return out.Data
	}

	// 1. 换盘前：原盘仍在位，disk_online 应为 true
	beforeDone := fetchDetail("run_done_presence")
	if len(beforeDone.Disks) != 1 || beforeDone.Disks[0].DiskOnline == nil || !*beforeDone.Disks[0].DiskOnline {
		t.Fatalf("换盘前原盘应在位: %+v", beforeDone.Disks)
	}

	// 2. 模拟同挂载点拔掉旧盘换上新盘并注册（生成新 UUID）
	if err := os.Remove(filepath.Join(slot, disk.IdentityFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: slot, Label: "新盘2", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. 换盘后：已完结批次与暂停批次详情均应实时识别旧盘不在位（disk_online=false 且带换盘原因），同时保留历史快照 runtime_state 不破坏数据
	for _, runID := range []string{"run_done_presence", "run_paused_presence"} {
		after := fetchDetail(runID)
		if len(after.Disks) != 1 {
			t.Fatalf("%s 期望 1 块绑定盘，实际=%d", runID, len(after.Disks))
		}
		d := after.Disks[0]
		if d.DiskOnline == nil || *d.DiskOnline {
			t.Fatalf("%s 换盘后期望 disk_online=false，实际=%+v", runID, d)
		}
		if d.DiskOfflineReason == "" {
			t.Fatalf("%s 换盘后期望返回明确 disk_offline_reason，实际为空", runID)
		}
		if d.RuntimeState != model.DiskStateOnline {
			t.Fatalf("%s 历史表 runtime_state 不应被破坏，实际=%s", runID, d.RuntimeState)
		}
	}
}

func TestSystemShutdownDrainAndForceAbortHTTP(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmpDir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(tmpDir, "api_shutdown_drain.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	baseCfg := config.DefaultConfig()
	baseCfg.Server.DataDir = tmpDir
	baseCfg.MinIO.Endpoint = "127.0.0.1:1"
	rtCfg, err := config.NewRuntimeManager(ctx, baseCfg, store)
	if err != nil {
		t.Fatalf("初始化运行时配置失败: %v", err)
	}
	cur := rtCfg.Get()
	pgCli := pg.NewClient(cur.PG)
	defer pgCli.Close()
	minioCli := minioext.NewClient(cur.MinIO)
	querySvc := query.NewService(pgCli, minioCli, store)
	manifestSvc := manifest.NewService(store)
	diskMgr := disk.NewManager(store)
	dlMgr := downloader.NewManager(store, manifestSvc, diskMgr, minioCli, rtCfg)
	checkerEng := checker.NewEngine(pgCli, minioCli, store)
	hub := telemetry.NewHub(&testSampler{dlMgr: dlMgr, checkerEng: checkerEng})

	srv := NewServer(rtCfg, store, pgCli, minioCli, querySvc, manifestSvc, diskMgr, dlMgr, checkerEng, hub)
	startCh := make(chan model.SystemShutdownRequest, 1)
	abortCh := make(chan struct{}, 1)
	srv.SetShutdownHandlers(
		func(req model.SystemShutdownRequest, _ string) {
			startCh <- req
		},
		func() {
			abortCh <- struct{}{}
		},
	)
	router, err := srv.NewRouter()
	if err != nil {
		t.Fatalf("构建路由失败: %v", err)
	}
	ts := httptest.NewServer(router)
	defer ts.Close()

	// 1. 首次触发默认 Drain 模式安全退出
	drainTrue := true
	body1, _ := json.Marshal(model.SystemShutdownRequest{DrainInFlight: &drainTrue, DrainTimeoutSec: 90})
	resp1, err := http.Post(ts.URL+"/api/v1/system/shutdown", "application/json", bytes.NewReader(body1))
	if err != nil {
		t.Fatalf("触发 Drain 安全退出失败: %v", err)
	}
	var out1 model.ApiResponse[model.SystemShutdownResult]
	if err := json.NewDecoder(resp1.Body).Decode(&out1); err != nil {
		t.Fatal(err)
	}
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK || out1.Code != 0 || !out1.Data.Accepted || !out1.Data.DrainInFlight || out1.Data.AlreadyShuttingDown {
		t.Fatalf("首次 Drain 退出返回异常: status=%d body=%+v", resp1.StatusCode, out1)
	}

	select {
	case req := <-startCh:
		if req.DrainInFlight == nil || !*req.DrainInFlight || req.DrainTimeoutSec != 90 {
			t.Fatalf("安全退出回调参数不符: %+v", req)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("安全退出回调未在 1s 内触发")
	}

	// 验证快照已进入 drain 状态
	snap1 := srv.ShutdownStatusSnapshot()
	if snap1 == nil || !snap1.Active || snap1.Mode != "drain" || snap1.TimeoutSec != 90 {
		t.Fatalf("期望 ShutdownStatusSnapshot 为 drain(90s)，实际=%+v", snap1)
	}

	// 2. 收尾期间请求 force_abort_now=true 立即中止
	body2, _ := json.Marshal(model.SystemShutdownRequest{ForceAbortNow: true})
	resp2, err := http.Post(ts.URL+"/api/v1/system/shutdown", "application/json", bytes.NewReader(body2))
	if err != nil {
		t.Fatalf("触发立即中止失败: %v", err)
	}
	var out2 model.ApiResponse[model.SystemShutdownResult]
	if err := json.NewDecoder(resp2.Body).Decode(&out2); err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || out2.Code != 0 || !out2.Data.AlreadyShuttingDown || !out2.Data.ForceAborted || out2.Data.DrainInFlight {
		t.Fatalf("立即中止返回异常: status=%d body=%+v", resp2.StatusCode, out2)
	}

	select {
	case <-abortCh:
	case <-time.After(1 * time.Second):
		t.Fatalf("强制中止回调未在 1s 内触发")
	}

	snap2 := srv.ShutdownStatusSnapshot()
	if snap2 == nil || snap2.Mode != "immediate" {
		t.Fatalf("强制中止后期望快照切换为 immediate，实际=%+v", snap2)
	}
}

func TestGetDownloadRunDetailReturnsDiskTaskGroupsSortedByBytes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmpDir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(tmpDir, "api_disk_task_groups.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	baseCfg := config.DefaultConfig()
	baseCfg.Server.DataDir = tmpDir
	baseCfg.MinIO.Endpoint = "127.0.0.1:1"
	rtCfg, err := config.NewRuntimeManager(ctx, baseCfg, store)
	if err != nil {
		t.Fatalf("初始化运行时配置失败: %v", err)
	}
	cur := rtCfg.Get()
	pgCli := pg.NewClient(cur.PG)
	defer pgCli.Close()
	minioCli := minioext.NewClient(cur.MinIO)
	querySvc := query.NewService(pgCli, minioCli, store)
	manifestSvc := manifest.NewService(store)
	diskMgr := disk.NewManager(store)
	dlMgr := downloader.NewManager(store, manifestSvc, diskMgr, minioCli, rtCfg)
	checkerEng := checker.NewEngine(pgCli, minioCli, store)
	hub := telemetry.NewHub(&testSampler{dlMgr: dlMgr, checkerEng: checkerEng})

	srv := NewServer(rtCfg, store, pgCli, minioCli, querySvc, manifestSvc, diskMgr, dlMgr, checkerEng, hub)
	router, err := srv.NewRouter()
	if err != nil {
		t.Fatalf("构建路由失败: %v", err)
	}
	ts := httptest.NewServer(router)
	defer ts.Close()

	dirA := filepath.Join(tmpDir, "disk_tg_a")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "任务组测试盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_disk_tg", Name: "任务组展示清单", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "e1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "task_small", FolderName: "e1", LocalRelPath: "task_small/e1", ExpectedSize: 100},
		{EpisodeID: "e2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "task_big", FolderName: "e2", LocalRelPath: "task_big/e2", ExpectedSize: 500},
		{EpisodeID: "e3", Bucket: "b", MinioPrefix: "p/3/", TaskGroup: "task_big", FolderName: "e3", LocalRelPath: "task_big/e3", ExpectedSize: 700},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_disk_tg"
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "任务组展示批次",
		Status: model.RunStatusPaused, TotalItems: 3, ExpectedBytes: 1300, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dirA, DataRoot: dA.DataRoot, RuntimeState: model.DiskStateOnline, AssignedItems: 3, AssignedBytes: 1300},
	}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_small/e1", Status: model.ItemStatusPending, ExpectedBytes: 100, TaskGroup: "task_small"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_big/e2", Status: model.ItemStatusPending, ExpectedBytes: 500, TaskGroup: "task_big"},
		{RunID: runID, ManifestItemID: manItems.Items[2].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_big/e3", Status: model.ItemStatusPending, ExpectedBytes: 700, TaskGroup: "task_big"},
	}); err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(ts.URL + "/api/v1/downloads/runs/" + runID)
	if err != nil {
		t.Fatalf("请求批次详情失败: %v", err)
	}
	defer resp.Body.Close()

	var out model.ApiResponse[model.DownloadRunDetail]
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("解码批次详情失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK || out.Code != 0 || len(out.Data.Disks) != 1 {
		t.Fatalf("批次详情返回异常: status=%d body=%+v", resp.StatusCode, out)
	}
	groups := out.Data.Disks[0].TaskGroups
	if len(groups) != 2 {
		t.Fatalf("期望返回 2 个 task_group，实际=%+v", groups)
	}
	if groups[0].TaskGroup != "task_big" || groups[0].ItemCount != 2 || groups[0].ExpectedBytes != 1200 {
		t.Fatalf("第 1 个应为体量最大的 task_big(2条/1200B)，实际=%+v", groups[0])
	}
	if groups[1].TaskGroup != "task_small" || groups[1].ItemCount != 1 || groups[1].ExpectedBytes != 100 {
		t.Fatalf("第 2 个应为 task_small(1条/100B)，实际=%+v", groups[1])
	}
}
