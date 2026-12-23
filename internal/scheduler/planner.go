package scheduler

import (
	"sort"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

// CandidateDisk 参与二级亲和分盘规划的候选 SSD 信息。
type CandidateDisk struct {
	DiskUUID      string // 磁盘唯一 UUID
	Label         string // 磁盘备注名
	MountPoint    string // 挂载点
	DataRoot      string // 数据根目录
	FreeBytes     int64  // 当前剩余容量
	ReserveBytes  int64  // 安全预留空间
	UsableBytes   int64  // 可调度容量（扣除预留后）
	PriorityOrder int    // 用户设定优先级（越小越先选）
}

// PlannedItemAssignment 单条清单明细的规划分配结果。
type PlannedItemAssignment struct {
	Item             model.ManifestItem // 原始清单明细
	AssignedDiskUUID string             // 分配的目标磁盘 UUID（空字符串表示总容量不足未分配）
	LocalRelPath     string             // 净化后的本地相对目录路径
}

// PlanOutput 二级亲和分盘完整产出（兼容全量内存规划接口）。
type PlanOutput struct {
	Preview     model.DownloadPlanPreview // 面向前端展示的预演报告
	Assignments []PlannedItemAssignment   // 每条 episode 的精准落盘归属
}

// GroupedPlanOutput 按组聚合分盘规划产出：整组归属仅记录 task_group->disk_uuid，
// 仅对无法整组放下的极少数拆分组记录单条 manifest_item_id->disk_uuid，供 SQL 直灌建批次使用。
type GroupedPlanOutput struct {
	Preview       model.DownloadPlanPreview // 面向前端展示的预演报告
	FullGroupDisk map[string]string         // 整组落单盘映射：task_group -> disk_uuid
	SplitItemDisk map[int64]string          // 溢出拆分组单条映射：manifest_item_id -> disk_uuid（空串表示未分配）
}

type taskGroupBucket struct {
	TaskGroup  string
	TotalBytes int64
	Items      []model.ManifestItem
}

type diskState struct {
	CandidateDisk
	RemainingBytes int64
	AssignedItems  int64
	AssignedBytes  int64
	FullGroups     []string
	SplitGroups    []string
	SplitGroupSet  map[string]struct{}
	GroupBytes     map[string]int64
}

// BuildAffinityPlan 执行二级亲和分盘规划算法：
// 1. 一级策略：按 task_group 降序（BFD 装箱思想），优先寻找首个能完整容纳整组的 SSD 整组绑定；
// 2. 二级策略：当没有任何单盘能装下整组时，保持组内顺序，以完整单条 episode 为原子单位溢出分配，绝不拆分单条 episode。
func BuildAffinityPlan(manifestID string, items []model.ManifestItem, candidates []CandidateDisk) PlanOutput {
	disks := make([]*diskState, len(candidates))
	for i, c := range candidates {
		usable := c.UsableBytes
		if usable < 0 {
			usable = 0
		}
		disks[i] = &diskState{
			CandidateDisk:  c,
			RemainingBytes: usable,
			FullGroups:     make([]string, 0),
			SplitGroups:    make([]string, 0),
			SplitGroupSet:  make(map[string]struct{}),
			GroupBytes:     make(map[string]int64),
		}
	}

	// 按 task_group 聚合明细并保留原始相对顺序
	groupOrder := make([]string, 0)
	groupMap := make(map[string]*taskGroupBucket)
	var totalBytes int64
	for _, it := range items {
		totalBytes += maxInt64(0, it.ExpectedSize)
		b, ok := groupMap[it.TaskGroup]
		if !ok {
			b = &taskGroupBucket{
				TaskGroup: it.TaskGroup,
				Items:     make([]model.ManifestItem, 0),
			}
			groupMap[it.TaskGroup] = b
			groupOrder = append(groupOrder, it.TaskGroup)
		}
		b.TotalBytes += maxInt64(0, it.ExpectedSize)
		b.Items = append(b.Items, it)
	}

	groups := make([]*taskGroupBucket, 0, len(groupOrder))
	for _, gName := range groupOrder {
		groups = append(groups, groupMap[gName])
	}
	// 大组优先（Best-Fit Decreasing）减少碎片
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].TotalBytes != groups[j].TotalBytes {
			return groups[i].TotalBytes > groups[j].TotalBytes
		}
		return len(groups[i].Items) > len(groups[j].Items)
	})

	assignByItemID := make(map[int64]string, len(items))
	var unassignedItems int64
	var unassignedBytes int64
	singleDiskGroupCount := 0

	for _, g := range groups {
		// 一级策略：按用户优先级找第一块能完整容纳整组的 SSD
		wholeIdx := -1
		for idx, d := range disks {
			if d.RemainingBytes >= g.TotalBytes {
				wholeIdx = idx
				break
			}
		}

		if wholeIdx >= 0 {
			target := disks[wholeIdx]
			for _, it := range g.Items {
				assignByItemID[it.ID] = target.DiskUUID
				sz := maxInt64(0, it.ExpectedSize)
				target.RemainingBytes -= sz
				target.AssignedItems++
				target.AssignedBytes += sz
				target.GroupBytes[g.TaskGroup] += sz
			}
			target.FullGroups = append(target.FullGroups, g.TaskGroup)
			singleDiskGroupCount++
			continue
		}

		// 二级策略：单盘装不下整组时，以完整单条 episode 为原子单位溢出分配
		usedDisks := make(map[string]struct{})
		allAssigned := true
		for _, it := range g.Items {
			sz := maxInt64(0, it.ExpectedSize)
			chosen := pickDiskForOverflowEpisode(disks, g.TaskGroup, sz)
			if chosen == nil {
				allAssigned = false
				assignByItemID[it.ID] = ""
				unassignedItems++
				unassignedBytes += sz
				continue
			}
			assignByItemID[it.ID] = chosen.DiskUUID
			if chosen.RemainingBytes >= sz {
				chosen.RemainingBytes -= sz
			} else {
				chosen.RemainingBytes = 0
			}
			chosen.AssignedItems++
			chosen.AssignedBytes += sz
			chosen.GroupBytes[g.TaskGroup] += sz
			usedDisks[chosen.DiskUUID] = struct{}{}
		}

		if allAssigned && len(usedDisks) == 1 {
			// 虽然总大小估算边界导致未走一级，但实际上全组仍落在同一块盘
			for _, d := range disks {
				if _, ok := usedDisks[d.DiskUUID]; ok {
					d.FullGroups = append(d.FullGroups, g.TaskGroup)
					singleDiskGroupCount++
					break
				}
			}
		} else {
			for _, d := range disks {
				if _, ok := usedDisks[d.DiskUUID]; ok {
					if _, dup := d.SplitGroupSet[g.TaskGroup]; !dup {
						d.SplitGroupSet[g.TaskGroup] = struct{}{}
						d.SplitGroups = append(d.SplitGroups, g.TaskGroup)
					}
				}
			}
		}
	}

	// 按原始 manifest_items 顺序输出每条记录的分配结果与规范化本地路径
	assignments := make([]PlannedItemAssignment, 0, len(items))
	for _, it := range items {
		localRel := it.LocalRelPath
		if localRel == "" {
			localRel = disk.ResolveLocalTarget(disk.LocalTargetInput{
				HasParentDir: it.ParentDir != "",
				ParentDir:    it.ParentDir,
				FolderName:   it.FolderName,
				TaskGroup:    it.TaskGroup,
				EpisodeID:    it.EpisodeID,
				MinioPrefix:  it.MinioPrefix,
			}).LocalRelPath
		}
		assignments = append(assignments, PlannedItemAssignment{
			Item:             it,
			AssignedDiskUUID: assignByItemID[it.ID],
			LocalRelPath:     localRel,
		})
	}

	diskPlans := make([]model.DiskPlanSummary, 0, len(disks))
	for _, d := range disks {
		diskPlans = append(diskPlans, model.DiskPlanSummary{
			DiskUUID:      d.DiskUUID,
			Label:         d.Label,
			MountPoint:    d.MountPoint,
			FreeBytes:     d.FreeBytes,
			ReserveBytes:  d.ReserveBytes,
			UsableBytes:   d.UsableBytes,
			AssignedItems: d.AssignedItems,
			AssignedBytes: d.AssignedBytes,
			FullGroups:    d.FullGroups,
			SplitGroups:   d.SplitGroups,
		})
	}

	rate := 1.0
	if len(groups) > 0 {
		rate = float64(singleDiskGroupCount) / float64(len(groups))
	}

	return PlanOutput{
		Preview: model.DownloadPlanPreview{
			ManifestID:          manifestID,
			TotalItems:          int64(len(items)),
			TotalBytes:          totalBytes,
			UnassignedItems:     unassignedItems,
			UnassignedBytes:     unassignedBytes,
			SingleDiskGroupRate: rate,
			DiskPlans:           diskPlans,
		},
		Assignments: assignments,
	}
}

// BuildGroupedAffinityPlan 基于 SQL 按 task_group 聚合后的轻量汇总执行二级亲和分盘规划：
// 1. 绝大部分可整组放下的组无需读取任何明细行；
// 2. 仅当没有任何单盘能容纳整组时，才通过 loadGroupItems 按需拉取该组的 (id, expected_size) 进行单条溢出分配。
func BuildGroupedAffinityPlan(
	manifestID string,
	groupStats []model.ManifestGroupPlanStat,
	candidates []CandidateDisk,
	loadGroupItems func(taskGroup string) ([]model.ManifestItemLite, error),
) (GroupedPlanOutput, error) {
	disks := make([]*diskState, len(candidates))
	for i, c := range candidates {
		usable := c.UsableBytes
		if usable < 0 {
			usable = 0
		}
		disks[i] = &diskState{
			CandidateDisk:  c,
			RemainingBytes: usable,
			FullGroups:     make([]string, 0),
			SplitGroups:    make([]string, 0),
			SplitGroupSet:  make(map[string]struct{}),
			GroupBytes:     make(map[string]int64),
		}
	}

	groups := make([]model.ManifestGroupPlanStat, len(groupStats))
	copy(groups, groupStats)
	var totalItems int64
	var totalBytes int64
	for i := range groups {
		if groups[i].ExpectedBytes < 0 {
			groups[i].ExpectedBytes = 0
		}
		totalItems += groups[i].ItemCount
		totalBytes += groups[i].ExpectedBytes
	}

	// 大组优先（Best-Fit Decreasing），与 BuildAffinityPlan 保持完全一致的排序策略
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].ExpectedBytes != groups[j].ExpectedBytes {
			return groups[i].ExpectedBytes > groups[j].ExpectedBytes
		}
		return groups[i].ItemCount > groups[j].ItemCount
	})

	fullGroupDisk := make(map[string]string, len(groups))
	splitItemDisk := make(map[int64]string)
	var unassignedItems int64
	var unassignedBytes int64
	singleDiskGroupCount := 0

	for _, g := range groups {
		// 一级策略：按用户优先级找第一块能完整容纳整组的磁盘
		wholeIdx := -1
		for idx, d := range disks {
			if d.RemainingBytes >= g.ExpectedBytes {
				wholeIdx = idx
				break
			}
		}

		if wholeIdx >= 0 {
			target := disks[wholeIdx]
			fullGroupDisk[g.TaskGroup] = target.DiskUUID
			target.RemainingBytes -= g.ExpectedBytes
			target.AssignedItems += g.ItemCount
			target.AssignedBytes += g.ExpectedBytes
			target.GroupBytes[g.TaskGroup] += g.ExpectedBytes
			target.FullGroups = append(target.FullGroups, g.TaskGroup)
			singleDiskGroupCount++
			continue
		}

		// 二级策略：单盘装不下整组时，按需加载本组轻量明细并逐条溢出分配
		items, err := loadGroupItems(g.TaskGroup)
		if err != nil {
			return GroupedPlanOutput{}, err
		}
		usedDisks := make(map[string]struct{})
		allAssigned := true
		for _, it := range items {
			sz := maxInt64(0, it.ExpectedSize)
			chosen := pickDiskForOverflowEpisode(disks, g.TaskGroup, sz)
			if chosen == nil {
				allAssigned = false
				splitItemDisk[it.ID] = ""
				unassignedItems++
				unassignedBytes += sz
				continue
			}
			splitItemDisk[it.ID] = chosen.DiskUUID
			if chosen.RemainingBytes >= sz {
				chosen.RemainingBytes -= sz
			} else {
				chosen.RemainingBytes = 0
			}
			chosen.AssignedItems++
			chosen.AssignedBytes += sz
			chosen.GroupBytes[g.TaskGroup] += sz
			usedDisks[chosen.DiskUUID] = struct{}{}
		}

		if allAssigned && len(usedDisks) == 1 {
			for _, d := range disks {
				if _, ok := usedDisks[d.DiskUUID]; ok {
					d.FullGroups = append(d.FullGroups, g.TaskGroup)
					singleDiskGroupCount++
					break
				}
			}
		} else {
			for _, d := range disks {
				if _, ok := usedDisks[d.DiskUUID]; ok {
					if _, dup := d.SplitGroupSet[g.TaskGroup]; !dup {
						d.SplitGroupSet[g.TaskGroup] = struct{}{}
						d.SplitGroups = append(d.SplitGroups, g.TaskGroup)
					}
				}
			}
		}
	}

	diskPlans := make([]model.DiskPlanSummary, 0, len(disks))
	for _, d := range disks {
		diskPlans = append(diskPlans, model.DiskPlanSummary{
			DiskUUID:      d.DiskUUID,
			Label:         d.Label,
			MountPoint:    d.MountPoint,
			FreeBytes:     d.FreeBytes,
			ReserveBytes:  d.ReserveBytes,
			UsableBytes:   d.UsableBytes,
			AssignedItems: d.AssignedItems,
			AssignedBytes: d.AssignedBytes,
			FullGroups:    d.FullGroups,
			SplitGroups:   d.SplitGroups,
		})
	}

	rate := 1.0
	if len(groups) > 0 {
		rate = float64(singleDiskGroupCount) / float64(len(groups))
	}

	return GroupedPlanOutput{
		Preview: model.DownloadPlanPreview{
			ManifestID:          manifestID,
			TotalItems:          totalItems,
			TotalBytes:          totalBytes,
			UnassignedItems:     unassignedItems,
			UnassignedBytes:     unassignedBytes,
			SingleDiskGroupRate: rate,
			DiskPlans:           diskPlans,
		},
		FullGroupDisk: fullGroupDisk,
		SplitItemDisk: splitItemDisk,
	}, nil
}

// pickDiskForOverflowEpisode 为溢出场景的完整单条 episode 选择目标盘：
// 优先选择已承接本组最多数据且仍装得下的 SSD，否则选择当前剩余空间最大的 SSD。
func pickDiskForOverflowEpisode(disks []*diskState, taskGroup string, itemBytes int64) *diskState {
	var bestAff *diskState
	for _, d := range disks {
		if d.RemainingBytes < itemBytes {
			continue
		}
		if d.GroupBytes[taskGroup] > 0 {
			if bestAff == nil || d.GroupBytes[taskGroup] > bestAff.GroupBytes[taskGroup] {
				bestAff = d
			}
		}
	}
	if bestAff != nil {
		return bestAff
	}

	var bestFree *diskState
	for _, d := range disks {
		if d.RemainingBytes < itemBytes {
			continue
		}
		if bestFree == nil || d.RemainingBytes > bestFree.RemainingBytes {
			bestFree = d
		}
	}
	return bestFree
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
