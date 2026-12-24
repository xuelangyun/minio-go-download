package downloader

import (
	"io/fs"
	"os"
	"path/filepath"

	"minio-downloader/internal/disk"
)

// cleanupOrphanStagingDirs 清理 <dataRoot>/.staging 下不属于任何活跃批次的过期暂存目录，
// 防止服务曾被 kill -9 或机器断电后遗留的旧 .staging 残片长期占用磁盘空间、导致后续批次误报或提前触发 FULL。
func cleanupOrphanStagingDirs(dataRoot string, activeRunIDs map[string]struct{}) (removedDirs int, reclaimedBytes int64) {
	if dataRoot == "" {
		return 0, 0
	}
	stagingRoot := filepath.Join(dataRoot, ".staging")
	entries, err := os.ReadDir(disk.ToOSSafePath(stagingRoot))
	if err != nil || len(entries) == 0 {
		return 0, 0
	}

	protected := make(map[string]struct{}, len(activeRunIDs))
	for id := range activeRunIDs {
		if id == "" {
			continue
		}
		protected[id] = struct{}{}
		if safe := disk.SanitizePathSegment(id, 64); safe != "" {
			protected[safe] = struct{}{}
		}
	}

	for _, entry := range entries {
		name := entry.Name()
		if _, keep := protected[name]; keep {
			continue
		}
		// 仅清理真实目录，跳过符号链接防止越界删除
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		target := filepath.Join(stagingRoot, name)
		sz := dirTotalBytes(target)
		if rmErr := os.RemoveAll(disk.ToOSSafePath(target)); rmErr == nil {
			removedDirs++
			reclaimedBytes += sz
		}
	}
	return removedDirs, reclaimedBytes
}

// cleanupRunStagingDir 清理指定磁盘下当前批次的 .staging/<run_id> 目录；
// 若清理后 .staging 根目录已为空，则顺手删除空 .staging（os.Remove 仅删除空目录，不影响其他并发活跃批次）。
func cleanupRunStagingDir(dataRoot, runID string) {
	if dataRoot == "" {
		return
	}
	stagingRoot := filepath.Join(dataRoot, ".staging")
	if safeRun := disk.SanitizePathSegment(runID, 64); safeRun != "" {
		_ = os.RemoveAll(disk.ToOSSafePath(filepath.Join(stagingRoot, safeRun)))
	}
	_ = os.Remove(disk.ToOSSafePath(stagingRoot))
}

func dirTotalBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(disk.ToOSSafePath(root), func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if info, iErr := d.Info(); iErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
