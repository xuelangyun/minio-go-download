package scheduler

// RuntimeDiskQuota 表示运行期可用于动态切盘改派的健康 SSD 额度。
type RuntimeDiskQuota struct {
	DiskUUID       string // 磁盘 UUID
	PriorityOrder  int    // 优先级
	UsableBytes    int64  // 当前实时可用额度（已扣预留空间）
	HasTaskGroup   bool   // 该盘是否已经承接了同 task_group 的数据（保持亲和性）
	PendingItems   int64  // 当前队列待写条数
}

// PickReassignDisk 在掉盘切盘或实时空间不足时，为单条完整 episode 选择最佳替代健康盘。
func PickReassignDisk(candidates []RuntimeDiskQuota, excludeDiskUUID string, requiredBytes int64) (string, bool) {
	if requiredBytes < 0 {
		requiredBytes = 0
	}

	var bestAff *RuntimeDiskQuota
	var bestFree *RuntimeDiskQuota

	for i := range candidates {
		c := &candidates[i]
		if c.DiskUUID == "" || c.DiskUUID == excludeDiskUUID {
			continue
		}
		if c.UsableBytes < requiredBytes {
			continue
		}
		if c.HasTaskGroup {
			if bestAff == nil || c.UsableBytes > bestAff.UsableBytes {
				bestAff = c
			}
		}
		if bestFree == nil || c.UsableBytes > bestFree.UsableBytes {
			bestFree = c
		}
	}

	if bestAff != nil {
		return bestAff.DiskUUID, true
	}
	if bestFree != nil {
		return bestFree.DiskUUID, true
	}
	return "", false
}
