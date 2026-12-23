//go:build linux

package downloader

import "golang.org/x/sys/unix"

// totalSystemMemoryBytes 返回 Linux 宿主机物理总内存字节数（零 CGO），失败返回 0。
func totalSystemMemoryBytes() int64 {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return 0
	}
	unit := uint64(info.Unit)
	if unit == 0 {
		unit = 1
	}
	return int64(uint64(info.Totalram) * unit)
}
