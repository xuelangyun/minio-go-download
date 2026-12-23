//go:build windows

package disk

// readMountBlockStat Windows 下暂不通过 sysfs 采集物理块设备 IO，返回 false 由前端平滑回退展示应用层速率。
func readMountBlockStat(_ string) (string, BlockStatSnapshot, bool) {
	return "", BlockStatSnapshot{}, false
}
