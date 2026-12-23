package scheduler

import (
	"testing"

	"minio-downloader/internal/model"
)

func TestBuildAffinityPlanWholeGroupAndOverflow(t *testing.T) {
	items := []model.ManifestItem{
		// Group A: 600 bytes (300 + 300) -> 完整落盘
		{ID: 1, EpisodeID: "a1", TaskGroup: "group_a", FolderName: "a1", LocalRelPath: "group_a/a1", ExpectedSize: 300},
		{ID: 2, EpisodeID: "a2", TaskGroup: "group_a", FolderName: "a2", LocalRelPath: "group_a/a2", ExpectedSize: 300},
		// Group B: 900 bytes (500 + 400) -> 单盘最大 700 装不下整组，应按完整 episode 溢出到两块盘
		{ID: 3, EpisodeID: "b1", TaskGroup: "group_b", FolderName: "b1", LocalRelPath: "group_b/b1", ExpectedSize: 500},
		{ID: 4, EpisodeID: "b2", TaskGroup: "group_b", FolderName: "b2", LocalRelPath: "group_b/b2", ExpectedSize: 400},
	}

	candidates := []CandidateDisk{
		{DiskUUID: "disk-1", Label: "SSD-1", UsableBytes: 700, PriorityOrder: 0},
		{DiskUUID: "disk-2", Label: "SSD-2", UsableBytes: 700, PriorityOrder: 1},
		{DiskUUID: "disk-3", Label: "SSD-3", UsableBytes: 700, PriorityOrder: 2},
	}

	out := BuildAffinityPlan("man_1", items, candidates)
	if out.Preview.UnassignedItems != 0 {
		t.Fatalf("空间充足不应出现未分配项，实际=%d", out.Preview.UnassignedItems)
	}

	// 验证 group_a 两条落在同一块盘
	diskA1 := out.Assignments[0].AssignedDiskUUID
	diskA2 := out.Assignments[1].AssignedDiskUUID
	if diskA1 == "" || diskA1 != diskA2 {
		t.Fatalf("group_a 应整组落在同一块盘: a1=%s a2=%s", diskA1, diskA2)
	}

	// 验证 group_b 完整分配且被标记拆分
	if out.Assignments[2].AssignedDiskUUID == "" || out.Assignments[3].AssignedDiskUUID == "" {
		t.Fatalf("group_b 溢出条目未完成分配: %+v", out.Assignments)
	}
	if out.Preview.SingleDiskGroupRate != 0.5 {
		t.Fatalf("期望整组同盘率 0.5，实际=%.2f", out.Preview.SingleDiskGroupRate)
	}
}

func TestBuildAffinityPlanInsufficientCapacity(t *testing.T) {
	items := []model.ManifestItem{
		{ID: 1, EpisodeID: "e1", TaskGroup: "g1", FolderName: "e1", LocalRelPath: "g1/e1", ExpectedSize: 600},
		{ID: 2, EpisodeID: "e2", TaskGroup: "g1", FolderName: "e2", LocalRelPath: "g1/e2", ExpectedSize: 600},
	}
	candidates := []CandidateDisk{
		{DiskUUID: "disk-1", Label: "SSD-1", UsableBytes: 700},
	}
	out := BuildAffinityPlan("man_2", items, candidates)
	if out.Preview.UnassignedItems != 1 || out.Preview.UnassignedBytes != 600 {
		t.Fatalf("缺口计算异常: items=%d bytes=%d", out.Preview.UnassignedItems, out.Preview.UnassignedBytes)
	}
}

func TestBuildGroupedAffinityPlanSkipsWholeGroupLoadsAndMatchesOverflow(t *testing.T) {
	groupStats := []model.ManifestGroupPlanStat{
		{TaskGroup: "group_a", ItemCount: 2, ExpectedBytes: 600, FirstItemID: 1},
		{TaskGroup: "group_b", ItemCount: 2, ExpectedBytes: 900, FirstItemID: 3},
	}
	candidates := []CandidateDisk{
		{DiskUUID: "disk-1", Label: "HDD-1", UsableBytes: 700, PriorityOrder: 0},
		{DiskUUID: "disk-2", Label: "HDD-2", UsableBytes: 700, PriorityOrder: 1},
		{DiskUUID: "disk-3", Label: "HDD-3", UsableBytes: 700, PriorityOrder: 2},
	}

	loadedGroups := make([]string, 0)
	out, err := BuildGroupedAffinityPlan("man_grp", groupStats, candidates, func(taskGroup string) ([]model.ManifestItemLite, error) {
		loadedGroups = append(loadedGroups, taskGroup)
		if taskGroup == "group_b" {
			return []model.ManifestItemLite{
				{ID: 3, ExpectedSize: 500},
				{ID: 4, ExpectedSize: 400},
			}, nil
		}
		t.Fatalf("整组可放下的 %s 不应触发明细查询", taskGroup)
		return nil, nil
	})
	if err != nil {
		t.Fatalf("BuildGroupedAffinityPlan 失败: %v", err)
	}
	if len(loadedGroups) != 1 || loadedGroups[0] != "group_b" {
		t.Fatalf("期望仅按需加载拆分组 group_b，实际加载=%v", loadedGroups)
	}
	if out.FullGroupDisk["group_a"] == "" {
		t.Fatalf("group_a 应整组绑定至单盘: %+v", out.FullGroupDisk)
	}
	if out.SplitItemDisk[3] == "" || out.SplitItemDisk[4] == "" {
		t.Fatalf("group_b 溢出项应完成单条分配: %+v", out.SplitItemDisk)
	}
	if out.Preview.TotalItems != 4 || out.Preview.UnassignedItems != 0 || out.Preview.SingleDiskGroupRate != 0.5 {
		t.Fatalf("预演结果异常: %+v", out.Preview)
	}
}
