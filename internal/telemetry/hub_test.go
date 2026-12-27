package telemetry

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"minio-downloader/internal/model"
)

type countingSampler struct {
	calls atomic.Int64
}

func (s *countingSampler) SampleFrame() model.TelemetryFrame {
	n := s.calls.Add(1)
	return model.TelemetryFrame{
		TimestampMs: n,
	}
}

func TestHubSkipsSamplingWhenNoSubscribers(t *testing.T) {
	sampler := &countingSampler{}
	hub := NewHub(sampler)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Run(ctx)

	time.Sleep(1150 * time.Millisecond)
	if got := sampler.calls.Load(); got != 0 {
		t.Fatalf("无订阅者时不应触发后台采样，实际调用次数: %d", got)
	}

	// 首个订阅者接入时应立即采集首帧并返回
	ch, unsub := hub.Subscribe()
	select {
	case raw := <-ch:
		if len(raw) == 0 {
			t.Fatal("首帧数据不应为空")
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("首个订阅者应立即收到实时首帧")
	}

	if got := sampler.calls.Load(); got < 1 {
		t.Fatalf("首个订阅者接入后应至少采集 1 次，实际: %d", got)
	}

	unsub()
	afterUnsub := sampler.calls.Load()
	time.Sleep(1100 * time.Millisecond)
	if got := sampler.calls.Load(); got != afterUnsub {
		t.Fatalf("取消订阅后应停止后台采样，之前=%d 之后=%d", afterUnsub, got)
	}
}
