//go:build linux

package disk

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"minio-downloader/internal/model"
)

// DiskSpaceStat 磁盘容量与 inode 统计结果。
type DiskSpaceStat struct {
	TotalBytes  int64  // 总字节数
	FreeBytes   int64  // 当前用户可用字节数
	TotalInodes uint64 // 文件系统总 inode 数（Linux 可用）
	FreeInodes  uint64 // 文件系统可用 inode 数（Linux 可用）
}

var linuxPseudoFS = map[string]struct{}{
	"proc": {}, "sysfs": {}, "tmpfs": {}, "devtmpfs": {}, "devpts": {},
	"overlay": {}, "squashfs": {}, "cgroup": {}, "cgroup2": {}, "pstore": {},
	"securityfs": {}, "debugfs": {}, "tracefs": {}, "hugetlbfs": {}, "mqueue": {},
	"autofs": {}, "efivarfs": {}, "fusectl": {}, "configfs": {}, "bpf": {},
	"ramfs": {}, "rpc_pipefs": {}, "nsfs": {}, "binfmt_misc": {},
}

var linuxProtectedMounts = map[string]string{
	"/":         "Linux 根分区默认保护",
	"/boot":     "Linux 引导分区默认保护",
	"/boot/efi": "Linux EFI 分区默认保护",
	"/home":     "Linux /home 分区默认保护",
	"/var":      "Linux /var 分区默认保护",
	"/usr":      "Linux /usr 分区默认保护",
}

// DetectOSVolumes 解析 /proc/self/mountinfo 枚举真实挂载磁盘并标注系统盘保护状态。
func DetectOSVolumes() ([]model.DetectedVolume, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, fmt.Errorf("打开 /proc/self/mountinfo 失败: %w", err)
	}
	defer f.Close()

	seenMount := make(map[string]struct{})
	out := make([]model.DetectedVolume, 0)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		sep := strings.Index(line, " - ")
		if sep < 0 {
			continue
		}
		leftFields := strings.Fields(line[:sep])
		rightFields := strings.Fields(line[sep+3:])
		if len(leftFields) < 6 || len(rightFields) < 2 {
			continue
		}
		mountPoint := unescapeMountInfoPath(leftFields[4])
		mountOpts := leftFields[5]
		fsType := rightFields[0]
		sourceDev := rightFields[1]

		if _, pseudo := linuxPseudoFS[fsType]; pseudo {
			continue
		}
		if strings.HasPrefix(fsType, "cgroup") {
			continue
		}
		if _, dup := seenMount[mountPoint]; dup {
			continue
		}
		seenMount[mountPoint] = struct{}{}

		isRO := false
		for _, opt := range strings.Split(mountOpts, ",") {
			if opt == "ro" {
				isRO = true
				break
			}
		}

		space, err := GetDiskSpace(mountPoint)
		if err != nil || space.TotalBytes <= 0 {
			continue
		}

		isSys, reason := IsProtectedSystemPath(mountPoint)
		out = append(out, model.DetectedVolume{
			MountPoint:   mountPoint,
			DeviceName:   sourceDev,
			FileSystem:   fsType,
			DriveType:    "fixed",
			MediaType:    detectMediaTypeForMount(mountPoint, sourceDev),
			TotalBytes:   space.TotalBytes,
			FreeBytes:    space.FreeBytes,
			IsSystemDisk: isSys,
			SystemReason: reason,
			IsReadOnly:   isRO,
		})
	}
	return out, scanner.Err()
}

// GetDiskSpace 调用 unix.Statfs 获取容量、可用字节数与 inode 统计。
func GetDiskSpace(path string) (DiskSpaceStat, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return DiskSpaceStat{}, err
	}
	bsize := uint64(st.Bsize)
	return DiskSpaceStat{
		TotalBytes:  int64(st.Blocks * bsize),
		FreeBytes:   int64(st.Bavail * bsize),
		TotalInodes: st.Files,
		FreeInodes:  st.Ffree,
	}, nil
}

// IsProtectedSystemPath 检查挂载点是否命中 Linux 系统保护目录。
func IsProtectedSystemPath(targetPath string) (bool, string) {
	clean := filepath.Clean(targetPath)
	if reason, ok := linuxProtectedMounts[clean]; ok {
		return true, reason
	}
	return false, ""
}

// ToOSSafePath Linux 原生支持长路径，直接返回规范路径。
func ToOSSafePath(p string) string {
	return p
}

// GetMountDeviceID 获取路径所在文件系统的 st_dev 设备号（用于防卸载后写爆根分区）。
func GetMountDeviceID(mountPoint string) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Stat(mountPoint, &st); err != nil {
		return 0, err
	}
	return uint64(st.Dev), nil
}

// CheckMountIntegrity 校验目标路径未卸载退化回根分区且设备号与挂载快照一致。
func CheckMountIntegrity(mountPoint string, expectedDevID uint64) error {
	var rootSt unix.Stat_t
	if err := unix.Stat("/", &rootSt); err != nil {
		return err
	}
	var curSt unix.Stat_t
	if err := unix.Stat(mountPoint, &curSt); err != nil {
		return fmt.Errorf("挂载点不可访问: %w", err)
	}
	if expectedDevID != 0 {
		if uint64(curSt.Dev) != expectedDevID {
			return fmt.Errorf("挂载点设备号变更(期望 %d，当前 %d)，检测到磁盘已卸载", expectedDevID, uint64(curSt.Dev))
		}
		if expectedDevID != uint64(rootSt.Dev) && uint64(curSt.Dev) == uint64(rootSt.Dev) {
			return fmt.Errorf("检测到挂载点已退化指向根分区 '/'，立即阻断写入")
		}
	}
	return nil
}

// RenameWithRetry Linux 同分区 os.Rename 原生原子执行。
func RenameWithRetry(src, dst string) error {
	return os.Rename(src, dst)
}

// DetectMediaType 通过 Linux sysfs queue/rotational 识别挂载点所属磁盘介质类型（SSD/HDD）。
func DetectMediaType(mountPoint string) string {
	return detectMediaTypeForMount(mountPoint, "")
}

func detectMediaTypeForMount(mountPoint, sourceDev string) string {
	var st unix.Stat_t
	if err := unix.Stat(mountPoint, &st); err == nil {
		major := unix.Major(uint64(st.Dev))
		minor := unix.Minor(uint64(st.Dev))
		if major > 0 {
			if mt := ReadMediaTypeFromSysfsRoot("/sys", major, minor); mt != "" {
				return mt
			}
		}
	}
	if sourceDev == "" {
		sourceDev = findSourceDeviceForPath(mountPoint)
	}
	if sourceDev != "" {
		return detectMediaTypeByDevice(sourceDev)
	}
	return ""
}

func detectMediaTypeByDevice(sourceDev string) string {
	if !strings.HasPrefix(sourceDev, "/dev/") {
		return ""
	}
	var st unix.Stat_t
	if err := unix.Stat(sourceDev, &st); err != nil {
		return ""
	}
	major := unix.Major(uint64(st.Rdev))
	minor := unix.Minor(uint64(st.Rdev))
	if major == 0 {
		return ""
	}
	return ReadMediaTypeFromSysfsRoot("/sys", major, minor)
}

func findSourceDeviceForPath(targetPath string) string {
	cleanTarget := filepath.Clean(targetPath)
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	defer f.Close()

	bestMount := ""
	bestDev := ""
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		sep := strings.Index(line, " - ")
		if sep < 0 {
			continue
		}
		leftFields := strings.Fields(line[:sep])
		rightFields := strings.Fields(line[sep+3:])
		if len(leftFields) < 6 || len(rightFields) < 2 {
			continue
		}
		mp := filepath.Clean(unescapeMountInfoPath(leftFields[4]))
		if cleanTarget == mp || (mp == "/" && strings.HasPrefix(cleanTarget, "/")) || strings.HasPrefix(cleanTarget, mp+"/") {
			if len(mp) > len(bestMount) {
				bestMount = mp
				bestDev = rightFields[1]
			}
		}
	}
	return bestDev
}

func unescapeMountInfoPath(s string) string {
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}
