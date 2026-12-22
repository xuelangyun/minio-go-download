//go:build windows

package downloader

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

// classifyOSDiskError 精准匹配 Windows 磁盘满与物理掉盘错误码。
func classifyOSDiskError(err error, mountHealthy bool) (FaultKind, bool) {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return FaultNetwork, false
	}

	switch errno {
	case windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL:
		return FaultDiskFull, true
	case windows.ERROR_NOT_READY,
		windows.ERROR_BAD_UNIT,
		windows.ERROR_DEV_NOT_EXIST,
		windows.ERROR_WRITE_PROTECT,
		windows.ERROR_IO_DEVICE,
		windows.ERROR_GEN_FAILURE,
		windows.ERROR_UNRECOGNIZED_VOLUME,
		windows.ERROR_FILE_INVALID:
		return FaultDiskOffline, true
	case windows.ERROR_PATH_NOT_FOUND, windows.ERROR_BAD_NETPATH:
		// 仅在同时确认挂载点或盘根身份探针失败时才判定为掉盘
		if !mountHealthy {
			return FaultDiskOffline, true
		}
	}
	return FaultNetwork, false
}
