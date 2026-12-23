package telemetry

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"minio-downloader/internal/model"
)

// Sampler 提供 500ms 周期采集实时遥测数据的抽象回调。
type Sampler interface {
	SampleFrame() model.TelemetryFrame
}

// Hub 线程安全的 500ms SSE 实时遥测广播中心（慢消费者丢帧保护，绝不阻塞引擎）。
type Hub struct {
	sampler Sampler

	mu      sync.RWMutex
	closed  bool
	clients map[chan []byte]struct{}
	lastRaw []byte
}

// NewHub 创建 SSE 遥测推送中心。
func NewHub(sampler Sampler) *Hub {
	return &Hub{
		sampler: sampler,
		clients: make(map[chan []byte]struct{}),
	}
}

// Run 启动 500ms 定时聚合广播循环，直至 ctx 取消。
func (h *Hub) Run(ctx context.Context) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			h.closeAll()
			return
		case <-ticker.C:
			frame := h.sampler.SampleFrame()
			raw, err := json.Marshal(frame)
			if err != nil {
				continue
			}
			h.broadcast(raw)
		}
	}
}

// Subscribe 注册一个 SSE 订阅通道并返回取消订阅函数；若 Hub 已关闭则立即返回已关闭通道，避免阻塞优雅停机。
func (h *Hub) Subscribe() (<-chan []byte, func()) {
	ch := make(chan []byte, 4)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	h.clients[ch] = struct{}{}
	latest := h.lastRaw
	h.mu.Unlock()

	// 立即推送最近一帧，避免前端连接后白等 500ms
	if len(latest) > 0 {
		select {
		case ch <- latest:
		default:
		}
	}

	unsub := func() {
		h.mu.Lock()
		if _, ok := h.clients[ch]; ok {
			delete(h.clients, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
	return ch, unsub
}

func (h *Hub) broadcast(raw []byte) {
	h.mu.Lock()
	h.lastRaw = raw
	for ch := range h.clients {
		select {
		case ch <- raw:
		default:
			// 慢消费者直接丢弃旧帧，确保绝不反压下载器或核查器
		}
	}
	h.mu.Unlock()
}

func (h *Hub) closeAll() {
	h.mu.Lock()
	h.closed = true
	for ch := range h.clients {
		delete(h.clients, ch)
		close(ch)
	}
	h.mu.Unlock()
}
