//go:build windows

package disk

import (
	"io"
	"os"

	"golang.org/x/sys/windows"
)

// PreallocateFile Windows 下通过 Seek(SetFilePointerEx) + SetEndOfFile 预分配连续空间减少碎片。
func PreallocateFile(f *os.File, size int64) error {
	if f == nil || size <= 0 {
		return nil
	}
	if _, err := f.Seek(size, io.SeekStart); err != nil {
		return nil // 预分配为性能增强项，不支持的文件系统静默回退
	}
	_ = windows.SetEndOfFile(windows.Handle(f.Fd()))
	_, _ = f.Seek(0, io.SeekStart)
	return nil
}
