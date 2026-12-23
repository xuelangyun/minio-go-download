package downloader

import (
	"context"
	"sync"
)

// dynamicSemaphore 支持运行时热更新容量上限与 context 取消的并发信号量。
// 调大上限立即唤醒等待中的协程；调小上限不中断在途任务，待自然归还后收敛到新上限。
type dynamicSemaphore struct {
	mu     sync.Mutex
	limit  int
	inUse  int
	waitCh chan struct{}
}

// newDynamicSemaphore 创建动态信号量，最小容量为 1。
func newDynamicSemaphore(limit int) *dynamicSemaphore {
	if limit < 1 {
		limit = 1
	}
	return &dynamicSemaphore{
		limit:  limit,
		waitCh: make(chan struct{}),
	}
}

// Acquire 获取 1 个并发槽位，阻塞直至存在可用槽位或 ctx 被取消。
func (s *dynamicSemaphore) Acquire(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.mu.Lock()
		if s.inUse < s.limit {
			s.inUse++
			s.mu.Unlock()
			return nil
		}
		ch := s.waitCh
		s.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

// Release 归还 1 个并发槽位并广播唤醒等待中的协程。
func (s *dynamicSemaphore) Release() {
	s.mu.Lock()
	if s.inUse > 0 {
		s.inUse--
	}
	s.broadcastLocked()
	s.mu.Unlock()
}

// SetLimit 运行时热更新容量上限（最小为 1）；当存在可用槽位时立即唤醒等待协程。
func (s *dynamicSemaphore) SetLimit(limit int) {
	if limit < 1 {
		limit = 1
	}
	s.mu.Lock()
	old := s.limit
	s.limit = limit
	if limit > old || s.inUse < s.limit {
		s.broadcastLocked()
	}
	s.mu.Unlock()
}

// Limit 返回当前生效的并发上限。
func (s *dynamicSemaphore) Limit() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.limit
}

// InUse 返回当前已占用的并发数。
func (s *dynamicSemaphore) InUse() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inUse
}

func (s *dynamicSemaphore) broadcastLocked() {
	close(s.waitCh)
	s.waitCh = make(chan struct{})
}
