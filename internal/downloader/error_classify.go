package downloader

import (
	"errors"
	"fmt"
	"strings"

	"minio-downloader/internal/disk"
)

// FaultKind 故障精准分类结果（防止网络抖动误判物理掉盘）。
type FaultKind int

const (
	// FaultNetwork 普通网络或远端抖动（在原盘退避重试，不触发掉盘状态机）。
	FaultNetwork FaultKind = iota
	// FaultDiskFull 磁盘空间满（直接标记盘 FULL 并改派未完成项，不等待重连）。
	FaultDiskFull
	// FaultDiskOffline 物理掉盘、I/O 故障或挂载点退化（触发该盘独立掉盘状态机）。
	FaultDiskOffline
)

var (
	// ErrInsufficientSpace 预检阶段发现当前盘剩余空间不足以容纳整条 episode。
	ErrInsufficientSpace = errors.New("当前盘剩余空间不足")
	// ErrDiskIntegrityFailed 写入前设备号或身份校验失败（疑似掉盘/卸载）。
	ErrDiskIntegrityFailed = errors.New("磁盘挂载完整性或身份校验失败")
)

// RemoteReadError 标记来源于远端对象存储（MinIO ListObjects / GetObject / Read）的错误，
// 防止远端服务端或代理返回包含 "no space left on device" / "input/output error" 的报错时误判为本地目标盘故障。
type RemoteReadError struct {
	Op  string
	Key string
	Err error
}

func (e *RemoteReadError) Error() string {
	if e == nil {
		return ""
	}
	if e.Key != "" {
		return fmt.Sprintf("%s(%s): %v", e.Op, e.Key, e.Err)
	}
	return fmt.Sprintf("%s: %v", e.Op, e.Err)
}

func (e *RemoteReadError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// wrapRemoteReadError 将远端 MinIO 读取/列举错误包装为 RemoteReadError，避免与本地磁盘错误混淆。
func wrapRemoteReadError(op, key string, err error) error {
	if err == nil {
		return nil
	}
	var existing *RemoteReadError
	if errors.As(err, &existing) {
		return err
	}
	return &RemoteReadError{Op: op, Key: key, Err: err}
}

// ClassifyTransferError 根据底层系统错误与当前挂载健康状态精准分类故障类型。
func ClassifyTransferError(err error, mountHealthy bool) FaultKind {
	if err == nil {
		return FaultNetwork
	}
	// 远端 MinIO 错误绝不应触发本地目标盘 FULL 或 OFFLINE 状态机
	var remoteErr *RemoteReadError
	if errors.As(err, &remoteErr) {
		return FaultNetwork
	}
	if errors.Is(err, ErrInsufficientSpace) {
		return FaultDiskFull
	}
	if errors.Is(err, ErrDiskIntegrityFailed) {
		return FaultDiskOffline
	}
	if kind, matched := classifyOSDiskError(err, mountHealthy); matched {
		return kind
	}

	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "no space left on device") || strings.Contains(msg, "not enough space on the disk") {
		return FaultDiskFull
	}
	if !mountHealthy {
		if strings.Contains(msg, "input/output error") ||
			strings.Contains(msg, "device is not ready") ||
			strings.Contains(msg, "the system cannot find the path specified") ||
			strings.Contains(msg, "read-only file system") {
			return FaultDiskOffline
		}
	}
	return FaultNetwork
}

// FormatDiskFullDiagnostic 为满盘/ENOSPC/EDQUOT 错误补充当前挂载点的实时剩余空间与 inode 诊断信息，
// 便于快速区分“数据块写满”“inode 耗尽”或“文件系统配额限制”。
func FormatDiskFullDiagnostic(mountPoint string, reserveBytes int64, err error) string {
	base := ""
	if err != nil {
		base = err.Error()
	}
	sp, statErr := disk.GetDiskSpace(mountPoint)
	if statErr != nil {
		return base
	}
	return formatDiskFullDiagnosticWithStat(sp, reserveBytes, base)
}

func formatDiskFullDiagnosticWithStat(sp disk.DiskSpaceStat, reserveBytes int64, base string) string {
	lower := strings.ToLower(base)
	freeStr := formatBytesHuman(sp.FreeBytes)
	reserveStr := formatBytesHuman(reserveBytes)

	if strings.Contains(lower, "disk quota exceeded") || strings.Contains(lower, "edquot") {
		return fmt.Sprintf("触发文件系统配额限制(EDQUOT)，盘剩余 %s（预留 %s）: %s", freeStr, reserveStr, base)
	}
	if sp.TotalInodes > 0 && sp.FreeInodes < 1024 && sp.FreeBytes > reserveBytes {
		return fmt.Sprintf("疑似 inode 耗尽（剩余 inode %d / 总 %d，盘剩余空间仍有 %s）: %s", sp.FreeInodes, sp.TotalInodes, freeStr, base)
	}
	if sp.TotalInodes > 0 {
		return fmt.Sprintf("%s（实测盘剩余 %s，预留 %s，剩余 inode %d）", base, freeStr, reserveStr, sp.FreeInodes)
	}
	return fmt.Sprintf("%s（实测盘剩余 %s，预留 %s）", base, freeStr, reserveStr)
}

func formatBytesHuman(b int64) string {
	if b < 0 {
		b = 0
	}
	const (
		kb = 1024.0
		mb = kb * 1024
		gb = mb * 1024
		tb = gb * 1024
	)
	fb := float64(b)
	switch {
	case fb >= tb:
		return fmt.Sprintf("%.2f TiB", fb/tb)
	case fb >= gb:
		return fmt.Sprintf("%.2f GiB", fb/gb)
	case fb >= mb:
		return fmt.Sprintf("%.1f MiB", fb/mb)
	case fb >= kb:
		return fmt.Sprintf("%.1f KiB", fb/kb)
	default:
		return fmt.Sprintf("%d B", b)
	}
}
