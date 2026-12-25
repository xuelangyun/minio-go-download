//go:build linux

package disk

import (
	"os"

	"golang.org/x/sys/unix"
)

const (
	// DefaultWritebackWindowBytes Linux 异步滑窗回写默认窗口大小（32 MiB）。
	DefaultWritebackWindowBytes int64 = 32 * 1024 * 1024
	// SerialWritebackWindowBytes Linux 单盘串行顺序写大滑窗回写阈值（128 MiB），减少 XFS extent 切分与元数据日志刷盘。
	SerialWritebackWindowBytes int64 = 128 * 1024 * 1024
	// MinWritebackFileBytes 触发关闭前异步回写与页缓存回收的最小文件大小（4 MiB），避免小文件额外系统调用。
	MinWritebackFileBytes int64 = 4 * 1024 * 1024
)

var defaultEvictDispatcher = newEvictDispatcher(evictQueueSize, evictWorkerIdleTimeout, execLinuxEvictTask)

// execLinuxEvictTask 在设备专属后台协程中等待先前 WB_SYNC_NONE 异步回写落盘并释放干净页缓存，不阻塞主写盘协程。
func execLinuxEvictTask(task evictWindowTask) {
	if task.fd < 0 {
		return
	}
	if task.length > 0 {
		if err := unix.SyncFileRange(task.fd, task.offset, task.length, unix.SYNC_FILE_RANGE_WAIT_BEFORE); err == nil {
			_ = unix.Fadvise(task.fd, task.offset, task.length, unix.FADV_DONTNEED)
		}
	}
	if task.closeFD {
		_ = unix.Fadvise(task.fd, 0, 0, unix.FADV_DONTNEED)
		_ = unix.Close(task.fd)
	}
}

// dupFDCloseOnExec 复制文件描述符并原子附加 FD_CLOEXEC 标志，失败时返回 -1。
func dupFDCloseOnExec(fd int) int {
	if fd < 0 {
		return -1
	}
	dupFD, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil || dupFD < 0 {
		return -1
	}
	return dupFD
}

// statFDDeviceID 通过 fstat 获取文件所属文件系统设备号（st_dev），用于按设备/挂载盘隔离后台回收队列。
func statFDDeviceID(fd int) uint64 {
	if fd < 0 {
		return 0
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0
	}
	return uint64(st.Dev)
}

// FileWriteback 封装 Linux 下的非阻塞异步滑窗回写（sync_file_range）与按设备隔离的后台页缓存回收（posix_fadvise FADV_DONTNEED）。
// 主写盘协程仅下发微秒级 WB_SYNC_NONE 异步刷盘指令，将等待落盘与页缓存释放完全卸载至目标设备专属后台协程，
// 既消除单盘串行写停顿，也避免多盘并发时某块慢盘/故障盘阻塞其他盘的页缓存回收。
type FileWriteback struct {
	f           *os.File // 目标写入文件句柄
	fd          int      // 原始文件描述符
	evictFD     int      // 供后台异步回收使用的独立复制描述符（未分配时为 -1）
	evictDev    uint64   // 文件所属文件系统设备号（st_dev），用于按设备隔离回收协程
	windowBytes int64    // 触发异步回写的滑窗字节阈值
	osWritten   int64    // 已写入内核页缓存的累计字节数
	asyncSynced int64    // 已异步下发回写指令的累计字节偏移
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
		evictFD:     -1,
		windowBytes: windowBytes,
	}
}

// ensureEvictFD 按需为当前大文件复制一次独立描述符并解析所属设备号，供设备专属后台协程保序使用。
func (w *FileWriteback) ensureEvictFD() bool {
	if w.evictFD >= 0 {
		return true
	}
	if w.fd < 0 {
		return false
	}
	w.evictFD = dupFDCloseOnExec(w.fd)
	if w.evictFD < 0 {
		return false
	}
	w.evictDev = statFDDeviceID(w.evictFD)
	return true
}

// Write 将缓冲刷出的数据写入底层文件，每满一个窗口非阻塞发起异步回写并交由设备专属后台协程跟进释放页缓存。
func (w *FileWriteback) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	if n > 0 {
		w.osWritten += int64(n)
		if w.fd >= 0 && w.osWritten-w.asyncSynced >= w.windowBytes {
			curStart := w.asyncSynced
			curLen := w.osWritten - w.asyncSynced

			// 非阻塞发起当前窗口异步回写，不等待落盘以确保单盘写协程持续满速推流
			_ = unix.SyncFileRange(w.fd, curStart, curLen, unix.SYNC_FILE_RANGE_WRITE)
			w.asyncSynced = w.osWritten

			if w.ensureEvictFD() {
				defaultEvictDispatcher.EnqueueWindow(w.evictDev, evictWindowTask{
					fd:      w.evictFD,
					offset:  curStart,
					length:  curLen,
					closeFD: false,
				})
			}
		}
	}
	return n, err
}

// Finish 在 bufio.Writer.Flush()（以及可选 f.Sync()）之后、f.Close() 之前调用，
// 异步触发尾部残余脏页回写并将页缓存等待释放与复制描述符关闭移交设备专属后台协程。
func (w *FileWriteback) Finish(fsynced bool) {
	if w == nil || w.fd < 0 {
		return
	}
	if w.osWritten < MinWritebackFileBytes && w.asyncSynced == 0 {
		w.Close()
		return
	}
	if fsynced {
		_ = unix.Fadvise(w.fd, 0, 0, unix.FADV_DONTNEED)
		w.Close()
		return
	}
	remStart := w.asyncSynced
	remLen := w.osWritten - w.asyncSynced
	if remLen > 0 {
		_ = unix.SyncFileRange(w.fd, remStart, remLen, unix.SYNC_FILE_RANGE_WRITE)
		w.asyncSynced = w.osWritten
	}
	if w.ensureEvictFD() {
		efd := w.evictFD
		dev := w.evictDev
		w.evictFD = -1
		defaultEvictDispatcher.EnqueueClose(dev, evictWindowTask{
			fd:      efd,
			offset:  remStart,
			length:  remLen,
			closeFD: true,
		})
	} else {
		_ = unix.Fadvise(w.fd, 0, 0, unix.FADV_DONTNEED)
	}
}

// Close 幂等释放后台回收复制描述符，供异常中断路径 defer 兜底防 fd 泄漏。
func (w *FileWriteback) Close() {
	if w == nil || w.evictFD < 0 {
		return
	}
	efd := w.evictFD
	dev := w.evictDev
	w.evictFD = -1
	defaultEvictDispatcher.EnqueueClose(dev, evictWindowTask{
		fd:      efd,
		offset:  0,
		length:  0,
		closeFD: true,
	})
}

// FinishFileWriteback 用于多 Range WriteAt 等非顺序流写完后的收尾异步回写与按设备隔离的后台页缓存回收。
func FinishFileWriteback(f *os.File, totalWritten int64, fsynced bool) {
	if f == nil || totalWritten < MinWritebackFileBytes {
		return
	}
	fd := int(f.Fd())
	if fsynced {
		_ = unix.Fadvise(fd, 0, 0, unix.FADV_DONTNEED)
		return
	}
	_ = unix.SyncFileRange(fd, 0, totalWritten, unix.SYNC_FILE_RANGE_WRITE)
	if efd := dupFDCloseOnExec(fd); efd >= 0 {
		dev := statFDDeviceID(efd)
		defaultEvictDispatcher.EnqueueClose(dev, evictWindowTask{
			fd:      efd,
			offset:  0,
			length:  totalWritten,
			closeFD: true,
		})
	} else {
		_ = unix.Fadvise(fd, 0, 0, unix.FADV_DONTNEED)
	}
}
