package downloader

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

type slowChunkReader struct {
	data  []byte
	pos   int
	step  int
	delay time.Duration
}

func (r *slowChunkReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	if r.delay > 0 {
		time.Sleep(r.delay)
	}
	n := len(p)
	if r.step > 0 && n > r.step {
		n = r.step
	}
	rem := len(r.data) - r.pos
	if n > rem {
		n = rem
	}
	copy(p[:n], r.data[r.pos:r.pos+n])
	r.pos += n
	return n, nil
}

type failingReader struct {
	prefix []byte
	pos    int
	err    error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if r.pos < len(r.prefix) {
		n := copy(p, r.prefix[r.pos:])
		r.pos += n
		return n, nil
	}
	return 0, r.err
}

func makeDeterministicBytes(size int, seed byte) ([]byte, string) {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*37 + int(seed)*13) & 0xFF)
	}
	sum := md5.Sum(buf)
	return buf, hex.EncodeToString(sum[:])
}

func TestSerialDiskWriterAllSizesAndMD5(t *testing.T) {
	// 使用小尺寸 Slab（64 KiB）加速单测同时完整覆盖 0 字节、小文件(<1 Slab)、中等文件(1~4 Slab)、超大流式文件(>4 Slab)
	pool := newDiskMemPoolWithParams(64*1024, 16, 256*1024)
	sw := NewSerialDiskWriter(pool)
	defer sw.Close()

	dir := t.TempDir()
	var dirCache sync.Map
	tuning := model.DownloadTuningConfig{
		EnableFileFsync:    false,
		SerialFlushChunkMB: 1, // 在 64KiB slab 下受 N/(M+1) 约束自动计算突发块
	}

	cases := []struct {
		name string
		size int
		seed byte
	}{
		{name: "empty.bin", size: 0, seed: 1},
		{name: "small.json", size: 17 * 1024, seed: 2},
		{name: "medium.mp4", size: 150 * 1024, seed: 3},
		{name: "large.mcap", size: 620 * 1024, seed: 4},
	}

	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	var totalReported atomic.Int64

	for _, tc := range cases {
		tc := tc
		wg.Add(1)
		go func() {
			defer wg.Done()
			payload, etag := makeDeterministicBytes(tc.size, tc.seed)
			dst := filepath.Join(dir, "sub", tc.name)
			written, err := sw.WriteFromReader(
				context.Background(),
				bytes.NewReader(payload),
				tc.name,
				int64(len(payload)),
				etag,
				dst,
				&dirCache,
				func(delta int64) { totalReported.Add(delta) },
				tuning,
				4,
			)
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("%s 写入失败: %w", tc.name, err)
				}
				errMu.Unlock()
				return
			}
			if written != int64(tc.size) {
				errMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("%s 返回字节数期望 %d，实际 %d", tc.name, tc.size, written)
				}
				errMu.Unlock()
				return
			}
			got, rErr := os.ReadFile(dst)
			if rErr != nil || !bytes.Equal(got, payload) {
				errMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("%s 落盘内容不一致: err=%v len=%d", tc.name, rErr, len(got))
				}
				errMu.Unlock()
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		t.Fatal(firstErr)
	}
	expectedTotal := int64(0 + 17*1024 + 150*1024 + 620*1024)
	if totalReported.Load() != expectedTotal {
		t.Fatalf("OnBytes 累计上报期望 %d，实际 %d", expectedTotal, totalReported.Load())
	}
	if used := pool.UsedBytes(); used != 0 {
		t.Fatalf("全部完成后缓冲池应完全释放，实际残留 %d 字节", used)
	}
}

func TestSerialDiskWriterMD5MismatchAndAbortZeroLeak(t *testing.T) {
	pool := newDiskMemPoolWithParams(64*1024, 8, 128*1024)
	sw := NewSerialDiskWriter(pool)
	defer sw.Close()

	dir := t.TempDir()
	tuning := model.DownloadTuningConfig{SerialFlushChunkMB: 16}

	// 1. 中等文件 MD5 错误：在内存中拦截，根本不应在磁盘创建文件
	medData, _ := makeDeterministicBytes(100*1024, 9)
	medDst := filepath.Join(dir, "bad_med.bin")
	_, err := sw.WriteFromReader(
		context.Background(),
		bytes.NewReader(medData),
		"bad_med.bin",
		int64(len(medData)),
		"00000000000000000000000000000000",
		medDst,
		nil,
		nil,
		tuning,
		2,
	)
	if err == nil {
		t.Fatalf("中等文件 MD5 不匹配应返回错误")
	}
	if _, statErr := os.Stat(medDst); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("中等文件内存预检失败不应落盘创建文件")
	}

	// 2. 超大流式文件中途断流：Abort 应关闭句柄并删除半成品文件
	largeDst := filepath.Join(dir, "aborted_large.mcap")
	prefix, _ := makeDeterministicBytes(160*1024, 7)
	_, err = sw.WriteFromReader(
		context.Background(),
		&failingReader{prefix: prefix, err: errors.New("mock stream reset")},
		"aborted_large.mcap",
		400*1024,
		"",
		largeDst,
		nil,
		nil,
		tuning,
		4,
	)
	if err == nil {
		t.Fatalf("流式读取中断应返回错误")
	}
	if _, statErr := os.Stat(largeDst); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("流式中断后半成品文件应被 Abort 清理，statErr=%v", statErr)
	}

	if used := pool.UsedBytes(); used != 0 {
		t.Fatalf("异常路径结束后缓冲池存在内存泄漏: %d 字节", used)
	}
}

func TestSerialDiskWriterTightBudgetNoDeadlockAndCancelUnblocks(t *testing.T) {
	// 极端紧内存测试：仅 6 个 64KiB Slab，8 个并发大流同时写 384KiB 文件（总需求远超总 Slab）
	pool := newDiskMemPoolWithParams(64*1024, 6, 128*1024)
	sw := NewSerialDiskWriter(pool)
	defer sw.Close()

	dir := t.TempDir()
	tuning := model.DownloadTuningConfig{SerialFlushChunkMB: 32}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	const workers = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, etag := makeDeterministicBytes(384*1024, byte(i+1))
			dst := filepath.Join(dir, fmt.Sprintf("tight_%d.mcap", i))
			reader := &slowChunkReader{data: data, step: 32 * 1024, delay: 1 * time.Millisecond}
			_, err := sw.WriteFromReader(ctx, reader, dst, int64(len(data)), etag, dst, nil, nil, tuning, workers)
			if err != nil {
				errCh <- err
				return
			}
			got, rErr := os.ReadFile(dst)
			if rErr != nil || !bytes.Equal(got, data) {
				errCh <- fmt.Errorf("tight_%d 校验失败: err=%v", i, rErr)
			}
		}()
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("紧内存高并发防死锁压测失败: %v", err)
	}
	if used := pool.UsedBytes(); used != 0 {
		t.Fatalf("紧内存压测后应零残留，实际=%d", used)
	}

	// 验证 ctx 取消时正在等待 Slab 的协程能立即唤醒且无泄漏
	held := make([][]byte, 0, 6)
	for i := 0; i < 6; i++ {
		s, err := pool.AcquireSlab(context.Background())
		if err != nil {
			t.Fatalf("预占 Slab 失败: %v", err)
		}
		held = append(held, s)
	}
	cancelCtx, doCancel := context.WithCancel(context.Background())
	unblocked := make(chan error, 1)
	go func() {
		_, err := pool.AcquireSlab(cancelCtx)
		unblocked <- err
	}()
	time.Sleep(20 * time.Millisecond)
	doCancel()
	select {
	case err := <-unblocked:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("期望 context.Canceled，实际=%v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("取消 ctx 后等待 Slab 的协程未及时解除阻塞")
	}
	pool.ReleaseSlabs(held)
	if pool.UsedBytes() != 0 {
		t.Fatalf("归还后期望 UsedBytes=0，实际=%d", pool.UsedBytes())
	}
}

func TestSerialDiskWriterMediumFileFallbackNoDeadlock(t *testing.T) {
	// 仅 4 个 64KiB Slab，8 个并发中等文件（每个 160KiB = 3 Slab，且 <= flushBytes=256KiB）同时写入，
	// 验证中等文件遇到池空+写协程空闲时能无缝降级为流式早刷，零死锁、零内存泄漏且内容与 MD5 完全一致。
	pool := newDiskMemPoolWithParams(64*1024, 4, 128*1024)
	sw := NewSerialDiskWriter(pool)
	defer sw.Close()

	dir := t.TempDir()
	tuning := model.DownloadTuningConfig{SerialFlushChunkMB: 32}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	const workers = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, etag := makeDeterministicBytes(160*1024, byte(i+21))
			dst := filepath.Join(dir, fmt.Sprintf("med_tight_%d.mp4", i))
			reader := &slowChunkReader{data: data, step: 32 * 1024, delay: 1 * time.Millisecond}
			// activeLargeConc=1 使 flushSlabs=2 (128KiB) 或手动传 1，确保进入 writeMediumWholeFile 路径触发降级
			_, err := sw.WriteFromReader(ctx, reader, dst, int64(len(data)), etag, dst, nil, nil, tuning, 1)
			if err != nil {
				errCh <- err
				return
			}
			got, rErr := os.ReadFile(dst)
			if rErr != nil || !bytes.Equal(got, data) {
				errCh <- fmt.Errorf("med_tight_%d 内容校验失败: err=%v", i, rErr)
			}
		}()
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("中等文件紧内存降级防死锁失败: %v", err)
	}
	if used := pool.UsedBytes(); used != 0 {
		t.Fatalf("中等文件紧内存压测后应零残留，实际=%d", used)
	}
}

func TestDiskWorkerSerialWriteAutoModeAndTelemetry(t *testing.T) {
	ar := &activeRun{runID: "run_serial_mode", workerOrder: []string{"d1", "d2"}}
	ar.workerCount.Store(2)
	w := NewDiskWorker(ar, model.DownloadRunDisk{
		DiskUUID:     "d1",
		Label:        "HDD-1",
		MountPoint:   t.TempDir(),
		DataRoot:     t.TempDir(),
		RuntimeState: model.DiskStateOnline,
	}, 0, 4, nil)
	defer w.stopSerialWriter()

	// 1. 模拟机械盘：auto 模式应启用串行写
	w.mu.Lock()
	w.mediaType = disk.MediaTypeHDD
	w.mu.Unlock()

	tAuto := model.DownloadTuningConfig{SerialWriteMode: model.SerialWriteModeAuto, DiskMemBufferMB: 256, SerialFlushChunkMB: 32}
	if !w.shouldUseSerialWrite(tAuto) {
		t.Fatalf("HDD 在 auto 模式下应启用串行写")
	}
	sw := w.acquireSerialWriter(tAuto)
	if sw == nil {
		t.Fatalf("HDD acquireSerialWriter 不应返回 nil")
	}
	tel := w.SampleTelemetry(time.Now())
	if !tel.SerialWriteActive || tel.BufferCapBytes <= 0 || tel.MediaType != disk.MediaTypeHDD {
		t.Fatalf("遥测未上报串行写与缓冲容量: %+v", tel)
	}

	// 2. 切换为 SSD：auto 应关闭，on 应强制开启，off 应关闭
	w.stopSerialWriter()
	w.mu.Lock()
	w.mediaType = disk.MediaTypeSSD
	w.mu.Unlock()
	if w.shouldUseSerialWrite(tAuto) {
		t.Fatalf("SSD 在 auto 模式下不应启用串行写")
	}
	if !w.shouldUseSerialWrite(model.DownloadTuningConfig{SerialWriteMode: model.SerialWriteModeOn}) {
		t.Fatalf("on 模式下 SSD 也应强制启用串行写")
	}
	if w.shouldUseSerialWrite(model.DownloadTuningConfig{SerialWriteMode: model.SerialWriteModeOff}) {
		t.Fatalf("off 模式应关闭串行写")
	}
}

func TestSerialAffinityGroupAndStickyEpisodeScheduling(t *testing.T) {
	// 验证 .staging/<run>/<episode>/ 多层级子目录统一收敛到同一 Episode 亲和组
	g1 := serialAffinityGroup("/mnt/temdata5/银河2.2/.staging/run_1/ep_A_10/2026.SYNC.mcap")
	g2 := serialAffinityGroup("/mnt/temdata5/银河2.2/.staging/run_1/ep_A_10/camera/depth/head.mkv")
	g3 := serialAffinityGroup("/mnt/temdata5/银河2.2/.staging/run_1/ep_B_11/2026.SYNC.mcap")
	if g1 == "" || g1 != g2 {
		t.Fatalf("同一 Episode 多级文件路径应共享同一亲和组: g1=%q g2=%q", g1, g2)
	}
	if g1 == g3 {
		t.Fatalf("不同 Episode 路径不应共享亲和组: g1=%q g3=%q", g1, g3)
	}

	// 验证交错入队下按“同文件连续块 -> 同 Episode 中小文件 -> 下一 Episode”粘性出队
	sw := &SerialDiskWriter{
		pool: newDiskMemPoolWithParams(64*1024, 32, 512*1024),
	}
	epAPath := "/data/.staging/run_1/ep_A/"
	epBPath := "/data/.staging/run_1/ep_B/"

	sw.readyJobs = []serialWriteJob{
		{kind: serialJobWriteChunk, fileID: 1, dstFile: epAPath + "a.mcap"},
		{kind: serialJobWriteChunk, fileID: 2, dstFile: epBPath + "b.mcap"},
		{kind: serialJobWholeFile, dstFile: epBPath + "b_cam.mp4", slabs: make([][]byte, 1)},
		{kind: serialJobWriteChunk, fileID: 1, dstFile: epAPath + "a.mcap"},
		{kind: serialJobWholeFile, dstFile: epAPath + "a_cam.mp4", slabs: make([][]byte, 1)},
		{kind: serialJobCommitFile, fileID: 1, dstFile: epAPath + "a.mcap"},
		{kind: serialJobCommitFile, fileID: 2, dstFile: epBPath + "b.mcap"},
	}
	sw.readySmall = []serialWriteJob{
		{kind: serialJobWholeFile, dstFile: epBPath + "b_meta.json"},
		{kind: serialJobWholeFile, dstFile: epAPath + "a_meta.json"},
	}

	var pickedOrder []string
	for len(sw.readyJobs) > 0 || len(sw.readySmall) > 0 {
		job, ok := sw.popNextAffineJob()
		if !ok {
			t.Fatalf("popNextAffineJob 异常返回空")
		}
		sw.updateStickyStateBeforeExec(&job)
		pickedOrder = append(pickedOrder, filepath.Base(job.dstFile))
		if job.kind != serialJobWriteChunk && sw.stickyGroup != "" {
			for {
				idx := findFirstJobByGroup(sw.readySmall, sw.stickyGroup)
				if idx < 0 {
					break
				}
				var sj serialWriteJob
				sj, sw.readySmall = popSerialJobAt(sw.readySmall, idx)
				pickedOrder = append(pickedOrder, filepath.Base(sj.dstFile))
			}
		}
	}

	// ep_A 的所有块与中小文件必须在切换到 ep_B 之前全部连续消费完毕
	want := []string{"a.mcap", "a.mcap", "a.mcap", "a_meta.json", "a_cam.mp4", "b.mcap", "b.mcap", "b_meta.json", "b_cam.mp4"}
	if len(pickedOrder) != len(want) {
		t.Fatalf("出队数量不符: got=%v want=%v", pickedOrder, want)
	}
	for i := range want {
		if pickedOrder[i] != want[i] {
			t.Fatalf("粘性调度顺序不符 idx=%d: got=%v want=%v", i, pickedOrder, want)
		}
	}
}

func TestReleaseSerialWriterIfIdleAndActiveBufferDiskCount(t *testing.T) {
	ar := &activeRun{
		runID:   "run_buf_count",
		workers: make(map[string]*DiskWorker),
	}
	newStub := func(uuid, state string) *DiskWorker {
		w := NewDiskWorker(ar, model.DownloadRunDisk{
			DiskUUID:     uuid,
			Label:        uuid,
			MountPoint:   t.TempDir(),
			DataRoot:     t.TempDir(),
			RuntimeState: state,
		}, 0, 4, nil)
		w.mu.Lock()
		w.mediaType = disk.MediaTypeHDD
		w.mu.Unlock()
		ar.workers[uuid] = w
		return w
	}

	wActive := newStub("d_active", model.DiskStateOnline)
	wActive.mu.Lock()
	wActive.queue = append(wActive.queue, model.DownloadRunItemView{ID: 1})
	wActive.mu.Unlock()

	wIdle := newStub("d_idle", model.DiskStateOnline)
	wOffline := newStub("d_off", model.DiskStateOffline)
	wFull := newStub("d_full", model.DiskStateFull)
	_ = wOffline
	_ = wFull

	tuning := model.DownloadTuningConfig{
		SerialWriteMode:    model.SerialWriteModeAuto,
		DiskMemBufferMB:    256,
		SerialFlushChunkMB: 32,
	}

	// 仅活跃盘与当前申请盘计入分母，OFFLINE/FULL/空闲无任务盘不稀释配额
	if got := ar.activeBufferDiskCount("d_active"); got != 1 {
		t.Fatalf("期望仅计入 1 块活跃盘，实际=%d", got)
	}
	if got := ar.activeBufferDiskCount("d_idle"); got != 2 {
		t.Fatalf("d_idle 申请缓冲时期望分母为 2，实际=%d", got)
	}

	// 空闲 ONLINE 盘获取缓冲后无任务时必须自动释放，且可按需再次重建
	if sw := wIdle.acquireSerialWriter(tuning); sw == nil {
		t.Fatalf("wIdle acquireSerialWriter 不应返回 nil")
	}
	if !wIdle.releaseSerialWriterIfIdle() {
		t.Fatalf("空闲无任务盘应释放 serialWriter")
	}
	telAfter := wIdle.SampleTelemetry(time.Now())
	if telAfter.SerialWriteActive || telAfter.BufferCapBytes != 0 {
		t.Fatalf("释放后遥测应清空缓冲状态: %+v", telAfter)
	}
	if sw := wIdle.acquireSerialWriter(tuning); sw == nil {
		t.Fatalf("释放后再次申请应能按需重建 serialWriter")
	}
	defer wIdle.stopSerialWriter()

	// 有队列的活跃盘绝不能误释放正在使用的 serialWriter
	if sw := wActive.acquireSerialWriter(tuning); sw == nil {
		t.Fatalf("wActive acquireSerialWriter 不应返回 nil")
	}
	defer wActive.stopSerialWriter()
	if wActive.releaseSerialWriterIfIdle() {
		t.Fatalf("仍有待下队列的活跃盘不应释放 serialWriter")
	}
}
