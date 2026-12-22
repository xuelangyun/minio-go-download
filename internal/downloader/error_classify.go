package downloader

import (
	"errors"
	"strings"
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

// ClassifyTransferError 根据底层系统错误与当前挂载健康状态精准分类故障类型。
func ClassifyTransferError(err error, mountHealthy bool) FaultKind {
	if err == nil {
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
