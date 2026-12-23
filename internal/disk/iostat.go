package disk

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"minio-downloader/internal/model"
)

// BlockStatSnapshot 对应 Linux /sys/block/<dev>/stat 的核心计数器快照。
type BlockStatSnapshot struct {
	ReadsCompleted  uint64 // field[0]
	SectorsRead     uint64 // field[2]（每扇区 512 字节）
	ReadTicksMs     uint64 // field[3]
	WritesCompleted uint64 // field[4]
	SectorsWritten  uint64 // field[6]（每扇区 512 字节）
	WriteTicksMs    uint64 // field[7]
	InFlight        int64  // field[8] 当前进行中的 IO 队列深度
	IOTicksMs       uint64 // field[9] 磁盘忙于处理 IO 的累计毫秒数
}

// ParseSysfsBlockStat 解析 Linux sysfs block/stat 单行文本（标准 11+ 字段）。
func ParseSysfsBlockStat(raw string) (BlockStatSnapshot, error) {
	fields := strings.Fields(raw)
	if len(fields) < 11 {
		return BlockStatSnapshot{}, fmt.Errorf("sysfs stat 字段数不足: %d", len(fields))
	}
	parseU64 := func(idx int) (uint64, error) {
		return strconv.ParseUint(fields[idx], 10, 64)
	}
	var snap BlockStatSnapshot
	var err error
	if snap.ReadsCompleted, err = parseU64(0); err != nil {
		return BlockStatSnapshot{}, err
	}
	if snap.SectorsRead, err = parseU64(2); err != nil {
		return BlockStatSnapshot{}, err
	}
	if snap.ReadTicksMs, err = parseU64(3); err != nil {
		return BlockStatSnapshot{}, err
	}
	if snap.WritesCompleted, err = parseU64(4); err != nil {
		return BlockStatSnapshot{}, err
	}
	if snap.SectorsWritten, err = parseU64(6); err != nil {
		return BlockStatSnapshot{}, err
	}
	if snap.WriteTicksMs, err = parseU64(7); err != nil {
		return BlockStatSnapshot{}, err
	}
	inFlight, err := strconv.ParseInt(fields[8], 10, 64)
	if err != nil {
		return BlockStatSnapshot{}, err
	}
	if inFlight < 0 {
		inFlight = 0
	}
	snap.InFlight = inFlight
	if snap.IOTicksMs, err = parseU64(9); err != nil {
		return BlockStatSnapshot{}, err
	}
	return snap, nil
}

// ComputeDiskIOStats 根据相邻两次块设备计数器快照计算与 iostat -xm 对齐的实时 IO 指标。
func ComputeDiskIOStats(deviceName string, prev, cur BlockStatSnapshot, elapsed time.Duration) model.DiskIOStats {
	out := model.DiskIOStats{
		Supported:  true,
		DeviceName: deviceName,
		InFlight:   cur.InFlight,
	}
	elapsedMs := float64(elapsed) / float64(time.Millisecond)
	if elapsedMs <= 0 {
		return out
	}
	elapsedSec := elapsedMs / 1000.0

	if cur.IOTicksMs >= prev.IOTicksMs {
		util := float64(cur.IOTicksMs-prev.IOTicksMs) / elapsedMs * 100.0
		if util < 0 {
			util = 0
		} else if util > 100 {
			util = 100
		}
		out.UtilPct = math.Round(util*10) / 10
	}
	if cur.SectorsWritten >= prev.SectorsWritten {
		writeBytes := float64(cur.SectorsWritten-prev.SectorsWritten) * 512.0
		out.WriteMBps = math.Round((writeBytes/elapsedSec/(1024*1024))*10) / 10
	}
	if cur.SectorsRead >= prev.SectorsRead {
		readBytes := float64(cur.SectorsRead-prev.SectorsRead) * 512.0
		out.ReadMBps = math.Round((readBytes/elapsedSec/(1024*1024))*10) / 10
	}
	if cur.WritesCompleted > prev.WritesCompleted && cur.WriteTicksMs >= prev.WriteTicksMs {
		await := float64(cur.WriteTicksMs-prev.WriteTicksMs) / float64(cur.WritesCompleted-prev.WritesCompleted)
		out.WriteAwaitMs = math.Round(await*10) / 10
	}
	return out
}

type ioMonitorEntry struct {
	deviceName string
	snap       BlockStatSnapshot
	sampledAt  time.Time
}

// IOMonitor 为多个磁盘或调用方独立维护上一次采样快照，实现零阻塞实时增量 IO 计算。
type IOMonitor struct {
	mu   sync.Mutex
	last map[string]ioMonitorEntry
}

// NewIOMonitor 创建跨平台块设备实时 IO 采样器。
func NewIOMonitor() *IOMonitor {
	return &IOMonitor{
		last: make(map[string]ioMonitorEntry),
	}
}

// Sample 采样指定挂载点所属物理块设备的实时 IO（key 用于区分不同轮询源避免互相抢占增量窗口）。
func (m *IOMonitor) Sample(key, mountPoint string, now time.Time) *model.DiskIOStats {
	if m == nil || mountPoint == "" {
		return nil
	}
	devName, cur, ok := readMountBlockStat(mountPoint)
	if !ok {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}

	m.mu.Lock()
	prev, hasPrev := m.last[key]
	m.last[key] = ioMonitorEntry{
		deviceName: devName,
		snap:       cur,
		sampledAt:  now,
	}
	m.mu.Unlock()

	if !hasPrev || prev.deviceName != devName || !now.After(prev.sampledAt) {
		return &model.DiskIOStats{
			Supported:  true,
			DeviceName: devName,
			InFlight:   cur.InFlight,
		}
	}
	stats := ComputeDiskIOStats(devName, prev.snap, cur, now.Sub(prev.sampledAt))
	return &stats
}
