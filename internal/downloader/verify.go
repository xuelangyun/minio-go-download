package downloader

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
	"minio-downloader/internal/sqlite"
)

const (
	maxVerifyIssueSamples         = 200
	maxMisplacedProbeLimit        = 200 // 单盘大面积缺失时跨盘偏移探测预算上限，防止 O(N*M) 随机寻道放大
	verifyConsecutiveMissingLimit = 20  // 单盘连续缺失达到该阈值时触发数据根目录在位探针以防掉盘盲扫
	verifyRootCheckInterval       = 500 // 单盘每核验该条数复核一次数据根目录可访问性
)

// verifiedDiskLocation 记录单块绑定盘实时核验后的在线路径与状态。
type verifiedDiskLocation struct {
	diskUUID      string // 磁盘 UUID
	label         string // 磁盘备注名
	mountPoint    string // 实时或快照挂载点
	dataRoot      string // 数据根目录
	online        bool   // 是否在线且身份一致
	offlineReason string // 离线原因
}

// VerifyRunData 执行指定单盘或全批次的高效数据核对（默认仅校验单条 Episode 目录存在性，并关联归类移动轨迹与重复残留检查）。
func (m *Manager) VerifyRunData(ctx context.Context, runID string, req model.VerifyRunDataRequest) (model.RunVerificationReport, error) {
	if err := ctx.Err(); err != nil {
		return model.RunVerificationReport{}, err
	}
	if m.IsRunActivelyConsolidating(runID) {
		return model.RunVerificationReport{}, fmt.Errorf("该批次正在执行盘间任务归类，请先暂停或等待归类完成后再执行数据核对")
	}
	startedAt := time.Now()
	detail, err := m.store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		return model.RunVerificationReport{}, err
	}
	if m.IsRunActive(runID) {
		m.EnrichActiveRunDetail(ctx, &detail)
	}

	agg, err := m.store.GetRunAggregatedCounts(ctx, runID)
	if err != nil {
		return model.RunVerificationReport{}, err
	}

	scopeDisk := strings.TrimSpace(req.DiskUUID)
	// 先按优先级整理绑定盘标签映射，单盘核对时无需探测其他盘即可展示友好的目标盘名称
	orderedDisks := make([]model.DownloadRunDisk, len(detail.Disks))
	copy(orderedDisks, detail.Disks)
	sort.SliceStable(orderedDisks, func(i, j int) bool {
		return orderedDisks[i].PriorityOrder < orderedDisks[j].PriorityOrder
	})
	labelByUUID := make(map[string]string, len(orderedDisks))
	var scopedRunDisks []model.DownloadRunDisk
	var otherRunDisks []model.DownloadRunDisk
	for _, d := range orderedDisks {
		lbl := d.Label
		if lbl == "" {
			lbl = d.DiskUUID
		}
		labelByUUID[d.DiskUUID] = lbl
		if scopeDisk != "" {
			if d.DiskUUID == scopeDisk {
				scopedRunDisks = append(scopedRunDisks, d)
			} else {
				otherRunDisks = append(otherRunDisks, d)
			}
		}
	}
	if scopeDisk != "" && len(scopedRunDisks) == 0 {
		return model.RunVerificationReport{}, fmt.Errorf("批次未绑定该磁盘: %s", scopeDisk)
	}

	// 指定单盘时仅探测该盘在位状态；全批次核对时按优先级顺序逐盘探测
	targetRunDisks := orderedDisks
	if scopeDisk != "" {
		targetRunDisks = scopedRunDisks
	}
	locations := m.resolveRunDiskLocations(ctx, detail.Run.RunID, targetRunDisks)
	locByUUID := make(map[string]verifiedDiskLocation, len(locations))
	for _, loc := range locations {
		locByUUID[loc.diskUUID] = loc
	}

	// 读取归类移动汇总流量与待核查的移出源盘记录
	trafficRows, _ := m.store.GetDiskConsolidationMoveTraffic(ctx, runID)
	trafficByDisk := make(map[string]sqlite.DiskConsolidationTraffic, len(trafficRows))
	var movedTotalItems, movedTotalBytes int64
	for _, tr := range trafficRows {
		trafficByDisk[tr.DiskUUID] = tr
		movedTotalItems += tr.MovedInItems
		movedTotalBytes += tr.MovedInBytes
	}

	summaryByDisk := make(map[string]*model.DiskVerificationSummary, len(locations))
	for _, loc := range locations {
		if scopeDisk != "" && loc.diskUUID != scopeDisk {
			continue
		}
		tr := trafficByDisk[loc.diskUUID]
		csvExists := false
		if loc.online && loc.dataRoot != "" {
			csvPath := NewDiskCSVWriter(loc.dataRoot, runID).FilePath()
			if st, sErr := os.Stat(disk.ToOSSafePath(csvPath)); sErr == nil && !st.IsDir() {
				csvExists = true
			}
		}
		summaryByDisk[loc.diskUUID] = &model.DiskVerificationSummary{
			DiskUUID:          loc.diskUUID,
			Label:             loc.label,
			MountPoint:        loc.mountPoint,
			DataRoot:          loc.dataRoot,
			Online:            loc.online,
			OfflineReason:     loc.offlineReason,
			MovedInItems:      tr.MovedInItems,
			MovedInBytes:      tr.MovedInBytes,
			MovedOutItems:     tr.MovedOutItems,
			MovedOutBytes:     tr.MovedOutBytes,
			ManifestCSVExists: csvExists,
		}
	}

	// 按物理盘分组收集需实盘检查的 COMPLETED 行（SQLite 已按 local_rel_path 字典序输出）
	completedByDisk := make(map[string][]sqlite.RunVerifyItemRow)
	var unassignedItems int64
	if err := m.store.StreamRunVerifyItems(ctx, runID, scopeDisk, func(row sqlite.RunVerifyItemRow) error {
		if row.AssignedDiskUUID == "" {
			if row.Status == model.ItemStatusPending || row.Status == model.ItemStatusDownloading {
				unassignedItems++
			}
			return nil
		}
		ds, ok := summaryByDisk[row.AssignedDiskUUID]
		if !ok {
			return nil
		}
		ds.TotalAssignedItems++
		switch row.Status {
		case model.ItemStatusCompleted:
			effBytes := row.ActualBytes
			if effBytes <= 0 {
				effBytes = row.ExpectedBytes
			}
			ds.CompletedExpectedItems++
			ds.CompletedExpectedBytes += effBytes
			if !ds.Online {
				ds.OfflineUncheckedItems++
				ds.OfflineUncheckedBytes += effBytes
			} else {
				completedByDisk[row.AssignedDiskUUID] = append(completedByDisk[row.AssignedDiskUUID], row)
			}
		case model.ItemStatusSkippedEmpty:
			ds.SkippedEmptyItems++
		default:
			ds.PendingOrFailedItems++
		}
		return nil
	}); err != nil {
		return model.RunVerificationReport{}, err
	}

	// 其他在线绑定盘列表用于缺失目录的跨盘偏移探测（单盘模式仅在真实出现缺失目录时按需懒加载）
	otherDisksLoaded := scopeDisk == ""
	var onlineOtherDisks []verifiedDiskLocation
	if otherDisksLoaded {
		onlineOtherDisks = make([]verifiedDiskLocation, 0, len(locations))
		for _, loc := range locations {
			if loc.online && loc.dataRoot != "" {
				onlineOtherDisks = append(onlineOtherDisks, loc)
			}
		}
	}
	getOnlineOtherDisks := func() []verifiedDiskLocation {
		if !otherDisksLoaded {
			otherDisksLoaded = true
			if len(otherRunDisks) > 0 {
				resolvedOthers := m.resolveRunDiskLocations(ctx, detail.Run.RunID, otherRunDisks)
				for _, loc := range resolvedOthers {
					if loc.online && loc.dataRoot != "" {
						onlineOtherDisks = append(onlineOtherDisks, loc)
					}
				}
			}
		}
		return onlineOtherDisks
	}

	issues := make([]model.VerifyIssueSample, 0, 32)
	hasMoreIssues := false
	addIssue := func(sample model.VerifyIssueSample) {
		if len(issues) < maxVerifyIssueSamples {
			issues = append(issues, sample)
		} else {
			hasMoreIssues = true
		}
	}

	// 严格按优先级逐盘串行核验，每盘内部顺序单流 stat，避免同时扫描多块物理盘造成 I/O 争抢
	for _, dLoc := range locations {
		if err := ctx.Err(); err != nil {
			return model.RunVerificationReport{}, err
		}
		items := completedByDisk[dLoc.diskUUID]
		if len(items) == 0 {
			continue
		}
		dSum := summaryByDisk[dLoc.diskUUID]
		consecutiveMissing := 0
		misplacedProbes := 0
		for idx, it := range items {
			if err := ctx.Err(); err != nil {
				return model.RunVerificationReport{}, err
			}
			if idx > 0 && idx%verifyRootCheckInterval == 0 {
				if rootSt, rootErr := os.Stat(disk.ToOSSafePath(dLoc.dataRoot)); rootErr != nil || !rootSt.IsDir() {
					return model.RunVerificationReport{}, fmt.Errorf("核对期间检测到磁盘「%s」数据根目录不可访问（可能已掉线或拔出）: %v", dLoc.label, rootErr)
				}
			}
			effBytes := it.ActualBytes
			if effBytes <= 0 {
				effBytes = it.ExpectedBytes
			}
			targetDir, pErr := resolveSafeEpisodeDir(dLoc.dataRoot, it.LocalRelPath)
			if pErr != nil {
				dSum.MissingItems++
				dSum.MissingBytes += effBytes
				addIssue(model.VerifyIssueSample{
					IssueType:     model.VerifyIssueMissing,
					ItemID:        it.ItemID,
					EpisodeID:     it.EpisodeID,
					TaskGroup:     it.TaskGroup,
					DiskUUID:      dLoc.diskUUID,
					DiskLabel:     dLoc.label,
					LocalRelPath:  it.LocalRelPath,
					FullPath:      filepath.Join(dLoc.dataRoot, filepath.FromSlash(it.LocalRelPath)),
					ExpectedBytes: effBytes,
					Message:       fmt.Sprintf("路径非法: %v", pErr),
				})
				continue
			}
			st, stErr := os.Stat(disk.ToOSSafePath(targetDir))
			if stErr != nil || !st.IsDir() {
				consecutiveMissing++
				if consecutiveMissing >= verifyConsecutiveMissingLimit {
					if rootSt, rootErr := os.Stat(disk.ToOSSafePath(dLoc.dataRoot)); rootErr != nil || !rootSt.IsDir() {
						return model.RunVerificationReport{}, fmt.Errorf("核对期间检测到磁盘「%s」数据根目录不可访问（可能已掉线或拔出）: %v", dLoc.label, rootErr)
					}
					// 数据根目录仍存在，说明是业务目录缺失，重置连续计数防止每条都重复 stat 根目录
					consecutiveMissing = 0
				}

				// 缺失时在预算上限内顺带检查是否偏移落在了其他在线绑定盘上，防止大面积缺失引发 O(N*M) 跨盘随机寻道
				var foundLoc *verifiedDiskLocation
				if misplacedProbes < maxMisplacedProbeLimit {
					misplacedProbes++
					candidates := getOnlineOtherDisks()
					for i := range candidates {
						if err := ctx.Err(); err != nil {
							return model.RunVerificationReport{}, err
						}
						other := &candidates[i]
						if other.diskUUID == dLoc.diskUUID {
							continue
						}
						candDir, cErr := resolveSafeEpisodeDir(other.dataRoot, it.LocalRelPath)
						if cErr != nil {
							continue
						}
						if ost, oErr := os.Stat(disk.ToOSSafePath(candDir)); oErr == nil && ost.IsDir() {
							foundLoc = other
							break
						}
					}
				}
				dSum.MissingItems++
				dSum.MissingBytes += effBytes
				if foundLoc != nil {
					dSum.MisplacedItems++
					addIssue(model.VerifyIssueSample{
						IssueType:        model.VerifyIssueMisplaced,
						ItemID:           it.ItemID,
						EpisodeID:        it.EpisodeID,
						TaskGroup:        it.TaskGroup,
						DiskUUID:         dLoc.diskUUID,
						DiskLabel:        dLoc.label,
						LocalRelPath:     it.LocalRelPath,
						FullPath:         targetDir,
						ExpectedBytes:    effBytes,
						FoundOnDiskLabel: foundLoc.label,
						Message:          fmt.Sprintf("台账记录在「%s」，实际目录位于「%s」", dLoc.label, foundLoc.label),
					})
				} else {
					addIssue(model.VerifyIssueSample{
						IssueType:     model.VerifyIssueMissing,
						ItemID:        it.ItemID,
						EpisodeID:     it.EpisodeID,
						TaskGroup:     it.TaskGroup,
						DiskUUID:      dLoc.diskUUID,
						DiskLabel:     dLoc.label,
						LocalRelPath:  it.LocalRelPath,
						FullPath:      targetDir,
						ExpectedBytes: effBytes,
						Message:       "实盘未检测到该数据文件夹",
					})
				}
				continue
			}
			consecutiveMissing = 0

			if req.DeepCheckSize {
				diskBytes, wErr := measureDirTotalBytes(ctx, targetDir)
				if wErr != nil {
					if err := ctx.Err(); err != nil {
						return model.RunVerificationReport{}, err
					}
					dSum.SizeMismatchItems++
					addIssue(model.VerifyIssueSample{
						IssueType:       model.VerifyIssueSizeMismatch,
						ItemID:          it.ItemID,
						EpisodeID:       it.EpisodeID,
						TaskGroup:       it.TaskGroup,
						DiskUUID:        dLoc.diskUUID,
						DiskLabel:       dLoc.label,
						LocalRelPath:    it.LocalRelPath,
						FullPath:        targetDir,
						ExpectedBytes:   effBytes,
						ActualDiskBytes: diskBytes,
						Message:         fmt.Sprintf("遍历目录大小失败: %v", wErr),
					})
					continue
				}
				dSum.VerifiedItems++
				dSum.VerifiedBytes += diskBytes
				if it.ActualBytes > 0 && diskBytes != it.ActualBytes {
					dSum.SizeMismatchItems++
					addIssue(model.VerifyIssueSample{
						IssueType:       model.VerifyIssueSizeMismatch,
						ItemID:          it.ItemID,
						EpisodeID:       it.EpisodeID,
						TaskGroup:       it.TaskGroup,
						DiskUUID:        dLoc.diskUUID,
						DiskLabel:       dLoc.label,
						LocalRelPath:    it.LocalRelPath,
						FullPath:        targetDir,
						ExpectedBytes:   it.ActualBytes,
						ActualDiskBytes: diskBytes,
						Message:         fmt.Sprintf("目录实测大小与台账不一致（台账 %d B，实测 %d B）", it.ActualBytes, diskBytes),
					})
				} else if diskBytes == 0 && (it.ActualBytes > 0 || it.ExpectedBytes > 0) {
					dSum.SizeMismatchItems++
					addIssue(model.VerifyIssueSample{
						IssueType:       model.VerifyIssueSizeMismatch,
						ItemID:          it.ItemID,
						EpisodeID:       it.EpisodeID,
						TaskGroup:       it.TaskGroup,
						DiskUUID:        dLoc.diskUUID,
						DiskLabel:       dLoc.label,
						LocalRelPath:    it.LocalRelPath,
						FullPath:        targetDir,
						ExpectedBytes:   effBytes,
						ActualDiskBytes: 0,
						Message:         fmt.Sprintf("实盘目录为空（0 字节），台账预期 %d B", effBytes),
					})
				}
				continue
			}

			dSum.VerifiedItems++
			dSum.VerifiedBytes += effBytes
		}
	}

	// 反向检测已完成归类移出的源盘是否仍残留重复目录（自动排除同盘其他未取消批次共享引用的目录）
	movedOutRows, _ := m.store.ListMovedOutRelPaths(ctx, runID)
	if len(movedOutRows) > 0 {
		sharedCache := make(map[string]map[string]struct{})
		for _, mv := range movedOutRows {
			if err := ctx.Err(); err != nil {
				return model.RunVerificationReport{}, err
			}
			if scopeDisk != "" && mv.SrcDiskUUID != scopeDisk {
				continue
			}
			srcLoc, ok := locByUUID[mv.SrcDiskUUID]
			if !ok || !srcLoc.online || srcLoc.dataRoot == "" {
				continue
			}
			sharedSet, loaded := sharedCache[mv.SrcDiskUUID]
			if !loaded {
				sharedSet, _ = m.store.ListOtherRunCompletedRelPaths(ctx, runID, mv.SrcDiskUUID)
				sharedCache[mv.SrcDiskUUID] = sharedSet
			}
			if _, isShared := sharedSet[mv.LocalRelPath]; isShared {
				continue
			}
			oldDir, pErr := resolveSafeEpisodeDir(srcLoc.dataRoot, mv.LocalRelPath)
			if pErr != nil {
				continue
			}
			if st, sErr := os.Stat(disk.ToOSSafePath(oldDir)); sErr == nil && st.IsDir() {
				if ds, exists := summaryByDisk[mv.SrcDiskUUID]; exists {
					ds.ResidualDuplicateItems++
				}
				dstLabel := mv.DstDiskUUID
				if dl, dOk := locByUUID[mv.DstDiskUUID]; dOk {
					dstLabel = dl.label
				} else if lbl, lOk := labelByUUID[mv.DstDiskUUID]; lOk {
					dstLabel = lbl
				}
				addIssue(model.VerifyIssueSample{
					IssueType:        model.VerifyIssueDuplicateResidual,
					ItemID:           mv.RunItemID,
					EpisodeID:        mv.EpisodeID,
					TaskGroup:        mv.TaskGroup,
					DiskUUID:         srcLoc.diskUUID,
					DiskLabel:        srcLoc.label,
					LocalRelPath:     mv.LocalRelPath,
					FullPath:         oldDir,
					ExpectedBytes:    mv.ActualBytes,
					FoundOnDiskLabel: dstLabel,
					Message:          fmt.Sprintf("已归类移至「%s」，但原源盘仍残留旧目录（重复）", dstLabel),
				})
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return model.RunVerificationReport{}, err
	}
	// 无论单盘还是全批次核对，顶部批次总况中的待分配条数均统一反映批次真实待分配总数
	unassignedItems = detail.UnassignedItems

	diskSummaries := make([]model.DiskVerificationSummary, 0, len(summaryByDisk))
	var (
		totalVerifiedItems, totalVerifiedBytes int64
		totalMissingItems, totalMissingBytes   int64
		totalMisplacedItems                    int64
		totalSizeMismatch                      int64
		totalOfflineItems, totalOfflineBytes   int64
		totalResidualDup                       int64
		allOnlineComplete                      = true
	)
	for _, loc := range locations {
		ds, ok := summaryByDisk[loc.diskUUID]
		if !ok {
			continue
		}
		if ds.Online && ds.VerifiedItems+ds.MissingItems != ds.CompletedExpectedItems {
			allOnlineComplete = false
		}
		diskSummaries = append(diskSummaries, *ds)
		totalVerifiedItems += ds.VerifiedItems
		totalVerifiedBytes += ds.VerifiedBytes
		totalMissingItems += ds.MissingItems
		totalMissingBytes += ds.MissingBytes
		totalMisplacedItems += ds.MisplacedItems
		totalSizeMismatch += ds.SizeMismatchItems
		totalOfflineItems += ds.OfflineUncheckedItems
		totalOfflineBytes += ds.OfflineUncheckedBytes
		totalResidualDup += ds.ResidualDuplicateItems
	}

	allPassed := allOnlineComplete && totalMissingItems == 0 && totalSizeMismatch == 0 && totalOfflineItems == 0 && totalResidualDup == 0
	return model.RunVerificationReport{
		RunID:                  detail.Run.RunID,
		RunName:                detail.Run.RunName,
		RunStatus:              detail.Run.Status,
		ScopeDiskUUID:          scopeDisk,
		DeepCheckSize:          req.DeepCheckSize,
		CheckedAt:              time.Now().Format(time.RFC3339),
		DurationMs:             time.Since(startedAt).Milliseconds(),
		AllPassed:              allPassed,
		RunTotalItems:          detail.Run.TotalItems,
		RunExpectedBytes:       detail.Run.ExpectedBytes,
		RunCompletedItems:      agg.Completed,
		RunSkippedEmptyItems:   agg.Skipped,
		RunFailedItems:         agg.Failed,
		RunPendingItems:        agg.Pending + agg.Downloading,
		UnassignedItems:        unassignedItems,
		VerifiedItems:          totalVerifiedItems,
		VerifiedBytes:          totalVerifiedBytes,
		MissingItems:           totalMissingItems,
		MissingBytes:           totalMissingBytes,
		MisplacedItems:         totalMisplacedItems,
		SizeMismatchItems:      totalSizeMismatch,
		OfflineUncheckedItems:  totalOfflineItems,
		OfflineUncheckedBytes:  totalOfflineBytes,
		MovedTotalItems:        movedTotalItems,
		MovedTotalBytes:        movedTotalBytes,
		ResidualDuplicateItems: totalResidualDup,
		Disks:                  diskSummaries,
		Issues:                 issues,
		HasMoreIssues:          hasMoreIssues,
	}, nil
}

// resolveRunDiskLocations 实时探测批次全部绑定盘当前是否在线及其真实挂载点与数据根目录。
func (m *Manager) resolveRunDiskLocations(ctx context.Context, runID string, disks []model.DownloadRunDisk) []verifiedDiskLocation {
	ordered := make([]model.DownloadRunDisk, len(disks))
	copy(ordered, disks)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].PriorityOrder < ordered[j].PriorityOrder
	})

	out := make([]verifiedDiskLocation, 0, len(ordered))
	for _, d := range ordered {
		loc := verifiedDiskLocation{
			diskUUID:   d.DiskUUID,
			label:      d.Label,
			mountPoint: d.MountPoint,
			dataRoot:   d.DataRoot,
		}
		if loc.label == "" {
			loc.label = d.DiskUUID
		}
		if m.diskMgr != nil {
			online, mp, reason := m.diskMgr.ProbeDiskPresence(ctx, d.DiskUUID, d.MountPoint)
			loc.online = online
			loc.offlineReason = reason
			if online && mp != "" {
				loc.mountPoint = mp
				if reg, exists, _ := m.store.GetRegisteredDisk(ctx, d.DiskUUID); exists {
					loc.dataRoot = disk.BuildDataRoot(mp, reg.DataSubdir)
					if reg.Label != "" {
						loc.label = reg.Label
					}
				} else if d.DataRoot != "" {
					// 脱账历史盘发生挂载点漂移时优先还原完整多级相对 data_subdir，避免 filepath.Base 截断深层子目录
					relSub := ""
					if d.MountPoint != "" {
						if r, rErr := filepath.Rel(filepath.Clean(d.MountPoint), filepath.Clean(d.DataRoot)); rErr == nil &&
							r != "" && r != "." && r != ".." &&
							!strings.HasPrefix(r, ".."+string(filepath.Separator)) &&
							!filepath.IsAbs(r) {
							relSub = r
						}
					}
					if relSub != "" {
						loc.dataRoot = filepath.Join(mp, relSub)
					} else {
						loc.dataRoot = filepath.Join(mp, filepath.Base(d.DataRoot))
					}
				}
			}
		} else if d.DataRoot != "" {
			if st, sErr := os.Stat(disk.ToOSSafePath(d.DataRoot)); sErr == nil && st.IsDir() {
				loc.online = true
			} else {
				loc.offlineReason = "数据根目录不可访问"
			}
		}
		out = append(out, loc)
	}
	_ = runID
	return out
}

// measureDirTotalBytes 递归统计目录内所有常规文件的真实字节总量（仅在深度核对模式启用，跳过符号链接与非普通文件）。
func measureDirTotalBytes(ctx context.Context, dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(disk.ToOSSafePath(dir), func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return iErr
		}
		total += info.Size()
		return nil
	})
	return total, err
}
