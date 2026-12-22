//go:build linux

package downloader

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// classifyOSDiskError 精准匹配 Linux ENOSPC 与 EIO/ENODEV/ENXIO/EROFS/ESTALE 掉盘错误码。
func classifyOSDiskError(err error, mountHealthy bool) (FaultKind, bool) {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return FaultNetwork, false
	}

	switch errno {
	case unix.ENOSPC, unix.EDQUOT:
		return FaultDiskFull, true
	case unix.EIO, unix.ENODEV, unix.ENXIO, unix.EROFS, unix.ESTALE, unix.ESHUTDOWN:
		return FaultDiskOffline, true
	case unix.ENOENT:
		if !mountHealthy {
			return FaultDiskOffline, true
		}
	}
	return FaultNetwork, false
}
