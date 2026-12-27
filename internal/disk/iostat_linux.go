//go:build linux

package disk

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const blockStatPathCacheTTL = 3 * time.Second

// cachedBlockStatTarget 缓存挂载点对应的物理块设备号与 sysfs stat 文件路径，避免每 500ms 重复 stat/EvalSymlinks。
type cachedBlockStatTarget struct {
	major      uint32    // 主设备号
	minor      uint32    // 次设备号
	deviceName string    // 物理整盘设备名（如 sdah）
	statPath   string    // sysfs stat 文件完整路径
	verifiedAt time.Time // 最近一次校验设备号与路径的时间
}

var (
	blockStatCacheMu sync.RWMutex
	blockStatCache   = make(map[string]cachedBlockStatTarget)
)

// readMountBlockStat 读取挂载点对应物理块设备的 /sys/block/<dev>/stat 快照（零 CGO）。
// 若挂载点位于分区（如 sdah1），自动回溯到整盘目录（如 sdah），完整反映整块物理盘的 IO 繁忙度与后台回写。
func readMountBlockStat(mountPoint string) (string, BlockStatSnapshot, bool) {
	cleanMP := filepath.Clean(strings.TrimSpace(mountPoint))
	if cleanMP == "" {
		return "", BlockStatSnapshot{}, false
	}
	now := time.Now()

	blockStatCacheMu.RLock()
	cached, hasCached := blockStatCache[cleanMP]
	blockStatCacheMu.RUnlock()

	if hasCached && now.Sub(cached.verifiedAt) < blockStatPathCacheTTL && cached.statPath != "" {
		if snap, ok := readBlockStatFile(cached.statPath); ok {
			return cached.deviceName, snap, true
		}
	}

	major, minor, ok := resolveBlockDevNumbers(cleanMP)
	if !ok {
		return "", BlockStatSnapshot{}, false
	}

	// 设备号未变化时直接复用已解析的 sysfs stat 路径并续期 TTL
	if hasCached && cached.major == major && cached.minor == minor && cached.statPath != "" {
		if snap, rOK := readBlockStatFile(cached.statPath); rOK {
			cached.verifiedAt = now
			blockStatCacheMu.Lock()
			blockStatCache[cleanMP] = cached
			blockStatCacheMu.Unlock()
			return cached.deviceName, snap, true
		}
	}

	devBlock := filepath.Join("/sys", "dev", "block", fmt.Sprintf("%d:%d", major, minor))
	resolved, err := filepath.EvalSymlinks(devBlock)
	if err != nil || resolved == "" {
		resolved = devBlock
	}

	targetDir := resolved
	// 若当前是分区目录（父目录包含 queue/rotational 与 stat），回溯至物理整盘目录
	parent := filepath.Dir(resolved)
	if _, pStatErr := os.Stat(filepath.Join(parent, "stat")); pStatErr == nil {
		if _, pQueueErr := os.Stat(filepath.Join(parent, "queue", "rotational")); pQueueErr == nil {
			targetDir = parent
		}
	}

	statPath := filepath.Join(targetDir, "stat")
	snap, rOK := readBlockStatFile(statPath)
	if !rOK {
		return "", BlockStatSnapshot{}, false
	}
	devName := filepath.Base(targetDir)
	blockStatCacheMu.Lock()
	blockStatCache[cleanMP] = cachedBlockStatTarget{
		major:      major,
		minor:      minor,
		deviceName: devName,
		statPath:   statPath,
		verifiedAt: now,
	}
	blockStatCacheMu.Unlock()
	return devName, snap, true
}

// readBlockStatFile 读取并解析指定 sysfs stat 文件内容。
func readBlockStatFile(statPath string) (BlockStatSnapshot, bool) {
	raw, err := os.ReadFile(statPath)
	if err != nil {
		return BlockStatSnapshot{}, false
	}
	snap, err := ParseSysfsBlockStat(string(raw))
	if err != nil {
		return BlockStatSnapshot{}, false
	}
	return snap, true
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
