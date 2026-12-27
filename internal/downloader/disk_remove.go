package downloader

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

const maxRemovePreviewSampleItems = 100

// resolveSafeEpisodeDir 严格校验并拼接待删除的 Episode 物理目录路径，
// 防止空路径、路径穿越或误删 DataRoot / .staging 根目录。
func resolveSafeEpisodeDir(dataRoot, localRelPath string) (string, error) {
	cleanRoot := filepath.Clean(strings.TrimSpace(dataRoot))
	if cleanRoot == "" || cleanRoot == "." || cleanRoot == string(filepath.Separator) {
		return "", fmt.Errorf("无效的数据根目录: %q", dataRoot)
	}
	// 禁止裸盘符根目录（如 E:\）作为待删父目录兜底
	if vol := filepath.VolumeName(cleanRoot); vol != "" && (cleanRoot == vol || cleanRoot == vol+string(filepath.Separator)) {
		return "", fmt.Errorf("拒绝以盘符根目录作为数据根目录: %q", dataRoot)
	}
	rel := strings.TrimSpace(localRelPath)
	if rel == "" {
		return "", fmt.Errorf("空相对路径")
	}
	normalizedRel := strings.ReplaceAll(rel, "\\", "/")
	cleanTarget := filepath.Clean(filepath.Join(cleanRoot, filepath.FromSlash(normalizedRel)))
	relCheck, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil || relCheck == "" || relCheck == "." || relCheck == ".." ||
		strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(relCheck) {
		return "", fmt.Errorf("目标路径越界(%s)", localRelPath)
	}
	if relCheck == ".staging" || strings.HasPrefix(relCheck, ".staging"+string(filepath.Separator)) {
		return "", fmt.Errorf("拒绝删除 .staging 内部目录(%s)", localRelPath)
	}
	if relCheck == consolidateStageDirName || strings.HasPrefix(relCheck, consolidateStageDirName+string(filepath.Separator)) {
		return "", fmt.Errorf("拒绝访问或操作 .consolidate_staging 内部目录(%s)", localRelPath)
	}
	return cleanTarget, nil
}

// cleanupEmptyParentsUpToRoot 逐级回收已清空的父目录（仅删除空目录，严格停在 dataRoot 之下）。
func cleanupEmptyParentsUpToRoot(dir, dataRoot string) {
	cleanRoot := filepath.Clean(dataRoot)
	cur := filepath.Clean(dir)
	for cur != "" && cur != cleanRoot {
		rel, err := filepath.Rel(cleanRoot, cur)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			break
		}
		if err := os.Remove(disk.ToOSSafePath(cur)); err != nil {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
}

// verifyDiskAccessibleForDeletion 校验目标盘物理在线且挂载/身份完整，返回最新的 mountPoint 与 dataRoot。
func (m *Manager) verifyDiskAccessibleForDeletion(
	ctx context.Context,
	diskUUID string,
	hintMount, hintDataRoot string,
	expectedDevID uint64,
	hasExpectedDev bool,
) (string, string, error) {
	if m.diskMgr != nil {
		if mp, dr, found := m.diskMgr.LocateDiskByUUID(ctx, diskUUID); found && mp != "" && dr != "" {
			if hasExpectedDev && strings.EqualFold(filepath.Clean(mp), filepath.Clean(hintMount)) {
				if err := disk.CheckMountIntegrity(mp, expectedDevID); err != nil {
					return "", "", fmt.Errorf("磁盘挂载完整性校验失败: %w", err)
				}
			}
			return mp, dr, nil
		}
	}
	// 兜底：兼容未在 diskMgr 注册的单测目录（仅当挂载路径存在且通过完整性校验）
	if hintMount != "" && hintDataRoot != "" {
		if hasExpectedDev {
			if err := disk.CheckMountIntegrity(hintMount, expectedDevID); err != nil {
				return "", "", fmt.Errorf("磁盘离线或挂载状态异常: %w", err)
			}
		}
		if st, err := os.Stat(disk.ToOSSafePath(hintMount)); err == nil && st.IsDir() {
			if id, idErr := disk.ReadIdentityFile(hintMount); idErr == nil && id != nil && id.DiskUUID != diskUUID {
				return "", "", fmt.Errorf("挂载点身份文件不匹配(期望 %s，实际 %s)", diskUUID, id.DiskUUID)
			}
			return hintMount, hintDataRoot, nil
		}
	}
	return "", "", fmt.Errorf("目标磁盘当前离线或未挂载，无法安全删除盘内已完成数据；请确认磁盘在线后再试，或选择「仅移出未完成项」")
}

// collectOtherActiveRunNamesUsingDisk 列出同时也在使用指定磁盘的其他活跃批次名称，供前端弹窗提示。
func (m *Manager) collectOtherActiveRunNamesUsingDisk(excludeRunID, diskUUID string) []string {
	m.mu.RLock()
	runs := make([]*activeRun, 0, len(m.activeRuns))
	for id, ar := range m.activeRuns {
		if id != excludeRunID {
			runs = append(runs, ar)
		}
	}
	m.mu.RUnlock()

	var names []string
	for _, ar := range runs {
		ar.mu.Lock()
		_, has := ar.workers[diskUUID]
		name := ar.runName
		ar.mu.Unlock()
		if has {
			names = append(names, name)
		}
	}
	return names
}

// PreviewRemoveDiskFromRun 预检移出指定磁盘时涉及的未完成项、已完成数据目录清单与随盘 CSV，供前端二次确认核对。
func (m *Manager) PreviewRemoveDiskFromRun(ctx context.Context, runID, diskUUID string) (model.RemoveDiskPreview, error) {
	detail, err := m.store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		return model.RemoveDiskPreview{}, err
	}
	var targetDisk *model.DownloadRunDisk
	for i := range detail.Disks {
		if detail.Disks[i].DiskUUID == diskUUID {
			targetDisk = &detail.Disks[i]
			break
		}
	}
	if targetDisk == nil {
		return model.RemoveDiskPreview{}, fmt.Errorf("批次未绑定该磁盘: %s", diskUUID)
	}

	mp := targetDisk.MountPoint
	dr := targetDisk.DataRoot
	var expectedDev uint64
	hasExpectedDev := false

	m.mu.RLock()
	ar := m.activeRuns[runID]
	m.mu.RUnlock()
	if ar != nil {
		ar.mu.Lock()
		w := ar.workers[diskUUID]
		ar.mu.Unlock()
		if w != nil {
			w.mu.Lock()
			if w.mountPoint != "" {
				mp = w.mountPoint
			}
			if w.dataRoot != "" {
				dr = w.dataRoot
			}
			expectedDev = w.expectedDevID
			hasExpectedDev = true
			w.mu.Unlock()
		}
	}

	resolvedMP, resolvedDR, accessErr := m.verifyDiskAccessibleForDeletion(ctx, diskUUID, mp, dr, expectedDev, hasExpectedDev)
	diskOnline := accessErr == nil
	if diskOnline {
		mp = resolvedMP
		dr = resolvedDR
	}

	sum, err := m.store.GetDiskRunItemStatusSummary(ctx, runID, diskUUID)
	if err != nil {
		return model.RemoveDiskPreview{}, err
	}

	completedRows, err := m.store.FetchDiskCompletedItemsPage(ctx, runID, diskUUID, 0, maxRemovePreviewSampleItems+1)
	if err != nil {
		return model.RemoveDiskPreview{}, err
	}
	sharedRelPaths, _ := m.store.ListOtherRunCompletedRelPaths(ctx, runID, diskUUID)
	hasMore := false
	if len(completedRows) > maxRemovePreviewSampleItems {
		hasMore = true
		completedRows = completedRows[:maxRemovePreviewSampleItems]
	}

	samples := make([]model.RemoveDiskItemPreview, 0, len(completedRows))
	for _, it := range completedRows {
		fullPath := ""
		exists := false
		if dr != "" && strings.TrimSpace(it.LocalRelPath) != "" {
			if safeDir, pErr := resolveSafeEpisodeDir(dr, it.LocalRelPath); pErr == nil {
				fullPath = safeDir
				if diskOnline {
					if _, stErr := os.Stat(disk.ToOSSafePath(safeDir)); stErr == nil {
						exists = true
					}
				}
			}
		}
		_, shared := sharedRelPaths[it.LocalRelPath]
		samples = append(samples, model.RemoveDiskItemPreview{
			ItemID:           it.ID,
			EpisodeID:        it.EpisodeID,
			LocalRelPath:     it.LocalRelPath,
			FullPath:         fullPath,
			FileCount:        it.FileCount,
			ActualBytes:      it.ActualBytes,
			ExistsOnDisk:     exists,
			SharedByOtherRun: shared,
		})
	}

	csvPath := ""
	csvExists := false
	if dr != "" {
		csvPath = NewDiskCSVWriter(dr, runID).FilePath()
		if diskOnline {
			if _, stErr := os.Stat(disk.ToOSSafePath(csvPath)); stErr == nil {
				csvExists = true
			}
		}
	}

	return model.RemoveDiskPreview{
		RunID:               runID,
		DiskUUID:            diskUUID,
		Label:               targetDisk.Label,
		MountPoint:          mp,
		DataRoot:            dr,
		DiskOnline:          diskOnline,
		PendingItems:        sum.Pending + sum.Downloading,
		CompletedItems:      sum.Completed,
		SkippedEmptyItems:   sum.SkippedEmpty,
		FailedItems:         sum.Failed,
		CompletedBytes:      sum.CompletedBytes,
		ManifestCSVPath:     csvPath,
		ManifestCSVExists:   csvExists,
		OtherActiveRunNames: m.collectOtherActiveRunNamesUsingDisk(runID, diskUUID),
		CompletedSample:     samples,
		HasMoreCompleted:    hasMore,
	}, nil
}

type diskCompletedDeleteOutcome struct {
	resetItems            []model.DownloadRunItemView
	deletedCompletedItems int64
	deletedCompletedBytes int64
	decCompleted          int64
	decSkipped            int64
	decFailed             int64
	decBytes              int64
	resetExpectedBytes    int64
	deleteErrors          []string
}

// deleteDiskCompletedDataAndCollectReset 物理删除指定盘上本批次全部已完成目录与随盘 CSV，
// 并返回需重置为 PENDING 重新改派的条目列表与内存计数器扣减量。
func (m *Manager) deleteDiskCompletedDataAndCollectReset(
	ctx context.Context,
	runID, diskUUID, dataRoot string,
) (diskCompletedDeleteOutcome, error) {
	var out diskCompletedDeleteOutcome
	sharedRelPaths, err := m.store.ListOtherRunCompletedRelPaths(ctx, runID, diskUUID)
	if err != nil {
		return out, fmt.Errorf("检查同盘其他批次引用目录失败: %w", err)
	}
	var cursorID int64
	parentDirs := make(map[string]struct{})
	for {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		page, err := m.store.FetchDiskNonPendingItemsPage(ctx, runID, diskUUID, cursorID, diskQueuePageSize)
		if err != nil {
			return out, fmt.Errorf("读取该盘历史条目失败: %w", err)
		}
		if len(page) == 0 {
			break
		}
		for _, it := range page {
			if err := ctx.Err(); err != nil {
				return out, err
			}
			if it.ID > cursorID {
				cursorID = it.ID
			}
			switch it.Status {
			case model.ItemStatusCompleted:
				if _, shared := sharedRelPaths[it.LocalRelPath]; !shared {
					targetDir, pErr := resolveSafeEpisodeDir(dataRoot, it.LocalRelPath)
					if pErr != nil {
						out.deleteErrors = append(out.deleteErrors, fmt.Sprintf("%s: %v", it.EpisodeID, pErr))
						continue
					}
					if rmErr := os.RemoveAll(disk.ToOSSafePath(targetDir)); rmErr != nil {
						out.deleteErrors = append(out.deleteErrors, fmt.Sprintf("%s: %v", it.EpisodeID, rmErr))
						continue
					}
					parentDirs[filepath.Dir(targetDir)] = struct{}{}
					out.deletedCompletedItems++
					out.deletedCompletedBytes += it.ActualBytes
				}
				out.decCompleted++
				out.decBytes += it.ActualBytes
			case model.ItemStatusSkippedEmpty:
				out.decSkipped++
			case model.ItemStatusFailed:
				out.decFailed++
			default:
				continue
			}

			if it.ExpectedBytes > 0 {
				out.resetExpectedBytes += it.ExpectedBytes
			}
			it.Status = model.ItemStatusPending
			it.FileCount = 0
			it.ActualBytes = 0
			it.RetryCount = 0
			it.ErrorMsg = ""
			out.resetItems = append(out.resetItems, it)
		}
		if len(page) < diskQueuePageSize {
			break
		}
	}

	// 按路径长度降序去重清理空父目录，避免同任务组数千条记录重复触发必然失败的 rmdir 系统调用
	if len(parentDirs) > 0 {
		dirs := make([]string, 0, len(parentDirs))
		for d := range parentDirs {
			dirs = append(dirs, d)
		}
		sort.Slice(dirs, func(i, j int) bool {
			return len(dirs[i]) > len(dirs[j])
		})
		for _, d := range dirs {
			cleanupEmptyParentsUpToRoot(d, dataRoot)
		}
	}

	// 删除本批次在该盘生成的随盘清单 CSV 与 .staging 残片，若数据子目录已完全清空则一并回收空目录
	if dataRoot != "" {
		if len(out.deleteErrors) == 0 {
			csvPath := NewDiskCSVWriter(dataRoot, runID).FilePath()
			_ = os.Remove(disk.ToOSSafePath(csvPath))
		}
		cleanupRunStagingDir(dataRoot, runID)
		_ = os.Remove(disk.ToOSSafePath(dataRoot))
	}
	return out, nil
}
