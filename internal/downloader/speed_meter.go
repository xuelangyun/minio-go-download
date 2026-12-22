package downloader

import (
	"sync"
	"time"
)

const (
	// defaultSpeedWindow 滑动窗口时长（4 秒：吸收 500ms 采样抖动、4MB 刷盘与 episode 切换 Sync 间隙）。
	defaultSpeedWindow = 4 * time.Second
	// minSpeedSampleInterval 最小追加采样间隔，避免高频调用塞满样本切片。
	minSpeedSampleInterval = 100 * time.Millisecond
	// minSpeedElapsed 计算速率的最短时间跨度，防止启动瞬间极短 dt 除出虚高尖峰。
	minSpeedElapsed = 300 * time.Millisecond
	// maxSpeedSamples 样本上限保护（正常 500ms 采样约 8~10 条）。
	maxSpeedSamples = 128
)

type speedSample struct {
	at    time.Time
	bytes int64
}

// speedMeter 基于真实时间戳滑动窗口的吞吐速率计算器（保证总字节守恒且消除单帧毛刺）。
type speedMeter struct {
	mu        sync.Mutex
	window    time.Duration
	samples   []speedSample
	lastSpeed float64
}

// newSpeedMeter 创建指定时间窗口的速率计算器，并用初始字节值作为基线锚点。
func newSpeedMeter(window time.Duration, startAt time.Time, initialBytes int64) *speedMeter {
	if window <= 0 {
		window = defaultSpeedWindow
	}
	return &speedMeter{
		window:  window,
		samples: []speedSample{{at: startAt, bytes: initialBytes}},
	}
}

// Reset 重置速率窗口基线（如磁盘离线、等待重连或切盘时立即清零显示）。
func (m *speedMeter) Reset(at time.Time, curBytes int64) {
	m.mu.Lock()
	m.samples = []speedSample{{at: at, bytes: curBytes}}
	m.lastSpeed = 0
	m.mu.Unlock()
}

// Sample 录入当前累计字节并返回滑动窗口平均速率（MiB/s，与项目 1024*1024 口径一致）。
func (m *speedMeter) Sample(now time.Time, curBytes int64) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()

	n := len(m.samples)
	if n == 0 {
		m.samples = []speedSample{{at: now, bytes: curBytes}}
		m.lastSpeed = 0
		return 0
	}

	last := m.samples[n-1]
	// 时间回拨或字节计数回退时重置基线，避免负数或异常尖峰
	if now.Before(last.at) || curBytes < last.bytes {
		m.samples = []speedSample{{at: now, bytes: curBytes}}
		m.lastSpeed = 0
		return 0
	}

	if now.Sub(last.at) >= minSpeedSampleInterval {
		m.samples = append(m.samples, speedSample{at: now, bytes: curBytes})
	}

	cutoff := now.Add(-m.window)
	staleCutoff := now.Add(-m.window - time.Second)
	// 常规情况下保留刚好覆盖 window 的最老锚点；长时间停顿后丢弃过期锚点，避免速率被历史空闲期摊薄
	for len(m.samples) >= 2 && now.Sub(m.samples[1].at) >= minSpeedElapsed {
		if m.samples[1].at.Before(cutoff) || m.samples[0].at.Before(staleCutoff) {
			m.samples = m.samples[1:]
			continue
		}
		break
	}
	if len(m.samples) > maxSpeedSamples {
		m.samples = m.samples[len(m.samples)-maxSpeedSamples:]
	}

	oldest := m.samples[0]
	elapsed := now.Sub(oldest.at)
	if elapsed < minSpeedElapsed {
		return m.lastSpeed
	}
	delta := curBytes - oldest.bytes
	if delta <= 0 {
		m.lastSpeed = 0
		return 0
	}
	m.lastSpeed = float64(delta) / (1024.0 * 1024.0) / elapsed.Seconds()
	return m.lastSpeed
}
