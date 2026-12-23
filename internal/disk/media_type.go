package disk

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// MediaTypeSSD 固态硬盘（Linux sysfs queue/rotational == 0）。
	MediaTypeSSD = "SSD"
	// MediaTypeHDD 机械硬盘（Linux sysfs queue/rotational == 1）。
	MediaTypeHDD = "HDD"
)

// ParseRotationalValue 将 Linux sysfs queue/rotational 文件内容解析为介质类型常量。
func ParseRotationalValue(raw string) string {
	switch strings.TrimSpace(raw) {
	case "0":
		return MediaTypeSSD
	case "1":
		return MediaTypeHDD
	default:
		return ""
	}
}

// ReadMediaTypeFromSysfsRoot 根据块设备主/次设备号在指定 sysfs 根目录（生产环境为 "/sys"）
// 解析 queue/rotational，兼容整盘、分区（经符号链接回溯父盘）以及 device-mapper/RAID slaves。
func ReadMediaTypeFromSysfsRoot(sysfsRoot string, major, minor uint32) string {
	if sysfsRoot == "" || major == 0 {
		return ""
	}
	devBlock := filepath.Join(sysfsRoot, "dev", "block", fmt.Sprintf("%d:%d", major, minor))
	return readMediaTypeFromBlockDir(devBlock)
}

func readMediaTypeFromBlockDir(devBlock string) string {
	if devBlock == "" {
		return ""
	}
	// 1. 整盘或虚拟块设备（如 /dev/sdah、/dev/dm-0、/dev/md0）自身目录下直接存在 queue/rotational
	if mt := readRotationalFile(filepath.Join(devBlock, "queue", "rotational")); mt != "" {
		return mt
	}

	// 2. 分区设备（如 /dev/sdah1、/dev/nvme0n1p1）：解析符号链接并向上回溯父级整盘目录
	if resolved, err := filepath.EvalSymlinks(devBlock); err == nil && resolved != "" {
		if mt := readRotationalFile(filepath.Join(resolved, "queue", "rotational")); mt != "" {
			return mt
		}
		parent := filepath.Dir(resolved)
		if mt := readRotationalFile(filepath.Join(parent, "queue", "rotational")); mt != "" {
			return mt
		}
		// 3. device-mapper / mdadm 等组合设备：检查 slaves 下层物理盘
		if mt := readSlavesMediaType(filepath.Join(resolved, "slaves")); mt != "" {
			return mt
		}
	}

	// 4. 直接读取 devBlock/slaves（适配无符号链接的测试或特殊 sysfs 布局）
	return readSlavesMediaType(filepath.Join(devBlock, "slaves"))
}

func readRotationalFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return ParseRotationalValue(string(raw))
}

func readSlavesMediaType(slavesDir string) string {
	entries, err := os.ReadDir(slavesDir)
	if err != nil || len(entries) == 0 {
		return ""
	}
	sawSSD := false
	for _, entry := range entries {
		slavePath := filepath.Join(slavesDir, entry.Name())
		mt := readRotationalFile(filepath.Join(slavePath, "queue", "rotational"))
		if mt == "" {
			if resolved, rErr := filepath.EvalSymlinks(slavePath); rErr == nil && resolved != "" {
				mt = readRotationalFile(filepath.Join(resolved, "queue", "rotational"))
				if mt == "" {
					mt = readRotationalFile(filepath.Join(filepath.Dir(resolved), "queue", "rotational"))
				}
			}
		}
		if mt == MediaTypeHDD {
			// 若底层组合卷包含任意机械盘，保守按 HDD 对待避免多流寻道抖动
			return MediaTypeHDD
		}
		if mt == MediaTypeSSD {
			sawSSD = true
		}
	}
	if sawSSD {
		return MediaTypeSSD
	}
	return ""
}
