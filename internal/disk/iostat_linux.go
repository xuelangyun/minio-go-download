//go:build linux

package disk

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// readMountBlockStat 读取挂载点对应物理块设备的 /sys/block/<dev>/stat 快照（零 CGO）。
// 若挂载点位于分区（如 sdah1），自动回溯到整盘目录（如 sdah），完整反映整块物理盘的 IO 繁忙度与后台回写。
func readMountBlockStat(mountPoint string) (string, BlockStatSnapshot, bool) {
	major, minor, ok := resolveBlockDevNumbers(mountPoint)
	if !ok {
		return "", BlockStatSnapshot{}, false
	}
	devBlock := filepath.Join("/sys", "dev", "block", fmt.Sprintf("%d:%d", major, minor))
	resolved, err := filepath.EvalSymlinks(devBlock)
	if err != nil || resolved == "" {
		resolved = devBlock
	}

	targetDir := resolved
	// 若当前是分区目录（存在 partition 文件或父目录包含 queue/rotational 与 stat），回溯至物理整盘目录
	parent := filepath.Dir(resolved)
	if _, pStatErr := os.Stat(filepath.Join(parent, "stat")); pStatErr == nil {
		if _, pQueueErr := os.Stat(filepath.Join(parent, "queue", "rotational")); pQueueErr == nil {
			targetDir = parent
		}
	}

	raw, err := os.ReadFile(filepath.Join(targetDir, "stat"))
	if err != nil {
		return "", BlockStatSnapshot{}, false
	}
	snap, err := ParseSysfsBlockStat(string(raw))
	if err != nil {
		return "", BlockStatSnapshot{}, false
	}
	return filepath.Base(targetDir), snap, true
}

func resolveBlockDevNumbers(mountPoint string) (uint32, uint32, bool) {
	var st unix.Stat_t
	if err := unix.Stat(mountPoint, &st); err == nil {
		major := unix.Major(uint64(st.Dev))
		minor := unix.Minor(uint64(st.Dev))
		if major > 0 {
			return major, minor, true
		}
	}
	sourceDev := findSourceDeviceForPath(mountPoint)
	if !strings.HasPrefix(sourceDev, "/dev/") {
		return 0, 0, false
	}
	var devSt unix.Stat_t
	if err := unix.Stat(sourceDev, &devSt); err != nil {
		return 0, 0, false
	}
	major := unix.Major(uint64(devSt.Rdev))
	minor := unix.Minor(uint64(devSt.Rdev))
	if major == 0 {
		return 0, 0, false
	}
	return major, minor, true
}
