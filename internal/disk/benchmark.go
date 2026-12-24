package disk

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unsafe"

	"minio-downloader/internal/model"
)

const (
	benchChunkBytes = 4 * 1024 * 1024 // 4 MiB 顺序大块（4 KiB 整数倍，满足直写对齐）
	benchAlignBytes = 4096
)

// allocAlignedBenchmarkBuf 分配 4 KiB 内存对齐的不可压缩伪随机测速缓冲区，
// 既满足 Linux O_DIRECT / Windows FILE_FLAG_NO_BUFFERING 的对齐硬性要求，
// 也避免固定重复模式被主控或文件系统透明压缩导致测速虚高。
func allocAlignedBenchmarkBuf(size int) []byte {
	raw := make([]byte, size+benchAlignBytes)
	baseAddr := uintptr(unsafe.Pointer(&raw[0]))
	offset := int((benchAlignBytes - (baseAddr % benchAlignBytes)) % benchAlignBytes)
	buf := raw[offset : offset+size]

	// xorshift64 填充不可压缩伪随机字节（4 MiB 耗时约 1~2ms）
	var state uint64 = 0x9e3779b97f4a7c15
	for i := 0; i+8 <= len(buf); i += 8 {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		binary.LittleEndian.PutUint64(buf[i:i+8], state)
	}
	return buf
}

func normalizeBenchmarkSizeMB(sizeMB int) int {
	if sizeMB <= 0 {
		return 1024
	}
	if sizeMB < 64 {
		return 64
	}
	if sizeMB > 4096 {
		return 4096
	}
	// 对齐到 4 MB 整数倍，保证与 4 MiB 块大小及直写块大小完全对齐
	if rem := sizeMB % 4; rem != 0 {
		sizeMB += 4 - rem
	}
	return sizeMB
}

type preparedBenchDisk struct {
	view       model.RegisteredDiskView
	stagingDir string
	benchPath  string
	file       *os.File
	directIO   bool
	totalBytes int64
	prepErr    error
}

func (p *preparedBenchDisk) cleanup() {
	if p == nil {
		return
	}
	if p.file != nil {
		_ = p.file.Close()
		p.file = nil
	}
	if p.benchPath != "" {
		_ = os.Remove(ToOSSafePath(p.benchPath))
		p.benchPath = ""
	}
	// 若测速前盘内尚未产生业务数据，顺手清理空 .staging 与空数据子目录（os.Remove 仅删除空目录，不会影响已有数据）
	if p.stagingDir != "" {
		_ = os.Remove(ToOSSafePath(p.stagingDir))
		p.stagingDir = ""
	}
	if p.view.DataRoot != "" {
		_ = os.Remove(ToOSSafePath(p.view.DataRoot))
	}
}

func (m *Manager) prepareDiskBenchmark(view model.RegisteredDiskView, sizeMB int) *preparedBenchDisk {
	totalBytes := int64(sizeMB) * 1024 * 1024
	p := &preparedBenchDisk{
		view:       view,
		totalBytes: totalBytes,
	}
	if !view.Online {
		p.prepErr = fmt.Errorf("磁盘离线或不可写: %s", view.OfflineReason)
		return p
	}
	if view.FreeBytes < totalBytes+128*1024*1024 {
		p.prepErr = fmt.Errorf("磁盘剩余空间不足以执行 %dMB 测速", sizeMB)
		return p
	}
	stagingDir := filepath.Join(view.DataRoot, ".staging")
	if err := os.MkdirAll(ToOSSafePath(stagingDir), 0o755); err != nil {
		p.prepErr = fmt.Errorf("创建测速目录失败: %w", err)
		return p
	}
	p.stagingDir = stagingDir
	benchPath := filepath.Join(stagingDir, fmt.Sprintf("_bench_%d_%s.tmp", time.Now().UnixNano(), SanitizePathSegment(view.DiskUUID, 16)))
	f, directIO, err := openBenchmarkFile(benchPath, totalBytes)
	if err != nil {
		_ = os.Remove(ToOSSafePath(benchPath))
		p.prepErr = fmt.Errorf("创建测速文件失败: %w", err)
		return p
	}
	p.benchPath = benchPath
	p.file = f
	p.directIO = directIO
	return p
}

// runPreparedBenchmark 执行实际写入并计算整体落盘速率与剔除前 20% 缓存预热后的稳态落盘速率。
func runPreparedBenchmark(ctx context.Context, p *preparedBenchDisk, chunk []byte) (model.DiskBenchmarkResult, error) {
	defer p.cleanup()

	if p.prepErr != nil {
		return model.DiskBenchmarkResult{
			DiskUUID:   p.view.DiskUUID,
			Label:      p.view.Label,
			MountPoint: p.view.MountPoint,
			MediaType:  p.view.MediaType,
			Error:      p.prepErr.Error(),
		}, p.prepErr
	}

	var wb *FileWriteback
	if !p.directIO {
		wb = NewFileWriteback(p.file, DefaultWritebackWindowBytes)
		defer wb.Close()
	}

	// 前 20% 作为盘内 DRAM/SLC 缓存预热期，后 80% 计入稳态持续落盘速率
	warmupBytes := p.totalBytes / 5
	if warmupBytes < benchChunkBytes {
		warmupBytes = benchChunkBytes
	}
	var steadyStart time.Time
	var steadyStartBytes int64

	start := time.Now()
	var written int64
	for written < p.totalBytes {
		if ctx.Err() != nil {
			return model.DiskBenchmarkResult{
				DiskUUID:   p.view.DiskUUID,
				Label:      p.view.Label,
				MountPoint: p.view.MountPoint,
				MediaType:  p.view.MediaType,
				Error:      ctx.Err().Error(),
			}, ctx.Err()
		}
		toWrite := int64(len(chunk))
		if rem := p.totalBytes - written; rem < toWrite {
			toWrite = rem
		}
		var n int
		var wErr error
		if wb != nil {
			n, wErr = wb.Write(chunk[:toWrite])
		} else {
			n, wErr = p.file.Write(chunk[:toWrite])
		}
		if wErr != nil {
			err := fmt.Errorf("顺序写测速失败: %w", wErr)
			return model.DiskBenchmarkResult{
				DiskUUID:   p.view.DiskUUID,
				Label:      p.view.Label,
				MountPoint: p.view.MountPoint,
				MediaType:  p.view.MediaType,
				Error:      err.Error(),
			}, err
		}
		written += int64(n)
		if steadyStart.IsZero() && written >= warmupBytes && written < p.totalBytes {
			steadyStart = time.Now()
			steadyStartBytes = written
		}
	}

	// 强制 Sync 确保控制器与磁盘板载写缓存全部落盘，避免短测速虚高
	if err := p.file.Sync(); err != nil {
		sErr := fmt.Errorf("测速 Sync 落盘失败: %w", err)
		return model.DiskBenchmarkResult{
			DiskUUID:   p.view.DiskUUID,
			Label:      p.view.Label,
			MountPoint: p.view.MountPoint,
			MediaType:  p.view.MediaType,
			Error:      sErr.Error(),
		}, sErr
	}
	if wb != nil {
		wb.Finish(true)
	}
	// 关闭文件但不把 os.Remove 删文件耗时计入写入速率
	_ = p.file.Close()
	p.file = nil

	now := time.Now()
	elapsed := now.Sub(start)
	if elapsed <= 0 {
		elapsed = time.Millisecond
	}
	speedMBps := math.Round((float64(written)/(1024.0*1024.0)/elapsed.Seconds())*100) / 100

	steadySpeedMBps := speedMBps
	if !steadyStart.IsZero() && written > steadyStartBytes {
		steadyElapsed := now.Sub(steadyStart)
		if steadyElapsed > 0 {
			steadySpeedMBps = math.Round((float64(written-steadyStartBytes)/(1024.0*1024.0)/steadyElapsed.Seconds())*100) / 100
		}
	}

	lowSpeedThreshold := 100.0
	if p.view.MediaType == MediaTypeHDD {
		lowSpeedThreshold = 50.0
	}
	warnMsg := ""
	usb2Warn := speedMBps < lowSpeedThreshold
	if usb2Warn {
		if p.view.MediaType == MediaTypeHDD {
			warnMsg = "实测机械盘顺序写低于 50 MB/s，疑似硬盘盒/线缆共享带宽瓶颈、SMR 缓外降速或存在后台 I/O 干扰"
		} else {
			warnMsg = "实测顺序写低于 100 MB/s，疑似误插 USB 2.0 接口或线缆协商降速，建议更换 USB3/Type-C 数据线"
		}
	}

	return model.DiskBenchmarkResult{
		DiskUUID:        p.view.DiskUUID,
		Label:           p.view.Label,
		MountPoint:      p.view.MountPoint,
		MediaType:       p.view.MediaType,
		BytesWritten:    written,
		ElapsedMs:       elapsed.Milliseconds(),
		SpeedMBps:       speedMBps,
		SteadySpeedMBps: steadySpeedMBps,
		DirectIO:        p.directIO,
		USB2Warning:     usb2Warn,
		WarningMessage:  warnMsg,
	}, nil
}

// BenchmarkDisk 对单块磁盘执行高精度顺序写测速（优先 O_DIRECT / NO_BUFFERING 绕过系统页缓存 + 稳态采样），测完自动清理。
func (m *Manager) BenchmarkDisk(ctx context.Context, diskUUID string, req model.DiskBenchmarkRequest) (model.DiskBenchmarkResult, error) {
	view, ok, err := m.GetRegisteredDiskView(ctx, diskUUID)
	if err != nil {
		return model.DiskBenchmarkResult{}, err
	}
	if !ok {
		return model.DiskBenchmarkResult{}, fmt.Errorf("磁盘不存在: %s", diskUUID)
	}
	sizeMB := normalizeBenchmarkSizeMB(req.SizeMB)
	prep := m.prepareDiskBenchmark(view, sizeMB)
	chunk := allocAlignedBenchmarkBuf(benchChunkBytes)

	res, err := runPreparedBenchmark(ctx, prep, chunk)
	if err != nil {
		return model.DiskBenchmarkResult{}, err
	}
	_ = m.store.UpdateDiskSpeed(ctx, diskUUID, res.SpeedMBps)
	return res, nil
}

// BenchmarkDisksConcurrent 对多块磁盘执行同步起跑并发顺序写测速，用于真实压测硬盘盒/桥接芯片/共享总线的聚合写带宽上限。
// 若 req.DiskUUIDs 为空，默认测速所有当前在线且已启用的已注册磁盘。
func (m *Manager) BenchmarkDisksConcurrent(ctx context.Context, req model.DiskBatchBenchmarkRequest) (model.DiskBatchBenchmarkResult, error) {
	sizeMB := normalizeBenchmarkSizeMB(req.SizeMB)
	allViews, err := m.ListRegisteredDisks(ctx)
	if err != nil {
		return model.DiskBatchBenchmarkResult{}, err
	}
	viewMap := make(map[string]model.RegisteredDiskView, len(allViews))
	for _, v := range allViews {
		viewMap[v.DiskUUID] = v
	}

	var targets []model.RegisteredDiskView
	if len(req.DiskUUIDs) == 0 {
		for _, v := range allViews {
			if v.Online && v.Enabled {
				targets = append(targets, v)
			}
		}
	} else {
		seen := make(map[string]struct{}, len(req.DiskUUIDs))
		for _, du := range req.DiskUUIDs {
			if _, dup := seen[du]; dup {
				continue
			}
			seen[du] = struct{}{}
			if v, ok := viewMap[du]; ok {
				targets = append(targets, v)
			} else {
				return model.DiskBatchBenchmarkResult{}, fmt.Errorf("磁盘不存在: %s", du)
			}
		}
	}
	if len(targets) == 0 {
		return model.DiskBatchBenchmarkResult{}, fmt.Errorf("没有可用于测速的在线磁盘")
	}

	// 只读共享同一份 4 MiB 对齐不可压缩随机缓冲，避免多盘测速时重复分配大块内存
	chunk := allocAlignedBenchmarkBuf(benchChunkBytes)

	// 1. 预先完成所有盘的建文件与预分配，再通过 startCh 屏障同时起跑，保证并发写窗口完全重叠
	preps := make([]*preparedBenchDisk, len(targets))
	var prepWG sync.WaitGroup
	for i, tv := range targets {
		i, tv := i, tv
		prepWG.Add(1)
		go func() {
			defer prepWG.Done()
			preps[i] = m.prepareDiskBenchmark(tv, sizeMB)
		}()
	}
	prepWG.Wait()

	results := make([]model.DiskBenchmarkResult, len(targets))
	startCh := make(chan struct{})
	var runWG sync.WaitGroup
	for i, prep := range preps {
		i, prep := i, prep
		runWG.Add(1)
		go func() {
			defer runWG.Done()
			<-startCh
			res, _ := runPreparedBenchmark(ctx, prep, chunk)
			results[i] = res
		}()
	}

	wallStart := time.Now()
	close(startCh)
	runWG.Wait()
	wallElapsed := time.Since(wallStart)
	if wallElapsed <= 0 {
		wallElapsed = time.Millisecond
	}

	var totalBytes int64
	var sumSpeed float64
	successCount := 0
	allHDD := true
	for _, r := range results {
		if r.Error == "" {
			successCount++
			totalBytes += r.BytesWritten
			sumSpeed += r.SpeedMBps
			if r.MediaType != MediaTypeHDD {
				allHDD = false
			}
		}
	}

	// 仅单盘测速时更新台账的单盘基准速率，避免多盘挤同一硬盘盒的降速结果覆盖单盘真实上限
	if len(targets) == 1 && successCount == 1 {
		_ = m.store.UpdateDiskSpeed(ctx, results[0].DiskUUID, results[0].SpeedMBps)
	}

	aggSpeed := 0.0
	if totalBytes > 0 {
		aggSpeed = math.Round((float64(totalBytes)/(1024.0*1024.0)/wallElapsed.Seconds())*100) / 100
	}
	sumSpeed = math.Round(sumSpeed*100) / 100

	bottleneckWarn := false
	summaryMsg := ""
	switch {
	case successCount == 0:
		bottleneckWarn = true
		summaryMsg = "所有目标磁盘测速均失败，请检查磁盘在线状态与剩余空间"
	case len(targets) == 1:
		r := results[0]
		if r.USB2Warning {
			bottleneckWarn = true
			summaryMsg = r.WarningMessage
		} else {
			summaryMsg = fmt.Sprintf("%s 单盘实测 %.1f MB/s（稳态 %.1f MB/s）", r.Label, r.SpeedMBps, r.SteadySpeedMBps)
		}
	default:
		avgPerDisk := aggSpeed / float64(successCount)
		if avgPerDisk < 50.0 || (allHDD && successCount >= 3 && aggSpeed < 180.0) {
			bottleneckWarn = true
			summaryMsg = fmt.Sprintf(
				"并发 %d 盘聚合总速率 %.1f MB/s（平均 %.1f MB/s/盘），显著低于多盘独立上限，疑似硬盘盒桥接芯片或单根数据线共享带宽瓶颈",
				successCount, aggSpeed, avgPerDisk,
			)
		} else {
			summaryMsg = fmt.Sprintf(
				"并发 %d 盘聚合总速率 %.1f MB/s（平均 %.1f MB/s/盘），多盘并行写入通畅",
				successCount, aggSpeed, avgPerDisk,
			)
		}
	}

	return model.DiskBatchBenchmarkResult{
		DiskCount:          len(targets),
		SuccessCount:       successCount,
		TotalBytes:         totalBytes,
		WallElapsedMs:      wallElapsed.Milliseconds(),
		AggregateSpeedMBps: aggSpeed,
		SumSpeedMBps:       sumSpeed,
		BottleneckWarning:  bottleneckWarn,
		SummaryMessage:     summaryMsg,
		Results:            results,
	}, nil
}
