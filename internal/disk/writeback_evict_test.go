package disk

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEvictDispatcherIsolatesSlowDeviceFromFastDevice(t *testing.T) {
	slowStarted := make(chan struct{})
	slowRelease := make(chan struct{})
	fastDone := make(chan int, 4)

	d := newEvictDispatcher(8, 200*time.Millisecond, func(task evictWindowTask) {
		switch task.fd {
		case 101:
			// 模拟慢盘/故障盘卡在 SyncFileRange WAIT_BEFORE
			close(slowStarted)
			<-slowRelease
		default:
			fastDone <- task.fd
		}
	})

	// 即便在旧版 fd % 4 路由下 101 与 105 会碰撞到同一全局 worker，按 devID 隔离后不应互相阻塞
	if !d.EnqueueWindow(1, evictWindowTask{fd: 101, offset: 0, length: 32 << 20}) {
		t.Fatalf("慢盘任务入队失败")
	}
	<-slowStarted

	d.EnqueueWindow(2, evictWindowTask{fd: 105, offset: 0, length: 32 << 20})
	d.EnqueueClose(2, evictWindowTask{fd: 105, offset: 32 << 20, length: 8 << 20, closeFD: true})

	for i := 0; i < 2; i++ {
		select {
		case gotFD := <-fastDone:
			if gotFD != 105 {
				t.Fatalf("期望快盘 fd=105 完成，实际=%d", gotFD)
			}
		case <-time.After(1 * time.Second):
			close(slowRelease)
			t.Fatalf("快盘页缓存回收被慢盘阻塞")
		}
	}

	close(slowRelease)
}

func TestEvictDispatcherPerDeviceOrderingAndOverflowClose(t *testing.T) {
	gate := make(chan struct{})
	var mu sync.Mutex
	var order []int64
	var closedCount atomic.Int32
	done := make(chan struct{})

	d := newEvictDispatcher(2, 100*time.Millisecond, func(task evictWindowTask) {
		<-gate
		mu.Lock()
		order = append(order, task.offset)
		mu.Unlock()
		if task.closeFD {
			if closedCount.Add(1) == 1 {
				close(done)
			}
		}
	})

	// 先投递任务占满容量 2 的队列 + 正在执行的 1 个任务，再验证中间滑窗丢弃、收尾 close 必达且保序
	d.EnqueueWindow(7, evictWindowTask{fd: 10, offset: 1, length: 10})
	// 稍等首个任务进入 execFn 阻塞在 gate，随后填满 buffer=2
	time.Sleep(15 * time.Millisecond)
	d.EnqueueWindow(7, evictWindowTask{fd: 10, offset: 2, length: 10})
	d.EnqueueWindow(7, evictWindowTask{fd: 10, offset: 3, length: 10})

	// 此时队列已满，中间窗口应非阻塞跳过
	if ok := d.EnqueueWindow(7, evictWindowTask{fd: 10, offset: 99, length: 10}); ok {
		t.Fatalf("队列满时中间滑窗应跳过而非入队")
	}

	// 收尾 closeFD 走 overflow 兜底，不得阻塞调用方且必须最终送达
	d.EnqueueClose(7, evictWindowTask{fd: 10, offset: 4, length: 10, closeFD: true})

	close(gate)

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatalf("收尾 closeFD 任务未按期送达")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(order) != 4 || order[0] != 1 || order[1] != 2 || order[2] != 3 || order[3] != 4 {
		t.Fatalf("期望按序处理 [1 2 3 4]，实际=%v", order)
	}
}

func TestEvictDispatcherIdleWorkerCleanupAndRespawn(t *testing.T) {
	var processed atomic.Int32
	done := make(chan struct{}, 2)

	d := newEvictDispatcher(4, 50*time.Millisecond, func(task evictWindowTask) {
		processed.Add(1)
		done <- struct{}{}
	})

	d.EnqueueClose(42, evictWindowTask{fd: 20, closeFD: true})
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatalf("首次任务未执行")
	}

	// 等待空闲超时后自动回收该设备 worker
	deadline := time.Now().Add(1 * time.Second)
	for d.ActiveDeviceCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if got := d.ActiveDeviceCount(); got != 0 {
		t.Fatalf("空闲超时后应回收设备 worker，当前活跃数=%d", got)
	}

	// 同设备再次有任务时应自动重建 worker 正常执行
	d.EnqueueClose(42, evictWindowTask{fd: 21, closeFD: true})
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatalf("worker 空闲退出后再次投递未正常拉起")
	}
	if processed.Load() != 2 {
		t.Fatalf("期望处理 2 次任务，实际=%d", processed.Load())
	}
}
