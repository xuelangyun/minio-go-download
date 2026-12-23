//go:build windows

package disk

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"minio-downloader/internal/model"
)

// DiskSpaceStat 磁盘容量与 inode 统计结果。
type DiskSpaceStat struct {
	TotalBytes  int64  // 总字节数
	FreeBytes   int64  // 当前用户可用字节数
	TotalInodes uint64 // 文件系统总 inode 数（Windows 为 0）
	FreeInodes  uint64 // 文件系统可用 inode 数（Windows 为 0）
}

// DetectOSVolumes 枚举 Windows 当前全部有效逻辑盘符并标注系统盘保护状态。
func DetectOSVolumes() ([]model.DetectedVolume, error) {
	bufLen, err := windows.GetLogicalDriveStrings(0, nil)
	if err != nil {
		return nil, fmt.Errorf("查询逻辑盘符长度失败: %w", err)
	}
	if bufLen == 0 {
		return []model.DetectedVolume{}, nil
	}
	buf := make([]uint16, bufLen+1)
	if _, err := windows.GetLogicalDriveStrings(uint32(len(buf)), &buf[0]); err != nil {
		return nil, fmt.Errorf("枚举逻辑盘符失败: %w", err)
	}

	var drives []string
	start := 0
	for i, ch := range buf {
		if ch == 0 {
			if i > start {
				drives = append(drives, windows.UTF16ToString(buf[start:i]))
			}
			start = i + 1
		}
	}

	sysDrive := normalizeWinDrive(os.Getenv("SystemDrive"))
	if sysDrive == "" {
		sysDrive = "C:\\"
	}

	out := make([]model.DetectedVolume, 0, len(drives))
	for _, drv := range drives {
		rootPtr, err := windows.UTF16PtrFromString(drv)
		if err != nil {
			continue
		}
		dt := windows.GetDriveType(rootPtr)
		driveType := ""
		switch dt {
		case windows.DRIVE_FIXED:
			driveType = "fixed"
		case windows.DRIVE_REMOVABLE:
			driveType = "removable"
		default:
			// 跳过光驱、未知设备与未就绪卷
			continue
		}

		space, err := GetDiskSpace(drv)
		if err != nil {
			continue
		}

		volNameBuf := make([]uint16, 256)
		fsNameBuf := make([]uint16, 256)
		var volFlags uint32
		_ = windows.GetVolumeInformation(
			rootPtr,
			&volNameBuf[0], uint32(len(volNameBuf)),
			nil, nil, &volFlags,
			&fsNameBuf[0], uint32(len(fsNameBuf)),
		)
		volLabel := windows.UTF16ToString(volNameBuf)
		fsName := windows.UTF16ToString(fsNameBuf)
		isReadOnly := (volFlags & windows.FILE_READ_ONLY_VOLUME) != 0

		normDrv := normalizeWinDrive(drv)
		isSys := strings.EqualFold(normDrv, sysDrive)
		sysReason := ""
		if isSys {
			sysReason = "Windows 系统盘默认保护，禁止参与下载写入"
		}

		out = append(out, model.DetectedVolume{
			MountPoint:   normDrv,
			DeviceName:   volLabel,
			FileSystem:   fsName,
			DriveType:    driveType,
			TotalBytes:   space.TotalBytes,
			FreeBytes:    space.FreeBytes,
			IsSystemDisk: isSys,
			SystemReason: sysReason,
			IsReadOnly:   isReadOnly,
		})
	}
	return out, nil
}

// GetDiskSpace 调用 Windows GetDiskFreeSpaceExW 获取容量与可用空间。
func GetDiskSpace(path string) (DiskSpaceStat, error) {
	p := ToOSSafePath(path)
	ptr, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return DiskSpaceStat{}, err
	}
	var freeAvail, totalBytes, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeAvail, &totalBytes, &totalFree); err != nil {
		return DiskSpaceStat{}, err
	}
	return DiskSpaceStat{
		TotalBytes: int64(totalBytes),
		FreeBytes:  int64(freeAvail),
	}, nil
}

// IsProtectedSystemPath 判断路径是否位于受保护的系统盘（默认阻止将系统盘直接作为下载盘注册）。
func IsProtectedSystemPath(targetPath string) (bool, string) {
	abs, err := filepath.Abs(targetPath)
	if err != nil {
		return false, ""
	}
	vol := normalizeWinDrive(filepath.VolumeName(abs))
	sysDrive := normalizeWinDrive(os.Getenv("SystemDrive"))
	if sysDrive == "" {
		sysDrive = "C:\\"
	}
	// 仅在直接指向系统盘根目录时强制拦截；允许用户测试/手工目录显式指定子目录
	if strings.EqualFold(normalizeWinDrive(abs), sysDrive) {
		return true, "Windows 系统盘根目录默认保护，禁止注册"
	}
	if strings.EqualFold(vol, sysDrive) && strings.EqualFold(strings.TrimRight(abs, "\\"), strings.TrimRight(sysDrive, "\\")) {
		return true, "Windows 系统盘默认保护，禁止注册"
	}
	return false, ""
}

// ToOSSafePath 在 Windows 上对长度 >= 240 的路径自动添加 \\?\ 长路径前缀，规避 MAX_PATH=260 限制。
func ToOSSafePath(p string) string {
	if p == "" {
		return p
	}
	if strings.HasPrefix(p, `\\?\`) {
		return p
	}
	if len(p) < 240 {
		return p
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	abs = filepath.Clean(abs)
	if strings.HasPrefix(abs, `\\`) {
		// UNC 网络路径长路径格式 \\?\UNC\server\share
		return `\\?\UNC\` + strings.TrimPrefix(abs, `\\`)
	}
	return `\\?\` + abs
}

// GetMountDeviceID 在 Windows 下返回卷序列号作为设备身份标识。
func GetMountDeviceID(mountPoint string) (uint64, error) {
	vol := filepath.VolumeName(mountPoint)
	if vol == "" {
		abs, err := filepath.Abs(mountPoint)
		if err != nil {
			return 0, err
		}
		vol = filepath.VolumeName(abs)
	}
	root := normalizeWinDrive(vol)
	ptr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return 0, err
	}
	var serial uint32
	if err := windows.GetVolumeInformation(ptr, nil, 0, &serial, nil, nil, nil, 0); err != nil {
		return 0, err
	}
	return uint64(serial), nil
}

// DetectMediaType Windows 下暂不通过 sysfs 探测介质类型，返回空字符串表示由用户或默认策略控制。
func DetectMediaType(_ string) string {
	return ""
}

// CheckMountIntegrity 校验 Windows 盘符仍存在且卷序列号未异常变化。
func CheckMountIntegrity(mountPoint string, expectedDevID uint64) error {
	if _, err := GetDiskSpace(mountPoint); err != nil {
		return fmt.Errorf("磁盘不可访问: %w", err)
	}
	if expectedDevID != 0 {
		cur, err := GetMountDeviceID(mountPoint)
		if err != nil {
			return err
		}
		if cur != expectedDevID {
			return fmt.Errorf("检测到盘符卷序列号变化(期望 %d，当前 %d)，疑似掉盘或换盘", expectedDevID, cur)
		}
	}
	return nil
}

// RenameWithRetry Windows 下执行原子 Rename，遇到杀毒软件/资源管理器瞬时占用时指数退避重试。
func RenameWithRetry(src, dst string) error {
	delays := []time.Duration{
		100 * time.Millisecond,
		250 * time.Millisecond,
		500 * time.Millisecond,
		1 * time.Second,
		2 * time.Second,
	}
	srcSafe := ToOSSafePath(src)
	dstSafe := ToOSSafePath(dst)

	var lastErr error
	for attempt := 0; attempt <= len(delays); attempt++ {
		err := os.Rename(srcSafe, dstSafe)
		if err == nil {
			return nil
		}
		lastErr = err
		if !isWinRetryableRenameErr(err) || attempt == len(delays) {
			break
		}
		time.Sleep(delays[attempt])
	}
	return lastErr
}

func isWinRetryableRenameErr(err error) bool {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		// ERROR_ACCESS_DENIED (5) / ERROR_SHARING_VIOLATION (32) / ERROR_LOCK_VIOLATION (33)
		return errno == windows.ERROR_ACCESS_DENIED ||
			errno == windows.ERROR_SHARING_VIOLATION ||
			errno == windows.ERROR_LOCK_VIOLATION
	}
	return false
}

func normalizeWinDrive(d string) string {
	s := strings.TrimSpace(d)
	if len(s) == 2 && s[1] == ':' {
		return strings.ToUpper(s) + `\`
	}
	if len(s) == 3 && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return strings.ToUpper(s[:2]) + `\`
	}
	return s
}

// 避免未使用的 unsafe 导入报警（供后续扩展 WinAPI 留用）。
var _ = unsafe.Sizeof(0)
