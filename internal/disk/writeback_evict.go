package disk

import (
	"sync"
	"time"
)

const (
	// evictQueueSize 单设备页缓存回收有界任务队列容量（512 × 32 MiB ≈ 16 GiB 在途窗口）。
	evictQueueSize = 512
	// evictWorkerIdleTimeout 单设备后台回收协程空闲自动退出时间，防止热插拔换盘后长期残留闲置协程。
	evictWorkerIdleTimeout = 60 * time.Second
)

// evictWindowTask 后台异步等待回写完成并释放页缓存的任务描述。
type evictWindowTask struct {
	fd      int   // 独立复制的文件描述符
	offset  int64 // 待回收窗口起始字节偏移
	length  int64 // 待回收窗口字节长度（0 表示仅执行收尾关闭）
	closeFD bool  // 任务完成后是否关闭该复制描述符
}

// devEvictQueue 单个物理设备/挂载点独占的异步页缓存回收队列。
type devEvictQueue struct {
	devID           uint64
	ch              chan evictWindowTask
	overflowWaiters int // 仅在 evictDispatcher.mu 保护下读写，用于防止满队列兜底投递时协程提前退出
}

// evictDispatcher 按文件系统设备号（st_dev）隔离后台页缓存回收协程，
// 避免多块磁盘并发写入时某块慢盘/故障盘阻塞其他健康盘的页缓存释放与 fd 关闭。
type evictDispatcher struct {
	queueSize   int
	idleTimeout time.Duration
	execFn      func(evictWindowTask)

	mu     sync.Mutex
	queues map[uint64]*devEvictQueue
}

func newEvictDispatcher(queueSize int, idleTimeout time.Duration, execFn func(evictWindowTask)) *evictDispatcher {
	if queueSize < 1 {
		queueSize = evictQueueSize
	}
	if idleTimeout <= 0 {
		idleTimeout = evictWorkerIdleTimeout
	}
	return &evictDispatcher{
		queueSize:   queueSize,
		idleTimeout: idleTimeout,
		execFn:      execFn,
		queues:      make(map[uint64]*devEvictQueue),
	}
}

func (d *evictDispatcher) getOrCreateLocked(devID uint64) *devEvictQueue {
	q, ok := d.queues[devID]
	if ok {
		return q
	}
	q = &devEvictQueue{
		devID: devID,
		ch:    make(chan evictWindowTask, d.queueSize),
	}
	d.queues[devID] = q
	go d.runDeviceWorker(q)
	return q
}

// EnqueueWindow 非阻塞投递中间滑窗页缓存回收任务；该设备队列满时直接跳过，待文件收尾统一回收。
func (d *evictDispatcher) EnqueueWindow(devID uint64, task evictWindowTask) bool {
	if d == nil || task.fd < 0 {
		return false
	}
	d.mu.Lock()
	q := d.getOrCreateLocked(devID)
	select {
	case q.ch <- task:
		d.mu.Unlock()
		return true
	default:
		d.mu.Unlock()
		return false
	}
}

// EnqueueClose 保序投递文件收尾回收与描述符关闭任务，确保主写盘协程零阻塞且绝不泄漏 fd。
func (d *evictDispatcher) EnqueueClose(devID uint64, task evictWindowTask) {
	if d == nil || task.fd < 0 {
		return
	}
	d.mu.Lock()
	q := d.getOrCreateLocked(devID)
	select {
	case q.ch <- task:
		d.mu.Unlock()
		return
	default:
		// 队列已满时登记 overflowWaiters，保证该设备 worker 不会在异步投递完成前空闲退出
		q.overflowWaiters++
		d.mu.Unlock()
		go func() {
			q.ch <- task
			d.mu.Lock()
			q.overflowWaiters--
			d.mu.Unlock()
		}()
	}
}

// ActiveDeviceCount 返回当前活跃的按设备隔离回收协程数（用于观测与单测）。
func (d *evictDispatcher) ActiveDeviceCount() int {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.queues)
}

func (d *evictDispatcher) runDeviceWorker(q *devEvictQueue) {
	timer := time.NewTimer(d.idleTimeout)
	defer timer.Stop()

	for {
		select {
		case task := <-q.ch:
			if d.execFn != nil {
				d.execFn(task)
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(d.idleTimeout)
		case <-timer.C:
			d.mu.Lock()
			if len(q.ch) == 0 && q.overflowWaiters == 0 {
				delete(d.queues, q.devID)
				d.mu.Unlock()
				return
			}
			d.mu.Unlock()
			timer.Reset(d.idleTimeout)
		}
	}
}
