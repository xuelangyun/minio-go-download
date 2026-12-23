//go:build linux

package disk

import (
	"os"

	"golang.org/x/sys/unix"
)

const (
	// DefaultWritebackWindowBytes Linux 异步滑窗回写默认窗口大小（32 MiB）。
	DefaultWritebackWindowBytes int64 = 32 * 1024 * 1024
	// MinWritebackFileBytes 触发关闭前异步回写与页缓存回收的最小文件大小（4 MiB），避免小文件额外系统调用。
	MinWritebackFileBytes int64 = 4 * 1024 * 1024
)

// FileWriteback 封装 Linux 下的异步滑窗回写（sync_file_range）与页缓存回收（posix_fadvise FADV_DONTNEED）。
// 写入大文件时每满一个窗口即异步触发内核刷盘，并在新窗口发起后等待上一窗口落盘完成并释放其页缓存，
// 既避免大内存积累数十 GB 脏页引发的突发卡顿，也防止交付数据挤出同机 MinIO 热读缓存。
type FileWriteback struct {
	f           *os.File
	fd          int
	windowBytes int64
	osWritten   int64
	asyncSynced int64
	evicted     int64
}

// NewFileWriteback 创建基于给定文件句柄的流式回写包装器。
func NewFileWriteback(f *os.File, windowBytes int64) *FileWriteback {
	if windowBytes <= 0 {
		windowBytes = DefaultWritebackWindowBytes
	}
	fd := -1
	if f != nil {
		fd = int(f.Fd())
	}
	return &FileWriteback{
		f:           f,
		fd:          fd,
		windowBytes: windowBytes,
	}
}

// Write 将缓冲刷出的数据写入底层文件，并按滑窗节奏平滑触发异步回写与前窗页缓存回收。
func (w *FileWriteback) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	if n > 0 {
		w.osWritten += int64(n)
		if w.fd >= 0 && w.osWritten-w.asyncSynced >= w.windowBytes {
			prevStart := w.evicted
			prevLen := w.asyncSynced - w.evicted
			curStart := w.asyncSynced
			curLen := w.osWritten - w.asyncSynced

			// 1. 先异步发起当前窗口回写，保证磁盘队列持续有活干、不出现管线气泡
			_ = unix.SyncFileRange(w.fd, curStart, curLen, unix.SYNC_FILE_RANGE_WRITE)

			// 2. 再等待上一窗口落盘完成并立即释放其页缓存（Linux 仅对已落盘的干净页生效 FADV_DONTNEED）
			if prevLen > 0 {
				if sErr := unix.SyncFileRange(
					w.fd, prevStart, prevLen,
					unix.SYNC_FILE_RANGE_WAIT_BEFORE|unix.SYNC_FILE_RANGE_WRITE|unix.SYNC_FILE_RANGE_WAIT_AFTER,
				); sErr == nil {
					_ = unix.Fadvise(w.fd, prevStart, prevLen, unix.FADV_DONTNEED)
				}
				w.evicted = w.asyncSynced
			}
			w.asyncSynced = w.osWritten
		}
	}
	return n, err
}

// Finish 在 bufio.Writer.Flush()（以及可选 f.Sync()）之后、f.Close() 之前调用，
// 异步触发尾部残余脏页回写并通知内核回收已落盘页缓存（非阻塞，不引入 fsync 延迟）。
func (w *FileWriteback) Finish(fsynced bool) {
	if w == nil || w.fd < 0 {
		return
	}
	if w.osWritten < MinWritebackFileBytes && w.asyncSynced == 0 {
		return
	}
	if !fsynced {
		if rem := w.osWritten - w.asyncSynced; rem > 0 {
			_ = unix.SyncFileRange(w.fd, w.asyncSynced, rem, unix.SYNC_FILE_RANGE_WRITE)
		}
	}
	_ = unix.Fadvise(w.fd, 0, 0, unix.FADV_DONTNEED)
}

// FinishFileWriteback 用于多 Range WriteAt 等非顺序流写完后的收尾异步回写与页缓存提示。
func FinishFileWriteback(f *os.File, totalWritten int64, fsynced bool) {
	if f == nil || totalWritten < MinWritebackFileBytes {
		return
	}
	fd := int(f.Fd())
	if !fsynced {
		_ = unix.SyncFileRange(fd, 0, totalWritten, unix.SYNC_FILE_RANGE_WRITE)
	}
	_ = unix.Fadvise(fd, 0, 0, unix.FADV_DONTNEED)
}
