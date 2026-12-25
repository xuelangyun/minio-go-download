package downloader

import (
	"testing"
	"time"

	"minio-downloader/internal/model"
)

func TestEstimateDiskETASeconds(t *testing.T) {
	base := time.Now()
	const mb = int64(1024 * 1024)

	// 1. 在线且有瞬时速率：剩余 400 MiB / 100 MB/s = 4s
	if got := estimateDiskETASeconds(diskETAInput{
		state:          model.DiskStateOnline,
		hasPending:     true,
		assignedItems:  4,
		completedItems: 1,
		assignedBytes:  500 * mb,
		writtenBytes:   100 * mb,
		speedMBps:      100,
		now:            base,
	}); got != 4 {
		t.Fatalf("期望瞬时速率 ETA=4s，实际=%d", got)
	}

	// 2. 瞬时速率跌到 0 时回退活跃均速：10s 写了 200 MiB = 20 MB/s，剩余 300 MiB -> 15s
	if got := estimateDiskETASeconds(diskETAInput{
		state:            model.DiskStateOnline,
		hasPending:       true,
		assignedItems:    5,
		completedItems:   2,
		assignedBytes:    500 * mb,
		writtenBytes:     200 * mb,
		speedMBps:        0,
		activeStartedAt:  base,
		activeStartBytes: 0,
		now:              base.Add(10 * time.Second),
	}); got != 15 {
		t.Fatalf("期望均速兜底 ETA=15s，实际=%d", got)
	}

	// 3. 无预估字节或实际超预估时按已完成条目均值估算剩余字节：已完成 2 条共 200 MiB，剩 3 条估 300 MiB / 50 MB/s = 6s
	if got := estimateDiskETASeconds(diskETAInput{
		state:          model.DiskStateOnline,
		hasPending:     true,
		assignedItems:  5,
		completedItems: 2,
		assignedBytes:  0,
		writtenBytes:   200 * mb,
		speedMBps:      50,
		now:            base,
	}); got != 6 {
		t.Fatalf("期望按均值估算 ETA=6s，实际=%d", got)
	}

	// 4. 队列已空但存在失败项（completed < assigned）：不应误算 ETA，返回 -1
	if got := estimateDiskETASeconds(diskETAInput{
		state:          model.DiskStateOnline,
		hasPending:     false,
		assignedItems:  3,
		completedItems: 2,
		assignedBytes:  300 * mb,
		writtenBytes:   200 * mb,
		speedMBps:      100,
		now:            base,
	}); got != -1 {
		t.Fatalf("队列空但含未完成/失败项期望 ETA=-1，实际=%d", got)
	}

	// 5. 队列已空且全部完成：返回 0
	if got := estimateDiskETASeconds(diskETAInput{
		state:          model.DiskStateOnline,
		hasPending:     false,
		assignedItems:  3,
		completedItems: 3,
		assignedBytes:  300 * mb,
		writtenBytes:   300 * mb,
		speedMBps:      0,
		now:            base,
	}); got != 0 {
		t.Fatalf("本盘全部完成期望 ETA=0，实际=%d", got)
	}

	// 6. 非 ONLINE 状态（暂停/离线/满盘）返回 -1
	for _, st := range []string{model.DiskStatePaused, model.DiskStateOffline, model.DiskStateFull, model.DiskStateWaitingReconnect} {
		if got := estimateDiskETASeconds(diskETAInput{
			state:         st,
			hasPending:    true,
			assignedItems: 2,
			assignedBytes: 200 * mb,
			speedMBps:     100,
			now:           base,
		}); got != -1 {
			t.Fatalf("状态 %s 期望 ETA=-1，实际=%d", st, got)
		}
	}
}

func TestDiskWorkerSampleTelemetryETAAndByteSync(t *testing.T) {
	base := time.Now()
	const mb = int64(1024 * 1024)

	ar := &activeRun{runID: "run_eta_test"}
	w := NewDiskWorker(ar, model.DownloadRunDisk{
		DiskUUID:      "disk-eta-1",
		Label:         "盘1",
		MountPoint:    t.TempDir(),
		DataRoot:      t.TempDir(),
		RuntimeState:  model.DiskStateOnline,
		AssignedItems: 2,
		AssignedBytes: 500 * mb,
		WrittenBytes:  0,
	}, 0, 2, []model.DownloadRunItemView{
		{ID: 1, ExpectedBytes: 250 * mb},
		{ID: 2, ExpectedBytes: 250 * mb},
	})

	// 1. 瞬时速率 100 MB/s，剩余 400 MiB -> ETA = 4s
	w.speedMeter.Reset(base, 0)
	w.transferBytes.Store(100 * mb)
	w.writtenBytes.Store(100 * mb)
	tel := w.SampleTelemetry(base.Add(1 * time.Second))
	if tel.AssignedBytes != 500*mb {
		t.Fatalf("期望 assigned_bytes=%d，实际=%d", 500*mb, tel.AssignedBytes)
	}
	if tel.ETASeconds != 4 {
		t.Fatalf("期望瞬时速率 ETA=4s，实际=%d", tel.ETASeconds)
	}

	// 2. Enqueue 新改派条目应同步累加 assignedBytes
	w.Enqueue(model.DownloadRunItemView{ID: 3, ExpectedBytes: 200 * mb})
	if got := w.assignedBytes.Load(); got != 700*mb {
		t.Fatalf("Enqueue 后期望 assignedBytes=%d，实际=%d", 700*mb, got)
	}

	// 3. DecrementAssigned 应同步扣减 assignedBytes
	w.DecrementAssigned(1, 200*mb)
	if got := w.assignedBytes.Load(); got != 500*mb {
		t.Fatalf("DecrementAssigned 后期望 assignedBytes=%d，实际=%d", 500*mb, got)
	}

	// 4. DrainPendingItems 应同步扣减被切走条目的 assignedBytes（总计 250+250+200=700MiB，钳制到 0）
	drained := w.DrainPendingItems()
	if len(drained) != 3 {
		t.Fatalf("期望取出 3 条待处理项，实际=%d", len(drained))
	}
	if got := w.assignedBytes.Load(); got != 0 {
		t.Fatalf("DrainPendingItems 后期望 assignedBytes=0，实际=%d", got)
	}
}
