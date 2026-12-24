//go:build linux

package disk

import (
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	// DefaultWritebackWindowBytes Linux 异步滑窗回写默认窗口大小（32 MiB）。
	DefaultWritebackWindowBytes int64 = 32 * 1024 * 1024
	// MinWritebackFileBytes 触发关闭前异步回写与页缓存回收的最小文件大小（4 MiB），避免小文件额外系统调用。
	MinWritebackFileBytes int64 = 4 * 1024 * 1024
	// evictWorkerCount 后台异步页缓存回收固定工作协程数（按文件描述符取模路由保证单文件严格保序）。
	evictWorkerCount = 4
	// evictQueueSize 单个回收协程有界任务队列容量。
	evictQueueSize = 2048
)

// evictWindowTask 后台异步等待回写完成并释放页缓存的任务描述。
type evictWindowTask struct {
	fd      int   // 独立复制的文件描述符
	offset  int64 // 待回收窗口起始字节偏移
	length  int64 // 待回收窗口字节长度（0 表示仅执行收尾关闭）
	closeFD bool  // 任务完成后是否关闭该复制描述符
}

var (
	evictInitOnce sync.Once
	evictQueues   [evictWorkerCount]chan evictWindowTask
)

// initEvictWorkers 惰性启动固定数量的后台页缓存异步回收协程。
func initEvictWorkers() {
	evictInitOnce.Do(func() {
		for i := 0; i < evictWorkerCount; i++ {
			ch := make(chan evictWindowTask, evictQueueSize)
			evictQueues[i] = ch
			go runEvictWorker(ch)
		}
	})
}

// runEvictWorker 后台消费异步回写窗口：仅等待先前 WB_SYNC_NONE 异步回写自然落盘后回收干净页，不阻塞主写盘协程。
func runEvictWorker(ch <-chan evictWindowTask) {
	for task := range ch {
		if task.fd < 0 {
			continue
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

// enqueueEvictWindow 非阻塞投递中间滑窗页缓存回收任务；队列满时直接跳过，待文件收尾统一回收。
func enqueueEvictWindow(task evictWindowTask) {
	if task.fd < 0 {
		return
	}
	initEvictWorkers()
	idx := task.fd % evictWorkerCount
	select {
	case evictQueues[idx] <- task:
	default:
	}
}

// enqueueEvictClose 保序投递文件收尾回收与描述符关闭任务，确保主写盘协程零阻塞且绝不泄漏 fd。
func enqueueEvictClose(task evictWindowTask) {
	if task.fd < 0 {
		return
	}
	initEvictWorkers()
	idx := task.fd % evictWorkerCount
	select {
	case evictQueues[idx] <- task:
	default:
		ch := evictQueues[idx]
		go func() {
			ch <- task
		}()
	}
}

// FileWriteback 封装 Linux 下的非阻塞异步滑窗回写（sync_file_range）与后台页缓存回收（posix_fadvise FADV_DONTNEED）。
// 主写盘协程仅下发微秒级 WB_SYNC_NONE 异步刷盘指令，将等待落盘与页缓存释放完全卸载至后台协程，彻底消除单盘串行写停顿。
type FileWriteback struct {
	f           *os.File // 目标写入文件句柄
	fd          int      // 原始文件描述符
	evictFD     int      // 供后台异步回收使用的独立复制描述符（未分配时为 -1）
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

// ensureEvictFD 按需为当前大文件复制一次独立描述符供后台回收协程顺序使用。
func (w *FileWriteback) ensureEvictFD() bool {
	if w.evictFD >= 0 {
		return true
	}
	if w.fd < 0 {
		return false
	}
	w.evictFD = dupFDCloseOnExec(w.fd)
	return w.evictFD >= 0
}

// Write 将缓冲刷出的数据写入底层文件，每满一个窗口非阻塞发起异步回写并交由后台协程跟进释放页缓存。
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
				enqueueEvictWindow(evictWindowTask{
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
// 异步触发尾部残余脏页回写并将页缓存等待释放与复制描述符关闭移交后台协程。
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
		w.evictFD = -1
		enqueueEvictClose(evictWindowTask{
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
	w.evictFD = -1
	enqueueEvictClose(evictWindowTask{
		fd:      efd,
		offset:  0,
		length:  0,
		closeFD: true,
	})
}

// FinishFileWriteback 用于多 Range WriteAt 等非顺序流写完后的收尾异步回写与后台页缓存回收。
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
		enqueueEvictClose(evictWindowTask{
			fd:      efd,
			offset:  0,
			length:  totalWritten,
			closeFD: true,
		})
	} else {
		_ = unix.Fadvise(fd, 0, 0, unix.FADV_DONTNEED)
	}
}
