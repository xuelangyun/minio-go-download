package disk

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"minio-downloader/internal/model"
	"minio-downloader/internal/sqlite"
)

func TestSanitizeAndResolveLocalTarget(t *testing.T) {
	if got := SanitizePathSegment(`CON`, 80); got != "CON_dir" {
		t.Fatalf("Windows 保留设备名未规避: %s", got)
	}
	if got := SanitizePathSegment(`a:b/c*d?. `, 80); got != "a_b_c_d_" {
		t.Fatalf("非法字符净化异常: %s", got)
	}

	t1 := ResolveLocalTarget(LocalTargetInput{
		TaskGroup: "抓取开关",
		EpisodeID: "ep_001",
	})
	if t1.ParentDir != "抓取开关" || t1.FolderName != "ep_001" || t1.LocalRelPath != "抓取开关/ep_001" {
		t.Fatalf("默认回退目录异常: %+v", t1)
	}

	t2 := ResolveLocalTarget(LocalTargetInput{
		HasParentDir: true,
		ParentDir:    "抓取开关/job_99/子层",
		FolderName:   "7483ed4270cb4b59b905ccad050c21eb",
		TaskGroup:    "亲和组A",
		EpisodeID:    "41495",
	})
	if t2.ParentDir != "抓取开关/job_99/子层" || t2.FolderName != "7483ed4270cb4b59b905ccad050c21eb" || t2.LocalRelPath != "抓取开关/job_99/子层/7483ed4270cb4b59b905ccad050c21eb" {
		t.Fatalf("多级 parent_dir + 独立 folder_name 异常: %+v", t2)
	}

	t3 := ResolveLocalTarget(LocalTargetInput{
		ExplicitLocalRelPath: "data/41495_63529/7483ed4270cb4b59b905ccad050c21eb",
	})
	if t3.ParentDir != "data/41495_63529" || t3.FolderName != "7483ed4270cb4b59b905ccad050c21eb" || t3.LocalRelPath != "data/41495_63529/7483ed4270cb4b59b905ccad050c21eb" {
		t.Fatalf("显式 local_rel_path 拆分异常: %+v", t3)
	}

	t4 := ResolveLocalTarget(LocalTargetInput{
		HasParentDir: true,
		ParentDir:    "",
		FolderName:   "ep_root",
		TaskGroup:    "亲和组A",
	})
	if t4.ParentDir != "" || t4.LocalRelPath != "ep_root" {
		t.Fatalf("空 parent_dir 应置于根目录: %+v", t4)
	}

	safeObj := SanitizeObjectRelPath("../../etc/passwd")
	if strings.Contains(safeObj, "..") {
		t.Fatalf("未阻断路径穿越: %s", safeObj)
	}
}

func TestDiskRegisterIdentityAndBenchmark(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "disk_test.db")
	store, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	mgr := NewManager(store)
	mountDir := t.TempDir()
	view, err := mgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint:     mountDir,
		Label:          "SSD-Test",
		DataSubdir:     "minio_data",
		ReserveBytes:   1024,
		MaxConcurrency: 3,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("注册磁盘失败: %v", err)
	}
	if !view.Online || !view.IdentityValid || view.DiskUUID == "" {
		t.Fatalf("注册后磁盘状态异常: %+v", view)
	}

	id, err := ReadIdentityFile(mountDir)
	if err != nil || id == nil || id.DiskUUID != view.DiskUUID {
		t.Fatalf("身份文件校验失败: id=%+v err=%v", id, err)
	}
	if _, err := os.Stat(view.DataRoot); !os.IsNotExist(err) {
		t.Fatalf("注册磁盘时不应预先创建数据子目录(%s): err=%v", view.DataRoot, err)
	}
}

func TestReadMediaTypeFromSysfsRoot(t *testing.T) {
	if got := ParseRotationalValue("0\n"); got != MediaTypeSSD {
		t.Fatalf("rotational=0 期望 SSD，实际=%q", got)
	}
	if got := ParseRotationalValue("1\n"); got != MediaTypeHDD {
		t.Fatalf("rotational=1 期望 HDD，实际=%q", got)
	}
	if got := ParseRotationalValue("invalid"); got != "" {
		t.Fatalf("非法 rotational 期望空字符串，实际=%q", got)
	}

	sysRoot := t.TempDir()

	// 1. 跨平台验证块目录解析（规避 Windows 目录名不支持冒号 ":" 的限制）
	hddDir := filepath.Join(sysRoot, "sdah")
	if err := os.MkdirAll(filepath.Join(hddDir, "queue"), 0o755); err != nil {
		t.Fatalf("创建模拟 HDD 目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hddDir, "queue", "rotational"), []byte("1\n"), 0o644); err != nil {
		t.Fatalf("写入 rotational 失败: %v", err)
	}
	if got := readMediaTypeFromBlockDir(hddDir); got != MediaTypeHDD {
		t.Fatalf("整盘 rotational=1 期望 HDD，实际=%q", got)
	}
	// 分区子目录回溯父盘 queue/rotational
	partDir := filepath.Join(hddDir, "sdah1")
	if err := os.MkdirAll(partDir, 0o755); err != nil {
		t.Fatalf("创建模拟分区目录失败: %v", err)
	}
	if got := readMediaTypeFromBlockDir(partDir); got != MediaTypeHDD {
		t.Fatalf("分区回溯父盘期望 HDD，实际=%q", got)
	}

	// 2. SSD 整盘（rotational = 0 -> SSD）
	ssdDir := filepath.Join(sysRoot, "nvme0n1")
	if err := os.MkdirAll(filepath.Join(ssdDir, "queue"), 0o755); err != nil {
		t.Fatalf("创建模拟 SSD 目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ssdDir, "queue", "rotational"), []byte("0\n"), 0o644); err != nil {
		t.Fatalf("写入 SSD rotational 失败: %v", err)
	}
	if got := readMediaTypeFromBlockDir(ssdDir); got != MediaTypeSSD {
		t.Fatalf("整盘 rotational=0 期望 SSD，实际=%q", got)
	}

	// 3. device-mapper slaves 回退（含任意 HDD slave 时保守识别为 HDD）
	dmDir := filepath.Join(sysRoot, "dm-0")
	dmSlaveDir := filepath.Join(dmDir, "slaves", "sdah1", "queue")
	if err := os.MkdirAll(dmSlaveDir, 0o755); err != nil {
		t.Fatalf("创建模拟 dm slave 目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dmSlaveDir, "rotational"), []byte("1\n"), 0o644); err != nil {
		t.Fatalf("写入 dm slave rotational 失败: %v", err)
	}
	if got := readMediaTypeFromBlockDir(dmDir); got != MediaTypeHDD {
		t.Fatalf("dm slaves 包含 HDD 时期望 HDD，实际=%q", got)
	}

	// 4. Linux 真实 /sys/dev/block/<major>:<minor> 路径格式验证
	if runtime.GOOS != "windows" {
		blockQueue := filepath.Join(sysRoot, "dev", "block", "8:0", "queue")
		if err := os.MkdirAll(blockQueue, 0o755); err != nil {
			t.Fatalf("创建模拟 sysfs dev/block 目录失败: %v", err)
		}
		if err := os.WriteFile(filepath.Join(blockQueue, "rotational"), []byte("1\n"), 0o644); err != nil {
			t.Fatalf("写入 dev/block rotational 失败: %v", err)
		}
		if got := ReadMediaTypeFromSysfsRoot(sysRoot, 8, 0); got != MediaTypeHDD {
			t.Fatalf("dev/block/8:0 rotational=1 期望 HDD，实际=%q", got)
		}
	}
}

func TestParseSysfsBlockStatAndComputeIO(t *testing.T) {
	// 模拟 1 秒间隔：写入 204800 扇区 (= 100 MiB)，完成 200 次写，写耗时 4000ms (平均 20ms)，总 IO 耗时 850ms (85% util)，在途队列 2
	prevRaw := "100 0 2000 50 1000 0 100000 10000 0 5000 10000"
	curRaw := "110 0 4048 70 1200 0 304800 14000 2 5850 15000"

	prev, err := ParseSysfsBlockStat(prevRaw)
	if err != nil {
		t.Fatalf("解析 prev stat 失败: %v", err)
	}
	cur, err := ParseSysfsBlockStat(curRaw)
	if err != nil {
		t.Fatalf("解析 cur stat 失败: %v", err)
	}
	io := ComputeDiskIOStats("sdah", prev, cur, 1*time.Second)
	if !io.Supported || io.DeviceName != "sdah" || io.InFlight != 2 {
		t.Fatalf("基础字段异常: %+v", io)
	}
	if io.UtilPct != 85.0 {
		t.Fatalf("期望 util=85.0，实际=%.1f", io.UtilPct)
	}
	if io.WriteMBps != 100.0 {
		t.Fatalf("期望 write=100.0 MB/s，实际=%.1f", io.WriteMBps)
	}
	if io.ReadMBps != 1.0 {
		t.Fatalf("期望 read=1.0 MB/s，实际=%.1f", io.ReadMBps)
	}
	if io.WriteAwaitMs != 20.0 {
		t.Fatalf("期望 w_await=20.0 ms，实际=%.1f", io.WriteAwaitMs)
	}
}

func TestBenchmarkAlignedBufAndConcurrentMultiDisk(t *testing.T) {
	// 1. 验证 4 KiB 内存对齐与不可压缩随机内容
	buf := allocAlignedBenchmarkBuf(benchChunkBytes)
	if len(buf) != benchChunkBytes {
		t.Fatalf("期望缓冲长度 %d，实际 %d", benchChunkBytes, len(buf))
	}
	nonZero := 0
	for i := 0; i < 1024; i++ {
		if buf[i] != 0 {
			nonZero++
		}
	}
	if nonZero < 900 {
		t.Fatalf("伪随机缓冲区熵过低: nonZero=%d", nonZero)
	}

	// 2. 验证多盘同步并发测速：同时测 2 块盘并汇总聚合总速率，且不覆盖单盘历史 last_speed_mbps
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(tmp, "bench_multi.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	mgr := NewManager(store)
	dir1 := filepath.Join(tmp, "disk1")
	dir2 := filepath.Join(tmp, "disk2")
	_ = os.MkdirAll(dir1, 0o755)
	_ = os.MkdirAll(dir2, 0o755)

	d1, err := mgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint:     dir1,
		Label:          "盘1",
		DataSubdir:     "data",
		MaxConcurrency: 2,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("注册盘1失败: %v", err)
	}
	d2, err := mgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint:     dir2,
		Label:          "盘2",
		DataSubdir:     "data",
		MaxConcurrency: 2,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("注册盘2失败: %v", err)
	}

	// 先单盘测 64MB 验证稳态字段与 last_speed_mbps 更新
	singleRes, err := mgr.BenchmarkDisk(ctx, d1.DiskUUID, model.DiskBenchmarkRequest{SizeMB: 64})
	if err != nil {
		t.Fatalf("单盘测速失败: %v", err)
	}
	if singleRes.BytesWritten != 64*1024*1024 || singleRes.SpeedMBps <= 0 || singleRes.SteadySpeedMBps <= 0 {
		t.Fatalf("单盘测速结果异常: %+v", singleRes)
	}

	// 再两盘同时测 64MB 验证并发同步起跑与聚合统计
	batchRes, err := mgr.BenchmarkDisksConcurrent(ctx, model.DiskBatchBenchmarkRequest{
		DiskUUIDs: []string{d1.DiskUUID, d2.DiskUUID},
		SizeMB:    64,
	})
	if err != nil {
		t.Fatalf("多盘同时测速失败: %v", err)
	}
	if batchRes.DiskCount != 2 || batchRes.SuccessCount != 2 {
		t.Fatalf("期望 2 盘全部成功，实际: %+v", batchRes)
	}
	if batchRes.TotalBytes != 128*1024*1024 || batchRes.AggregateSpeedMBps <= 0 || batchRes.SummaryMessage == "" {
		t.Fatalf("聚合测速统计异常: %+v", batchRes)
	}
	// 验证测速临时文件及空盘遗留的数据子目录均已自动清理
	for _, root := range []string{d1.DataRoot, d2.DataRoot} {
		if _, err := os.Stat(root); !os.IsNotExist(err) {
			t.Fatalf("空盘测速结束后不应残留空数据目录(%s): err=%v", root, err)
		}
	}
}

func TestSyncLegacyAutoLabel(t *testing.T) {
	cases := []struct {
		name      string
		curLabel  string
		oldMount  string
		newMount  string
		curDev    string
		wantLabel string
		wantChg   bool
	}{
		{
			name:      "Linux 挂载点不变但 /dev/sdX 重启漂移",
			curLabel:  "/dev/sdb1 (/mnt/temdata1)",
			oldMount:  "/mnt/temdata1",
			newMount:  "/mnt/temdata1",
			curDev:    "/dev/sde1",
			wantLabel: "/dev/sde1 (/mnt/temdata1)",
			wantChg:   true,
		},
		{
			name:      "Linux 挂载点与 /dev/sdX 同时漂移",
			curLabel:  "/dev/sdb1 (/mnt/temdata1)",
			oldMount:  "/mnt/temdata1",
			newMount:  "/mnt/temdata3",
			curDev:    "/dev/sdf1",
			wantLabel: "/dev/sdf1 (/mnt/temdata3)",
			wantChg:   true,
		},
		{
			name:      "Linux 裸 /dev/sdX 备注名同步",
			curLabel:  "/dev/sdb1",
			oldMount:  "/mnt/temdata1",
			newMount:  "/mnt/temdata1",
			curDev:    "/dev/sdd1",
			wantLabel: "/dev/sdd1",
			wantChg:   true,
		},
		{
			name:      "Linux 新默认名称与自定义名称不被改写",
			curLabel:  "HDD-temdata1",
			oldMount:  "/mnt/temdata1",
			newMount:  "/mnt/temdata1",
			curDev:    "/dev/sde1",
			wantLabel: "HDD-temdata1",
			wantChg:   false,
		},
		{
			name:      "用户自定义名称在挂载点漂移时不被改写",
			curLabel:  "硬盘盒1号位-4T",
			oldMount:  "/mnt/temdata1",
			newMount:  "/mnt/temdata2",
			curDev:    "/dev/sde1",
			wantLabel: "硬盘盒1号位-4T",
			wantChg:   false,
		},
		{
			name:      "Windows 卷标带盘符漂移自动更新",
			curLabel:  `新加卷 (E:\)`,
			oldMount:  `E:\`,
			newMount:  `F:\`,
			curDev:    "新加卷",
			wantLabel: `新加卷 (F:\)`,
			wantChg:   true,
		},
		{
			name:      "Windows SSD-盘符 默认名漂移自动更新",
			curLabel:  "SSD-E",
			oldMount:  `E:\`,
			newMount:  `G:\`,
			curDev:    "",
			wantLabel: "SSD-G",
			wantChg:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := syncLegacyAutoLabel(tc.curLabel, tc.oldMount, tc.newMount, tc.curDev)
			if changed != tc.wantChg || got != tc.wantLabel {
				t.Fatalf("syncLegacyAutoLabel(%q, %q, %q, %q) = (%q, %v), want (%q, %v)",
					tc.curLabel, tc.oldMount, tc.newMount, tc.curDev, got, changed, tc.wantLabel, tc.wantChg)
			}
		})
	}
}

func TestReconcileScannedVolumesSyncsLegacyDevLabelAndNotifiesHook(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(tmp, "reconcile_label.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	mgr := NewManager(store)
	slot1 := filepath.Join(tmp, "temdata1")
	slot2 := filepath.Join(tmp, "temdata2")
	_ = os.MkdirAll(slot1, 0o755)
	_ = os.MkdirAll(slot2, 0o755)

	// 1. 注册旧版带 /dev/sdb1 前缀的磁盘，以及一块用户自定义命名的磁盘
	legacyDisk, err := mgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint:     slot1,
		Label:          "/dev/sdb1 (" + slot1 + ")",
		DataSubdir:     "minio_data",
		MaxConcurrency: 2,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("注册旧命名盘失败: %v", err)
	}
	customDisk, err := mgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint:     slot2,
		Label:          "硬盘盒2号位",
		DataSubdir:     "minio_data",
		MaxConcurrency: 2,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("注册自定义盘失败: %v", err)
	}

	synced := make(map[string]string)
	mgr.SetOnLabelSynced(func(diskUUID, newLabel string) {
		synced[diskUUID] = newLabel
	})

	vols := []model.DetectedVolume{
		{MountPoint: slot1, DeviceName: "/dev/sde1", FileSystem: "ext4"},
		{MountPoint: slot2, DeviceName: "/dev/sdf1", FileSystem: "ext4"},
	}
	if err := mgr.reconcileScannedVolumes(ctx, vols); err != nil {
		t.Fatalf("reconcileScannedVolumes 失败: %v", err)
	}

	wantLegacyLabel := "/dev/sde1 (" + slot1 + ")"
	gotLegacy, ok, err := store.GetRegisteredDisk(ctx, legacyDisk.DiskUUID)
	if err != nil || !ok {
		t.Fatalf("查询 legacyDisk 失败: ok=%v err=%v", ok, err)
	}
	if gotLegacy.Label != wantLegacyLabel {
		t.Fatalf("旧版 /dev/sdX 备注名应自动同步为 %q，实际=%q", wantLegacyLabel, gotLegacy.Label)
	}
	if id, err := ReadIdentityFile(slot1); err != nil || id == nil || id.Label != wantLegacyLabel {
		t.Fatalf("根目录 .minio_dl_disk.json 应同步更新为 %q，实际=%+v err=%v", wantLegacyLabel, id, err)
	}
	if synced[legacyDisk.DiskUUID] != wantLegacyLabel {
		t.Fatalf("期望触发热更新回调 %q，实际=%v", wantLegacyLabel, synced)
	}

	gotCustom, ok, err := store.GetRegisteredDisk(ctx, customDisk.DiskUUID)
	if err != nil || !ok {
		t.Fatalf("查询 customDisk 失败: ok=%v err=%v", ok, err)
	}
	if gotCustom.Label != "硬盘盒2号位" {
		t.Fatalf("用户自定义名称不应被改写，实际=%q", gotCustom.Label)
	}
	if _, called := synced[customDisk.DiskUUID]; called {
		t.Fatalf("未变更名称的磁盘不应触发回调")
	}
}
