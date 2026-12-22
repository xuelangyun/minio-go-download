//go:build linux

package disk

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// PreallocateFile Linux 下通过 unix.Fallocate 预分配大文件空间；遇到 exFAT/FAT32 等不支持时静默忽略。
func PreallocateFile(f *os.File, size int64) error {
	if f == nil || size <= 0 {
		return nil
	}
	err := unix.Fallocate(int(f.Fd()), 0, 0, size)
	if err != nil {
		if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.ENOSYS) {
			return nil
		}
		return err
	}
	return nil
}
