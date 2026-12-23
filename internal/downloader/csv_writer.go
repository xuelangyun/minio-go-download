package downloader

import (
	"bufio"
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

const (
	csvExportPageSize    = 2000
	csvExportBufSizeByte = 256 * 1024
)

var csvHeader = []string{
	"episode_id",
	"dataset_type",
	"task_group",
	"parent_dir",
	"folder_name",
	"bucket",
	"minio_prefix",
	"local_rel_path",
	"file_count",
	"actual_bytes",
	"duration_sec",
	"disk_uuid",
	"completed_at",
	"extra_meta_json",
}

// completedItemsPager 抽象从 SQLite 按主键游标分页读取某盘已完成条目的能力。
type completedItemsPager interface {
	FetchDiskCompletedItemsPage(ctx context.Context, runID, diskUUID string, afterID int64, limit int) ([]model.DownloadRunItemView, error)
}

// DiskCSVWriter 维护单块磁盘根目录的随盘交付清单 manifest_<run_id>.csv（UTF-8 BOM + 临时文件原子替换）。
type DiskCSVWriter struct {
	mu       sync.Mutex
	exportMu sync.Mutex
	filePath string
}

// NewDiskCSVWriter 创建指定盘的随盘清单原子导出器。
func NewDiskCSVWriter(dataRoot, runID string) *DiskCSVWriter {
	fileName := fmt.Sprintf("manifest_%s.csv", disk.SanitizePathSegment(runID, 80))
	return &DiskCSVWriter{
		filePath: filepath.Join(dataRoot, fileName),
	}
}

// UpdateDataRoot 在盘符/挂载点重插变化后同步更新 CSV 输出路径。
func (w *DiskCSVWriter) UpdateDataRoot(dataRoot, runID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fileName := fmt.Sprintf("manifest_%s.csv", disk.SanitizePathSegment(runID, 80))
	w.filePath = filepath.Join(dataRoot, fileName)
}

// FilePath 返回当前随盘清单完整目标路径。
func (w *DiskCSVWriter) FilePath() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.filePath
}

// ExportAtomicFromStore 从 SQLite 分页读取指定磁盘的全部 COMPLETED 条目，
// 先写入同目录临时文件并 Sync，再通过原子 Rename 替换正式 manifest_<run_id>.csv。
// 若该盘没有任何已完成条目，则不生成空文件并返回 (0, nil)。
func (w *DiskCSVWriter) ExportAtomicFromStore(
	ctx context.Context,
	store completedItemsPager,
	runID, diskUUID string,
) (int, error) {
	if store == nil {
		return 0, nil
	}
	firstPage, err := store.FetchDiskCompletedItemsPage(ctx, runID, diskUUID, 0, csvExportPageSize)
	if err != nil {
		return 0, fmt.Errorf("读取随盘清单已完成条目失败: %w", err)
	}
	if len(firstPage) == 0 {
		return 0, nil
	}

	return w.exportAtomicWithPages(diskUUID, func(emit func(model.DownloadRunItemView) error) error {
		page := firstPage
		for len(page) > 0 {
			for _, it := range page {
				if err := emit(it); err != nil {
					return err
				}
			}
			if len(page) < csvExportPageSize {
				break
			}
			lastID := page[len(page)-1].ID
			nextPage, qErr := store.FetchDiskCompletedItemsPage(ctx, runID, diskUUID, lastID, csvExportPageSize)
			if qErr != nil {
				return fmt.Errorf("分页读取随盘清单已完成条目失败: %w", qErr)
			}
			page = nextPage
		}
		return nil
	})
}

// ExportAtomicFromItems 直接将内存中的已完成条目列表一次性原子导出为随盘 manifest_<run_id>.csv（主要用于单测或离线导出）。
func (w *DiskCSVWriter) ExportAtomicFromItems(items []model.DownloadRunItemView, diskUUID string) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	return w.exportAtomicWithPages(diskUUID, func(emit func(model.DownloadRunItemView) error) error {
		for _, it := range items {
			if err := emit(it); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *DiskCSVWriter) exportAtomicWithPages(
	diskUUID string,
	iterate func(emit func(model.DownloadRunItemView) error) error,
) (int, error) {
	w.exportMu.Lock()
	defer w.exportMu.Unlock()

	w.mu.Lock()
	targetPath := w.filePath
	w.mu.Unlock()

	if strings.TrimSpace(targetPath) == "" {
		return 0, nil
	}

	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(disk.ToOSSafePath(dir), 0o755); err != nil {
		return 0, fmt.Errorf("创建随盘清单目录失败: %w", err)
	}

	tmpPath := fmt.Sprintf("%s.tmp.%d_%d", targetPath, os.Getpid(), time.Now().UnixNano())
	safeTmp := disk.ToOSSafePath(tmpPath)
	f, err := os.OpenFile(safeTmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, fmt.Errorf("创建随盘清单临时文件失败: %w", err)
	}

	committed := false
	defer func() {
		if !committed {
			_ = f.Close()
			_ = os.Remove(safeTmp)
		}
	}()

	bw := bufio.NewWriterSize(f, csvExportBufSizeByte)
	// 强制写入 UTF-8 BOM (\xEF\xBB\xBF)，保证 Windows Excel 双击中文不乱码
	if _, err := bw.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return 0, err
	}
	cw := csv.NewWriter(bw)
	if err := cw.Write(csvHeader); err != nil {
		return 0, err
	}

	seen := make(map[string]struct{}, 256)
	exported := 0
	fallbackNow := time.Now().Format(time.RFC3339)

	err = iterate(func(item model.DownloadRunItemView) error {
		dedupKey := item.EpisodeID + "\x00" + item.LocalRelPath
		if _, dup := seen[dedupKey]; dup {
			return nil
		}
		seen[dedupKey] = struct{}{}

		completedAt := strings.TrimSpace(item.UpdatedAt)
		if completedAt == "" {
			completedAt = fallbackNow
		}
		rec := []string{
			item.EpisodeID,
			item.DatasetType,
			item.TaskGroup,
			item.ParentDir,
			item.FolderName,
			item.Bucket,
			item.MinioPrefix,
			item.LocalRelPath,
			strconv.Itoa(item.FileCount),
			strconv.FormatInt(item.ActualBytes, 10),
			strconv.FormatFloat(item.DurationSec, 'f', 3, 64),
			diskUUID,
			completedAt,
			item.ExtraMetaJSON,
		}
		if wErr := cw.Write(rec); wErr != nil {
			return wErr
		}
		exported++
		return nil
	})
	if err != nil {
		return 0, err
	}

	cw.Flush()
	if err := cw.Error(); err != nil {
		return 0, err
	}
	if err := bw.Flush(); err != nil {
		return 0, err
	}
	if err := f.Sync(); err != nil {
		return 0, fmt.Errorf("随盘清单 Sync 落盘失败: %w", err)
	}
	if err := f.Close(); err != nil {
		return 0, fmt.Errorf("关闭随盘清单临时文件失败: %w", err)
	}
	if err := disk.RenameWithRetry(tmpPath, targetPath); err != nil {
		_ = os.Remove(safeTmp)
		return 0, fmt.Errorf("原子替换随盘清单失败: %w", err)
	}
	committed = true
	return exported, nil
}
