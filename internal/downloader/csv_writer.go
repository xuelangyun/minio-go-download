package downloader

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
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

// DiskCSVWriter 维护单块 SSD 根目录的随盘交付清单 manifest_<run_id>.csv（UTF-8 BOM + 去重增量写入）。
type DiskCSVWriter struct {
	mu       sync.Mutex
	filePath string
	seen     map[string]struct{}
	initialized bool
}

// NewDiskCSVWriter 创建指定盘的随盘清单写入器（支持断点续传自动加载已有记录去重）。
func NewDiskCSVWriter(dataRoot, runID string) *DiskCSVWriter {
	fileName := fmt.Sprintf("manifest_%s.csv", disk.SanitizePathSegment(runID, 80))
	return &DiskCSVWriter{
		filePath: filepath.Join(dataRoot, fileName),
		seen:     make(map[string]struct{}),
	}
}

// UpdateDataRoot 在盘符重插变化后同步更新 CSV 输出目录路径。
func (w *DiskCSVWriter) UpdateDataRoot(dataRoot, runID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fileName := fmt.Sprintf("manifest_%s.csv", disk.SanitizePathSegment(runID, 80))
	w.filePath = filepath.Join(dataRoot, fileName)
	w.initialized = false
}

// AppendCompleted 增量追加一条已完成 episode 到随盘 CSV（自动去重并立即 Flush）。
func (w *DiskCSVWriter) AppendCompleted(item model.DownloadRunItemView, diskUUID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if err := w.ensureInitLocked(); err != nil {
		return err
	}

	dedupKey := item.EpisodeID + "\x00" + item.LocalRelPath
	if _, exists := w.seen[dedupKey]; exists {
		return nil
	}

	safePath := disk.ToOSSafePath(w.filePath)
	f, err := os.OpenFile(safePath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	cw := csv.NewWriter(f)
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
		time.Now().Format(time.RFC3339),
		item.ExtraMetaJSON,
	}
	if err := cw.Write(rec); err != nil {
		return err
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return err
	}
	w.seen[dedupKey] = struct{}{}
	return nil
}

// ensureInitLocked 确保 CSV 文件存在（新建时强制写 UTF-8 BOM 与表头，已存在则加载去重集合）。
func (w *DiskCSVWriter) ensureInitLocked() error {
	if w.initialized {
		return nil
	}
	safePath := disk.ToOSSafePath(w.filePath)
	if err := os.MkdirAll(disk.ToOSSafePath(filepath.Dir(w.filePath)), 0o755); err != nil {
		return err
	}

	info, err := os.Stat(safePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if errors.Is(err, os.ErrNotExist) || info.Size() == 0 {
		f, createErr := os.OpenFile(safePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if createErr != nil {
			return createErr
		}
		// 强制写入 UTF-8 BOM (\xEF\xBB\xBF)，保证 Windows Excel 双击中文不乱码
		if _, wErr := f.Write([]byte{0xEF, 0xBB, 0xBF}); wErr != nil {
			_ = f.Close()
			return wErr
		}
		cw := csv.NewWriter(f)
		if wErr := cw.Write(csvHeader); wErr != nil {
			_ = f.Close()
			return wErr
		}
		cw.Flush()
		if wErr := cw.Error(); wErr != nil {
			_ = f.Close()
			return wErr
		}
		_ = f.Sync()
		_ = f.Close()
		w.initialized = true
		return nil
	}

	// 加载已有行用于断点续传去重
	f, openErr := os.Open(safePath)
	if openErr != nil {
		return openErr
	}
	defer f.Close()

	// 跳过可能存在的 UTF-8 BOM
	bom := make([]byte, 3)
	n, _ := f.Read(bom)
	if !(n == 3 && bom[0] == 0xEF && bom[1] == 0xBB && bom[2] == 0xBF) {
		_, _ = f.Seek(0, io.SeekStart)
	}

	cr := csv.NewReader(f)
	rowIdx := 0
	epCol := 0
	relCol := 7
	for {
		rec, rErr := cr.Read()
		if errors.Is(rErr, io.EOF) {
			break
		}
		if rErr != nil {
			break
		}
		rowIdx++
		if rowIdx == 1 {
			for idx, col := range rec {
				switch strings.TrimSpace(col) {
				case "episode_id":
					epCol = idx
				case "local_rel_path":
					relCol = idx
				}
			}
			continue // 跳过表头并动态识别去重列索引
		}
		if epCol < len(rec) && relCol < len(rec) {
			key := strings.TrimSpace(rec[epCol]) + "\x00" + strings.TrimSpace(rec[relCol])
			w.seen[key] = struct{}{}
		}
	}
	w.initialized = true
	return nil
}
