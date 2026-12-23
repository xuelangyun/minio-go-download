package disk

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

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
}
