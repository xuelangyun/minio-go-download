package downloader

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

func TestClassifyTransferErrorIsolatesRemoteReadError(t *testing.T) {
	remoteNoSpace := wrapRemoteReadError("读取 MinIO 流失败", "bucket/ep1/a.mcap", errors.New("server error: no space left on device"))
	if kind := ClassifyTransferError(remoteNoSpace, true); kind != FaultNetwork {
		t.Fatalf("远端包含 no space left on device 的错误不应误判为本地满盘，实际=%v", kind)
	}
	if kind := ClassifyTransferError(remoteNoSpace, false); kind != FaultNetwork {
		t.Fatalf("远端读取错误即使在 mountHealthy=false 时也不应按远端文本误判，实际=%v", kind)
	}

	remoteIO := wrapRemoteReadError("列举 MinIO 前缀失败", "bucket/ep1", errors.New("input/output error"))
	if kind := ClassifyTransferError(remoteIO, false); kind != FaultNetwork {
		t.Fatalf("远端 I/O 错误应归类为 FaultNetwork，实际=%v", kind)
	}

	// 本地非远端包装的磁盘满错误仍应准确归类为 FaultDiskFull
	localNoSpace := errors.New("写入本地文件失败: no space left on device")
	if kind := ClassifyTransferError(localNoSpace, true); kind != FaultDiskFull {
		t.Fatalf("本地 no space left on device 应归类为 FaultDiskFull，实际=%v", kind)
	}
}

func TestFormatDiskFullDiagnosticWithStat(t *testing.T) {
	// 1. inode 耗尽但剩余空间充足
	inodeMsg := formatDiskFullDiagnosticWithStat(disk.DiskSpaceStat{
		TotalBytes:  8 * 1024 * 1024 * 1024 * 1024,
		FreeBytes:   2 * 1024 * 1024 * 1024 * 1024,
		TotalInodes: 1000000,
		FreeInodes:  0,
	}, 5*1024*1024*1024, "write failed: no space left on device")
	if !strings.Contains(inodeMsg, "inode 耗尽") {
		t.Fatalf("剩余空间充足但 inode=0 时应提示 inode 耗尽，实际=%q", inodeMsg)
	}

	// 2. 文件系统配额限制 EDQUOT
	quotaMsg := formatDiskFullDiagnosticWithStat(disk.DiskSpaceStat{
		TotalBytes: 1024 * 1024 * 1024 * 1024,
		FreeBytes:  500 * 1024 * 1024 * 1024,
	}, 5*1024*1024*1024, "write failed: disk quota exceeded")
	if !strings.Contains(quotaMsg, "EDQUOT") {
		t.Fatalf("配额超限应明确提示 EDQUOT，实际=%q", quotaMsg)
	}

	// 3. 普通空间不足附带实测剩余空间
	normalMsg := formatDiskFullDiagnosticWithStat(disk.DiskSpaceStat{
		TotalBytes:  1024 * 1024 * 1024 * 1024,
		FreeBytes:   2 * 1024 * 1024 * 1024,
		TotalInodes: 1000000,
		FreeInodes:  500000,
	}, 5*1024*1024*1024, "当前盘剩余空间不足")
	if !strings.Contains(normalMsg, "实测盘剩余") || !strings.Contains(normalMsg, "2.00 GiB") {
		t.Fatalf("普通空间不足应附带实测盘剩余容量，实际=%q", normalMsg)
	}
}

func TestDiskWorkerWaitForOtherInFlightForSpaceRecheck(t *testing.T) {
	ar := &activeRun{runID: "run_recheck"}
	w := NewDiskWorker(ar, model.DownloadRunDisk{
		DiskUUID:     "d1",
		Label:        "HDD-1",
		MountPoint:   t.TempDir(),
		DataRoot:     t.TempDir(),
		RuntimeState: model.DiskStateOnline,
	}, 0, 2, nil)

	// 1. 仅自身 1 条在途：不应等待，立刻返回 false
	w.mu.Lock()
	w.inFlight[101] = model.DownloadRunItemView{ID: 101}
	w.mu.Unlock()
	if waited := w.waitForOtherInFlightForSpaceRecheck(context.Background(), 101, 2*time.Second); waited {
		t.Fatalf("无其他并发在途 Episode 时不应等待")
	}

	// 2. 有另一条活跃在途项 102：101 进入等待，102 完成后广播唤醒返回 true
	w.mu.Lock()
	w.inFlight[102] = model.DownloadRunItemView{ID: 102}
	w.mu.Unlock()

	doneCh := make(chan bool, 1)
	go func() {
		doneCh <- w.waitForOtherInFlightForSpaceRecheck(context.Background(), 101, 2*time.Second)
	}()

	// 等 101 进入等待状态，同时验证 102 若也触发空间不足不会互相死等（activeOthers == 0 立即返回 false）
	time.Sleep(25 * time.Millisecond)
	if waitedSecond := w.waitForOtherInFlightForSpaceRecheck(context.Background(), 102, 2*time.Second); waitedSecond {
		t.Fatalf("第二条在途项遇到空间不足时不应与第一条互相死等")
	}

	// 模拟 102 正常完成并广播
	w.mu.Lock()
	delete(w.inFlight, 102)
	w.broadcastInFlightChangeLocked()
	w.mu.Unlock()

	select {
	case waited := <-doneCh:
		if !waited {
			t.Fatalf("另一条在途项完成后应唤醒 101 返回 true 触发复检")
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("101 未被 inFlight 变更广播及时唤醒")
	}
}

func TestCleanupOrphanStagingDirs(t *testing.T) {
	dataRoot := t.TempDir()
	stagingRoot := filepath.Join(dataRoot, ".staging")

	// 准备：1 个正式数据目录（绝不能动）、1 个活跃批次目录（保留）、2 个过期旧批次目录（清理）
	formalFile := filepath.Join(dataRoot, "task_a", "ep1", "ok.bin")
	activeFile := filepath.Join(stagingRoot, "run_active_1", "ep2_1", "part.bin")
	orphan1 := filepath.Join(stagingRoot, "run_old_1", "ep9_1", "junk.bin")
	orphan2 := filepath.Join(stagingRoot, "run_old_2", "ep10_2", "junk2.bin")

	for _, f := range []struct {
		path string
		size int
	}{
		{formalFile, 128},
		{activeFile, 256},
		{orphan1, 1024},
		{orphan2, 2048},
	} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
			t.Fatalf("准备测试目录失败: %v", err)
		}
		if err := os.WriteFile(f.path, make([]byte, f.size), 0o644); err != nil {
			t.Fatalf("写入测试文件失败: %v", err)
		}
	}

	removed, reclaimed := cleanupOrphanStagingDirs(dataRoot, map[string]struct{}{
		"run_active_1": {},
	})
	if removed != 2 {
		t.Fatalf("期望清理 2 个孤儿 .staging 目录，实际=%d", removed)
	}
	if reclaimed != 3072 {
		t.Fatalf("期望回收 3072 字节，实际=%d", reclaimed)
	}
	if _, err := os.Stat(formalFile); err != nil {
		t.Fatalf("正式数据目录不应受影响: %v", err)
	}
	if _, err := os.Stat(activeFile); err != nil {
		t.Fatalf("当前活跃批次 .staging 目录不应被删除: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stagingRoot, "run_old_1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("过期旧批次 run_old_1 应已被清理")
	}
	if _, err := os.Stat(filepath.Join(stagingRoot, "run_old_2")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("过期旧批次 run_old_2 应已被清理")
	}
}
