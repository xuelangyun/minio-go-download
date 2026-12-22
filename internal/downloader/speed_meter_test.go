package downloader

import (
	"math"
	"testing"
	"time"
)

const mib = int64(1024 * 1024)

func TestSpeedMeterSmoothsBurstAndPreservesAverage(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	m := newSpeedMeter(4*time.Second, t0, 0)

	// 模拟每 500ms 交替 0 MB 与 200 MB 的突发写入（真实均速为 200 MB/s）
	var total int64
	var last float64
	for i := 1; i <= 16; i++ {
		if i%2 == 0 {
			total += 200 * mib
		}
		last = m.Sample(t0.Add(time.Duration(i)*500*time.Millisecond), total)
		if i >= 8 {
			// 窗口填满后应稳定在 170~230 MB/s 之间，而非 0 与 400 MB/s 之间大幅跳变
			if last < 170 || last > 230 {
				t.Fatalf("第 %d 拍速率抖动过大: got %.2f MB/s", i, last)
			}
		}
	}
	if math.Abs(last-200) > 25 {
		t.Fatalf("期望收敛至约 200 MB/s，实际 %.2f MB/s", last)
	}
}

func TestSpeedMeterPreventsStartupSpikeAndHandlesResume(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	base := int64(50) * 1024 * mib // 模拟续传前已下载 50 GiB
	m := newSpeedMeter(4*time.Second, t0, base)

	// 50ms 内的极短采样不应除出虚高尖峰
	if v := m.Sample(t0.Add(50*time.Millisecond), base+20*mib); v != 0 {
		t.Fatalf("启动极短间隔不应输出尖峰速率，实际 %.2f MB/s", v)
	}

	// 500ms 时新增 100 MiB，应精确输出约 200 MB/s（不应把 50 GiB 历史算进去）
	v := m.Sample(t0.Add(500*time.Millisecond), base+100*mib)
	if math.Abs(v-200) > 1 {
		t.Fatalf("续传首个有效窗口期望 200 MB/s，实际 %.2f MB/s", v)
	}
}

func TestSpeedMeterDecaysToZeroAfterStop(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	m := newSpeedMeter(4*time.Second, t0, 0)

	// 正常写入 1 秒后停止
	_ = m.Sample(t0.Add(500*time.Millisecond), 100*mib)
	_ = m.Sample(t0.Add(1000*time.Millisecond), 200*mib)

	// 持续无新增字节超过 4s 窗口后，速率应平滑归零
	var afterStop float64
	for i := 3; i <= 12; i++ {
		afterStop = m.Sample(t0.Add(time.Duration(i)*500*time.Millisecond), 200*mib)
	}
	if afterStop != 0 {
		t.Fatalf("停止写入超过窗口后速率应归零，实际 %.2f MB/s", afterStop)
	}
}

func TestSpeedMeterDropsStaleAnchorAfterSamplingGap(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	m := newSpeedMeter(4*time.Second, t0, 0)

	// 模拟采集协程卡顿/休眠 10 秒后恢复采样，再过 500ms 写入 50 MiB
	_ = m.Sample(t0.Add(10*time.Second), 200*mib)
	resumed := m.Sample(t0.Add(10500*time.Millisecond), 250*mib)
	if math.Abs(resumed-100) > 1 {
		t.Fatalf("采样断档恢复后期望约 100 MB/s，实际 %.2f MB/s", resumed)
	}
}

func TestSpeedMeterResetsOnCounterRollback(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	m := newSpeedMeter(4*time.Second, t0, 500*mib)
	if v := m.Sample(t0.Add(500*time.Millisecond), 100*mib); v != 0 {
		t.Fatalf("字节计数回退时应归零重置，实际 %.2f MB/s", v)
	}
}
