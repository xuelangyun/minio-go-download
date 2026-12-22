package disk

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"minio-downloader/internal/model"
	"minio-downloader/internal/sqlite"
)

func TestSanitizeAndBuildEpisodeRelPath(t *testing.T) {
	if got := SanitizePathSegment(`CON`, 80); got != "CON_dir" {
		t.Fatalf("Windows 保留设备名未规避: %s", got)
	}
	if got := SanitizePathSegment(`a:b/c*d?. `, 80); got != "a_b_c_d_" {
		t.Fatalf("非法字符净化异常: %s", got)
	}

	// sub_task_group 为空时必须省略该层
	rel1 := BuildEpisodeRelPath("抓取开关", "", "ep_001")
	if rel1 != "抓取开关/ep_001" {
		t.Fatalf("空 sub_task_group 应省略层级，实际=%s", rel1)
	}
	rel2 := BuildEpisodeRelPath("抓取开关", "job_99", "ep_001")
	if rel2 != "抓取开关/job_99/ep_001" {
		t.Fatalf("带 sub_task_group 路径异常: %s", rel2)
	}

	// 阻断 .. 路径穿越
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
}
