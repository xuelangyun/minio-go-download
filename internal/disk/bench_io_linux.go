//go:build linux

package disk

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openBenchmarkFile 在 Linux 下优先以 O_DIRECT 打开测速文件以绕过内核页缓存，测出真实物理落盘速率；
// 若目标文件系统（如 tmpfs/exFAT）不支持 O_DIRECT，则自动降级为常规文件（后续配合滑窗回写与 FADV_DONTNEED）。
func openBenchmarkFile(path string, totalBytes int64) (*os.File, bool, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_DIRECT, 0o644)
	directIO := true
	if err != nil {
		f, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return nil, false, err
		}
		directIO = false
	}
	// 预分配连续空间，避免测试过程中动态分配元数据造成的抖动
	_ = PreallocateFile(f, totalBytes)
	if !directIO {
		_ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_SEQUENTIAL)
	}
	return f, directIO, nil
}
