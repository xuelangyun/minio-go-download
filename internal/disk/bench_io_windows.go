//go:build windows

package disk

import (
	"os"

	"golang.org/x/sys/windows"
)

const (
	winFlagNoBuffering  uint32 = 0x20000000
	winFlagWriteThrough uint32 = 0x80000000
)

// openBenchmarkFile 在 Windows 下优先以 FILE_FLAG_NO_BUFFERING|FILE_FLAG_WRITE_THROUGH 打开测速文件，
// 绕过 Windows 系统缓存测出真实物理落盘速率；若底层驱动不支持则自动降级为常规文件 + Sync。
func openBenchmarkFile(path string, totalBytes int64) (*os.File, bool, error) {
	safePath := ToOSSafePath(path)
	if ptr, err := windows.UTF16PtrFromString(safePath); err == nil {
		handle, cErr := windows.CreateFile(
			ptr,
			windows.GENERIC_WRITE,
			0,
			nil,
			windows.CREATE_ALWAYS,
			windows.FILE_ATTRIBUTE_NORMAL|winFlagNoBuffering|winFlagWriteThrough,
			0,
		)
		if cErr == nil && handle != windows.InvalidHandle {
			f := os.NewFile(uintptr(handle), safePath)
			_ = PreallocateFile(f, totalBytes)
			return f, true, nil
		}
	}

	f, err := os.OpenFile(safePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, false, err
	}
	_ = PreallocateFile(f, totalBytes)
	return f, false, nil
}
