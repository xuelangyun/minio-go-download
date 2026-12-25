package downloader

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

const (
	// serialSlabSize 大文件固定内存块大小（4 MiB），兼顾零 GC 复用与细粒度内存回收。
	serialSlabSize = 4 * 1024 * 1024
	// defaultSerialMaxInFlightChunks 单个超大文件最多允许在写队列中预读的块数，防止单条快流吃光整盘 Slab。
	defaultSerialMaxInFlightChunks = 4
	// maxStickyFileChunks 单个超大流式文件单次连续粘性写块上限（32 块 × 64MiB ≈ 2GiB），兼顾常规大文件零切分与超大单文件防饥饿。
	maxStickyFileChunks = 32
	// maxSmallBurstPerSweep 单次同目录收尾或泄压连续刷写小文件上限，聚合同一 XFS AG 元数据写入。
	maxSmallBurstPerSweep = 24
	// maxLargeBeforeSmallSweep 连续执行多少个大中块写任务后主动穿插刷一次就绪小文件，避免小文件长期排队。
	maxLargeBeforeSmallSweep = 16
	// minSmallBudgetBytes 小文件独立字节配额下限（32 MiB）。
	minSmallBudgetBytes int64 = 32 * 1024 * 1024
	// maxSmallBudgetBytes 小文件独立字节配额上限（128 MiB）。
	maxSmallBudgetBytes int64 = 128 * 1024 * 1024
	// minDiskBufferBytes 单盘有界缓冲最小容量（128 MiB）。
	minDiskBufferBytes int64 = 128 * 1024 * 1024
	// maxDiskBufferBytes 单盘有界缓冲最大容量（4096 MiB）。
	maxDiskBufferBytes int64 = 4096 * 1024 * 1024
)

// clampDiskBufferBytes 按用户配置与系统总内存 40% 安全红线计算单盘实际内存缓冲上限。
func clampDiskBufferBytes(configuredMB int, diskCount int) int64 {
	if configuredMB <= 0 {
		configuredMB = 1024
	}
	want := int64(configuredMB) * 1024 * 1024
	if want < minDiskBufferBytes {
		want = minDiskBufferBytes
	} else if want > maxDiskBufferBytes {
		want = maxDiskBufferBytes
	}

	if diskCount < 1 {
		diskCount = 1
	}
	if totalRAM := totalSystemMemoryBytes(); totalRAM > 0 {
		maxAllDisks := (totalRAM * 40) / 100
		maxPerDisk := maxAllDisks / int64(diskCount)
		if maxPerDisk < minDiskBufferBytes {
			maxPerDisk = minDiskBufferBytes
		}
		if want > maxPerDisk {
			want = maxPerDisk
		}
	}
	return want
}

// byteBudget 支持 context 取消的精确字节配额信号量，用于小文件独立内存背压。
type byteBudget struct {
	mu       sync.Mutex
	limit    int64
	used     int64
	notifyCh chan struct{}
	usedAtom atomic.Int64
}

func newByteBudget(limit int64) *byteBudget {
	if limit <= 0 {
		limit = minSmallBudgetBytes
	}
	return &byteBudget{
		limit:    limit,
		notifyCh: make(chan struct{}),
	}
}

func (b *byteBudget) Acquire(ctx context.Context, n int64) (int64, error) {
	if n <= 0 {
		return 0, nil
	}
	req := n
	if req > b.limit {
		req = b.limit
	}
	for {
		b.mu.Lock()
		if b.used+req <= b.limit || b.used == 0 {
			b.used += req
			b.usedAtom.Store(b.used)
			b.mu.Unlock()
			return req, nil
		}
		ch := b.notifyCh
		b.mu.Unlock()

		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-ch:
		}
	}
}

func (b *byteBudget) Release(n int64) {
	if n <= 0 {
		return
	}
	b.mu.Lock()
	b.used -= n
	if b.used < 0 {
		b.used = 0
	}
	b.usedAtom.Store(b.used)
	close(b.notifyCh)
	b.notifyCh = make(chan struct{})
	b.mu.Unlock()
}

func (b *byteBudget) Used() int64 {
	return b.usedAtom.Load()
}

func (b *byteBudget) Limit() int64 {
	return b.limit
}

// DiskMemPool 单盘双轨有界内存缓冲池：
// 1. 大块固定 4 MiB Slab 通道池（惰性按需分配 + 零 GC 复用 + context 可取消背压）；
// 2. 小文件独立字节配额，避免元数据/小文件占用整块 4 MiB Slab。
type DiskMemPool struct {
	slabSize      int
	totalSlabs    int
	slabTokens    chan struct{}
	freeSlabs     chan []byte
	usedSlabBytes atomic.Int64
	smallBudget   *byteBudget
}

// NewDiskMemPool 按总字节预算构造单盘有界缓冲池。
func NewDiskMemPool(totalBudgetBytes int64) *DiskMemPool {
	if totalBudgetBytes < minDiskBufferBytes {
		totalBudgetBytes = minDiskBufferBytes
	}
	smallBudget := totalBudgetBytes / 8
	if smallBudget < minSmallBudgetBytes {
		smallBudget = minSmallBudgetBytes
	} else if smallBudget > maxSmallBudgetBytes {
		smallBudget = maxSmallBudgetBytes
	}
	slabBudget := totalBudgetBytes - smallBudget
	totalSlabs := int(slabBudget / serialSlabSize)
	if totalSlabs < 4 {
		totalSlabs = 4
	}
	return newDiskMemPoolWithParams(serialSlabSize, totalSlabs, smallBudget)
}

func newDiskMemPoolWithParams(slabSize, totalSlabs int, smallBudgetBytes int64) *DiskMemPool {
	if slabSize <= 0 {
		slabSize = serialSlabSize
	}
	if totalSlabs < 1 {
		totalSlabs = 1
	}
	tokens := make(chan struct{}, totalSlabs)
	for i := 0; i < totalSlabs; i++ {
		tokens <- struct{}{}
	}
	return &DiskMemPool{
		slabSize:    slabSize,
		totalSlabs:  totalSlabs,
		slabTokens:  tokens,
		freeSlabs:   make(chan []byte, totalSlabs),
		smallBudget: newByteBudget(smallBudgetBytes),
	}
}

// SlabSize 返回单个大块 Slab 的字节容量。
func (p *DiskMemPool) SlabSize() int {
	return p.slabSize
}

// TotalSlabs 返回大块 Slab 总配额数。
func (p *DiskMemPool) TotalSlabs() int {
	return p.totalSlabs
}

// UsedBytes 返回当前已占用的缓冲总字节（大块 Slab + 小文件字节配额）。
func (p *DiskMemPool) UsedBytes() int64 {
	return p.usedSlabBytes.Load() + p.smallBudget.Used()
}

// CapBytes 返回当前缓冲池总容量上限字节数。
func (p *DiskMemPool) CapBytes() int64 {
	return int64(p.totalSlabs)*int64(p.slabSize) + p.smallBudget.Limit()
}

// AcquireSlab 阻塞申请 1 个固定大小 Slab（池满时自动背压上游，ctx 取消立即返回）。
func (p *DiskMemPool) AcquireSlab(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.slabTokens:
	}
	return p.checkoutSlab(), nil
}

// TryAcquireSlab 非阻塞尝试申请 1 个 Slab；池空时立即返回 (nil, false) 用于防死锁早刷。
func (p *DiskMemPool) TryAcquireSlab() ([]byte, bool) {
	select {
	case <-p.slabTokens:
		return p.checkoutSlab(), true
	default:
		return nil, false
	}
}

func (p *DiskMemPool) checkoutSlab() []byte {
	p.usedSlabBytes.Add(int64(p.slabSize))
	select {
	case buf := <-p.freeSlabs:
		return buf[:p.slabSize]
	default:
		return make([]byte, p.slabSize)
	}
}

// ReleaseSlab 将 Slab 归还缓冲池并唤醒等待中的上游拉取协程。
func (p *DiskMemPool) ReleaseSlab(buf []byte) {
	if buf == nil {
		return
	}
	if cap(buf) == p.slabSize {
		select {
		case p.freeSlabs <- buf[:p.slabSize]:
		default:
		}
	}
	addClampedAtomic(&p.usedSlabBytes, -int64(p.slabSize))
	select {
	case p.slabTokens <- struct{}{}:
	default:
	}
}

// ReleaseSlabs 批量归还一组 Slab。
func (p *DiskMemPool) ReleaseSlabs(slabs [][]byte) {
	for i, s := range slabs {
		if s != nil {
			p.ReleaseSlab(s)
			slabs[i] = nil
		}
	}
}

// AcquireSmall 申请小文件字节配额。
func (p *DiskMemPool) AcquireSmall(ctx context.Context, n int64) (int64, error) {
	return p.smallBudget.Acquire(ctx, n)
}

// ReleaseSmall 释放小文件字节配额。
func (p *DiskMemPool) ReleaseSmall(n int64) {
	p.smallBudget.Release(n)
}

// DrainFreeSlabs 清空空闲缓存切片引用，供写盘引擎停止后让 GC 立即归还大块内存。
func (p *DiskMemPool) DrainFreeSlabs() {
	for {
		select {
		case <-p.freeSlabs:
		default:
			return
		}
	}
}

type serialJobKind int

const (
	serialJobWholeFile serialJobKind = iota
	serialJobWriteChunk
	serialJobCommitFile
	serialJobAbortFile
)

type serialWriteJob struct {
	kind         serialJobKind
	ctx          context.Context
	fileID       uint64
	dstFile      string
	expectedSize int64
	dirCache     *sync.Map
	enableFsync  bool
	onBytes      func(delta int64)

	// 数据载荷：二选一（大块 Slab 列表或小文件单切片）
	slabs       [][]byte
	lastSlabLen int
	smallData   []byte
	smallQuota  int64

	// 流式超大文件所属状态（仅 WriteChunk/Commit/Abort 使用）
	stream *serialFileStream
	// 同步结果通知通道（WholeFile/Commit/Abort 使用，容量 1）
	doneCh chan error
}

type serialOpenHandle struct {
	f           *os.File
	wb          *disk.FileWriteback
	dstFile     string
	enableFsync bool
	failed      bool
}

type serialFileStream struct {
	writer       *SerialDiskWriter
	ctx          context.Context
	fileID       uint64
	dstFile      string
	expectedSize int64
	dirCache     *sync.Map
	enableFsync  bool
	onBytes      func(delta int64)
	inFlightSem  chan struct{}

	errMu    sync.Mutex
	firstErr error
}

func (s *serialFileStream) recordErr(err error) {
	if err == nil {
		return
	}
	s.errMu.Lock()
	if s.firstErr == nil {
		s.firstErr = err
	}
	s.errMu.Unlock()
}

func (s *serialFileStream) Err() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.firstErr
}

// SerialDiskWriter 单盘独占串行顺序写引擎：
// 每块机械盘仅运行 1 个写盘协程，独占该盘全部 *os.File 句柄，按 32~64 MiB 大块顺序落盘，
// 彻底消灭多文件并发写盘引发的机械盘磁头随机寻道。
type SerialDiskWriter struct {
	pool           *DiskMemPool
	jobCh          chan serialWriteJob
	smallCh        chan serialWriteJob
	stopCh         chan struct{}
	stoppedCh      chan struct{}
	stopOnce       sync.Once
	nextFileID     atomic.Uint64
	pendingJobs    atomic.Int64
	maxInFlightBlk int

	openFiles map[uint64]*serialOpenHandle

	// 以下调度缓冲与磁头亲和状态仅由 loop 单写盘协程独占访问，消除多并发 Episode 跨 XFS AG 往返寻道。
	readyJobs         []serialWriteJob // 已就绪待亲和调度的中大文件任务缓冲
	readySmall        []serialWriteJob // 已就绪待亲和调度的小文件任务缓冲
	stickyFileID      uint64           // 当前粘性锁定的超大流式文件 ID（0 表示无锁定）
	stickyGroup       string           // 当前磁头驻留的 Episode 暂存根目录亲和键
	stickyChunkStreak int              // 当前超大流式文件已连续粘性落盘的分块数
	largeSinceSmall   int              // 距上次刷写小文件以来连续执行的中大块任务数
}

// NewSerialDiskWriter 创建并启动单盘串行写引擎。
func NewSerialDiskWriter(pool *DiskMemPool) *SerialDiskWriter {
	if pool == nil {
		pool = NewDiskMemPool(1024 * 1024 * 1024)
	}
	sw := &SerialDiskWriter{
		pool:           pool,
		jobCh:          make(chan serialWriteJob, 512),
		smallCh:        make(chan serialWriteJob, 512),
		stopCh:         make(chan struct{}),
		stoppedCh:      make(chan struct{}),
		maxInFlightBlk: defaultSerialMaxInFlightChunks,
		openFiles:      make(map[uint64]*serialOpenHandle),
	}
	go sw.loop()
	return sw
}

// Pool 返回底层有界内存缓冲池。
func (sw *SerialDiskWriter) Pool() *DiskMemPool {
	return sw.pool
}

// PendingJobs 返回当前队列中尚未落盘完成的任务数。
func (sw *SerialDiskWriter) PendingJobs() int64 {
	return sw.pendingJobs.Load()
}

// BufferStats 返回实时缓冲已用字节与总容量上限（供 500ms SSE 遥测展示）。
func (sw *SerialDiskWriter) BufferStats() (usedBytes, capBytes int64) {
	if sw == nil || sw.pool == nil {
		return 0, 0
	}
	return sw.pool.UsedBytes(), sw.pool.CapBytes()
}

// Close 优雅停止写盘协程，关闭全部残留句柄并释放空闲内存切片。
func (sw *SerialDiskWriter) Close() {
	if sw == nil {
		return
	}
	sw.stopOnce.Do(func() {
		close(sw.stopCh)
	})
	<-sw.stoppedCh
	sw.pool.DrainFreeSlabs()
}

// effectiveFlushSlabs 计算防死锁约束下的单次突发写 Slab 数：
// 约束 N >= (M + 1) * k，确保任何并发度下都不会因所有流各持半块而相互等待死锁。
func (sw *SerialDiskWriter) effectiveFlushSlabs(configuredFlushMB int, activeLargeConc int) int {
	if configuredFlushMB <= 0 {
		configuredFlushMB = 32
	}
	slabSize := sw.pool.SlabSize()
	wantK := (configuredFlushMB * 1024 * 1024) / slabSize
	if wantK < 1 {
		wantK = 1
	}
	if activeLargeConc < 1 {
		activeLargeConc = 1
	}
	maxSafeK := sw.pool.TotalSlabs() / (activeLargeConc + 1)
	if maxSafeK < 1 {
		maxSafeK = 1
	}
	if wantK > maxSafeK {
		return maxSafeK
	}
	return wantK
}

// effectiveMaxInFlightChunks 按缓冲池容量与并发流数动态计算单文件最大预读块数，兼顾单流深缓冲与多流公平性。
func (sw *SerialDiskWriter) effectiveMaxInFlightChunks(flushSlabs int, activeLargeConc int) int {
	base := sw.maxInFlightBlk
	if base < 1 {
		base = defaultSerialMaxInFlightChunks
	}
	if flushSlabs < 1 {
		flushSlabs = 1
	}
	if activeLargeConc < 1 {
		activeLargeConc = 1
	}
	dyn := (sw.pool.TotalSlabs() / activeLargeConc) / flushSlabs
	if dyn > 16 {
		dyn = 16
	}
	if dyn < base {
		return base
	}
	return dyn
}

func (sw *SerialDiskWriter) enqueueJob(ctx context.Context, ch chan serialWriteJob, job serialWriteJob) error {
	sw.pendingJobs.Add(1)
	select {
	case ch <- job:
		return nil
	case <-sw.stopCh:
		sw.pendingJobs.Add(-1)
		sw.releaseJobMemory(&job)
		return context.Canceled
	case <-ctx.Done():
		sw.pendingJobs.Add(-1)
		sw.releaseJobMemory(&job)
		return ctx.Err()
	}
}

func (sw *SerialDiskWriter) releaseJobMemory(job *serialWriteJob) {
	if len(job.slabs) > 0 {
		sw.pool.ReleaseSlabs(job.slabs)
		job.slabs = nil
	}
	if job.smallQuota > 0 {
		sw.pool.ReleaseSmall(job.smallQuota)
		job.smallQuota = 0
	}
	job.smallData = nil
}

func (sw *SerialDiskWriter) loop() {
	defer func() {
		sw.drainAndCloseOnStop()
		close(sw.stoppedCh)
	}()

	for {
		if !sw.absorbReadyChannels() {
			return
		}
		if len(sw.readyJobs) == 0 && len(sw.readySmall) == 0 {
			select {
			case <-sw.stopCh:
				return
			case job := <-sw.jobCh:
				sw.readyJobs = append(sw.readyJobs, job)
			case sjob := <-sw.smallCh:
				sw.readySmall = append(sw.readySmall, sjob)
			}
			if !sw.absorbReadyChannels() {
				return
			}
		}

		job, ok := sw.popNextAffineJob()
		if !ok {
			continue
		}
		sw.updateStickyStateBeforeExec(&job)
		sw.handleJob(job)

		// 单个文件落盘完结后，趁磁头仍驻留在当前 Episode 所属 XFS AG，顺手连续刷掉同目录已就绪的小文件
		if job.kind != serialJobWriteChunk && sw.stickyGroup != "" {
			if !sw.flushSameGroupSmallBurst(sw.stickyGroup, maxSmallBurstPerSweep) {
				return
			}
		}
	}
}

// absorbReadyChannels 非阻塞将 jobCh 与 smallCh 中当前已到达的全部就绪任务吸取至内部调度切片；收到停止信号时返回 false。
func (sw *SerialDiskWriter) absorbReadyChannels() bool {
	for {
		select {
		case <-sw.stopCh:
			return false
		case job := <-sw.jobCh:
			sw.readyJobs = append(sw.readyJobs, job)
		default:
			goto drainSmall
		}
	}
drainSmall:
	for {
		select {
		case <-sw.stopCh:
			return false
		case sjob := <-sw.smallCh:
			sw.readySmall = append(sw.readySmall, sjob)
		default:
			return true
		}
	}
}

// popNextAffineJob 按“异常中止优先 -> 小文件池泄压 -> 同超大文件连续块 -> 同 Episode 目录文件 -> 队头公平切换”挑选下一任务。
func (sw *SerialDiskWriter) popNextAffineJob() (serialWriteJob, bool) {
	// 1. 若存在排在该文件队头的 AbortFile 任务，优先释放句柄与内存
	if idx := sw.findFirstAbortHeadIndex(); idx >= 0 {
		var job serialWriteJob
		job, sw.readyJobs = popSerialJobAt(sw.readyJobs, idx)
		return job, true
	}

	// 2. 小文件预算占用过半或连续多轮大块未刷小文件时，优先按目录亲和泄压小文件
	if len(sw.readySmall) > 0 && (sw.shouldRelieveSmallBudget() || len(sw.readyJobs) == 0) {
		if sw.stickyGroup != "" {
			if idx := findFirstJobByGroup(sw.readySmall, sw.stickyGroup); idx >= 0 {
				var sjob serialWriteJob
				sjob, sw.readySmall = popSerialJobAt(sw.readySmall, idx)
				return sjob, true
			}
		}
		var sjob serialWriteJob
		sjob, sw.readySmall = popSerialJobAt(sw.readySmall, 0)
		return sjob, true
	}

	// 3. 同超大文件粘性连写：只要当前活跃流下一块或 Commit 已就绪且未超单次连写上限，绝不中途切磁头
	if sw.stickyFileID != 0 && sw.stickyChunkStreak < maxStickyFileChunks {
		if idx := findFirstJobByFileID(sw.readyJobs, sw.stickyFileID); idx >= 0 {
			var job serialWriteJob
			job, sw.readyJobs = popSerialJobAt(sw.readyJobs, idx)
			return job, true
		}
	}

	// 4. 同 Episode 暂存根目录亲和：同一 XFS AG 内的中大整文件或小文件优先一并写完
	if sw.stickyGroup != "" && sw.stickyChunkStreak < maxStickyFileChunks {
		if idx := findFirstJobByGroup(sw.readyJobs, sw.stickyGroup); idx >= 0 {
			var job serialWriteJob
			job, sw.readyJobs = popSerialJobAt(sw.readyJobs, idx)
			return job, true
		}
		if sw.stickyFileID == 0 && len(sw.readySmall) > 0 {
			if idx := findFirstJobByGroup(sw.readySmall, sw.stickyGroup); idx >= 0 {
				var sjob serialWriteJob
				sjob, sw.readySmall = popSerialJobAt(sw.readySmall, idx)
				return sjob, true
			}
		}
	}

	// 5. 公平切换至最早入队的下一个任务，保证零空等（Work-Conserving）与零饥饿
	if len(sw.readyJobs) > 0 {
		var job serialWriteJob
		job, sw.readyJobs = popSerialJobAt(sw.readyJobs, 0)
		return job, true
	}
	if len(sw.readySmall) > 0 {
		var sjob serialWriteJob
		sjob, sw.readySmall = popSerialJobAt(sw.readySmall, 0)
		return sjob, true
	}
	return serialWriteJob{}, false
}

func (sw *SerialDiskWriter) shouldRelieveSmallBudget() bool {
	if sw.largeSinceSmall >= maxLargeBeforeSmallSweep {
		return true
	}
	if sw.pool != nil && sw.pool.smallBudget != nil {
		limit := sw.pool.smallBudget.Limit()
		if limit > 0 && sw.pool.smallBudget.Used()*2 >= limit {
			return true
		}
	}
	return false
}

func (sw *SerialDiskWriter) findFirstAbortHeadIndex() int {
	for i := range sw.readyJobs {
		j := &sw.readyJobs[i]
		if j.kind != serialJobAbortFile {
			continue
		}
		// 确保前面没有同一 fileID 尚未消费的在途任务，维持单文件严格 FIFO
		if j.fileID == 0 || findFirstJobByFileID(sw.readyJobs[:i], j.fileID) < 0 {
			return i
		}
	}
	return -1
}

func (sw *SerialDiskWriter) updateStickyStateBeforeExec(job *serialWriteJob) {
	if grp := serialAffinityGroup(job.dstFile); grp != "" {
		sw.stickyGroup = grp
	}
	switch job.kind {
	case serialJobWriteChunk:
		if job.fileID == sw.stickyFileID {
			sw.stickyChunkStreak++
		} else {
			sw.stickyFileID = job.fileID
			sw.stickyChunkStreak = 1
		}
		sw.largeSinceSmall++
	case serialJobCommitFile, serialJobAbortFile:
		if job.fileID == sw.stickyFileID {
			sw.stickyFileID = 0
			sw.stickyChunkStreak = 0
		}
	case serialJobWholeFile:
		if len(job.slabs) > 0 {
			sw.largeSinceSmall++
		} else {
			sw.largeSinceSmall = 0
		}
	}
}

// flushSameGroupSmallBurst 连续刷写已就绪且归属指定 Episode 目录的小文件，收到停止信号时返回 false。
func (sw *SerialDiskWriter) flushSameGroupSmallBurst(group string, maxCount int) bool {
	if group == "" || maxCount <= 0 {
		return true
	}
	for i := 0; i < maxCount; i++ {
		if !sw.absorbReadyChannels() {
			return false
		}
		idx := findFirstJobByGroup(sw.readySmall, group)
		if idx < 0 {
			return true
		}
		var sjob serialWriteJob
		sjob, sw.readySmall = popSerialJobAt(sw.readySmall, idx)
		sw.largeSinceSmall = 0
		sw.handleJob(sjob)
	}
	return true
}

// popSerialJobAt 移除并返回切片指定位置元素，保持其余任务相对入队顺序并清空尾部引用便于 GC。
func popSerialJobAt(slice []serialWriteJob, idx int) (serialWriteJob, []serialWriteJob) {
	picked := slice[idx]
	copy(slice[idx:], slice[idx+1:])
	last := len(slice) - 1
	slice[last] = serialWriteJob{}
	return picked, slice[:last]
}

func findFirstJobByFileID(slice []serialWriteJob, fileID uint64) int {
	for i := range slice {
		if slice[i].fileID == fileID {
			return i
		}
	}
	return -1
}

func findFirstJobByGroup(slice []serialWriteJob, group string) int {
	for i := range slice {
		if serialAffinityGroup(slice[i].dstFile) == group {
			return i
		}
	}
	return -1
}

// serialAffinityGroup 提取目标文件路径所属的 Episode 根暂存目录（<DataRoot>/.staging/<run>/<episode>）作为磁头亲和分组键；
// 非 .staging 路径回退至直接父目录，使同一 Episode 下所有层级文件共享同一亲和组。
func serialAffinityGroup(dstFile string) string {
	if dstFile == "" {
		return ""
	}
	const marker = ".staging"
	idx := strings.Index(dstFile, marker)
	if idx >= 0 && (idx == 0 || isPathSep(dstFile[idx-1])) {
		after := idx + len(marker)
		if after < len(dstFile) && isPathSep(dstFile[after]) {
			runStart := after + 1
			runEnd := indexNextPathSep(dstFile, runStart)
			if runEnd > runStart {
				epStart := runEnd + 1
				epEnd := indexNextPathSep(dstFile, epStart)
				if epEnd > epStart {
					return dstFile[:epEnd]
				}
			}
		}
	}
	return filepath.Dir(dstFile)
}

func isPathSep(c byte) bool {
	return c == '/' || c == '\\'
}

func indexNextPathSep(s string, from int) int {
	for i := from; i < len(s); i++ {
		if isPathSep(s[i]) {
			return i
		}
	}
	return -1
}

func (sw *SerialDiskWriter) drainAndCloseOnStop() {
	// 先排空内部亲和调度缓冲区，再排空通道中未执行的任务，归还全部内存并唤醒等待方
	for i := range sw.readyJobs {
		sw.cancelPendingJob(sw.readyJobs[i])
		sw.readyJobs[i] = serialWriteJob{}
	}
	sw.readyJobs = sw.readyJobs[:0]
	for i := range sw.readySmall {
		sw.cancelPendingJob(sw.readySmall[i])
		sw.readySmall[i] = serialWriteJob{}
	}
	sw.readySmall = sw.readySmall[:0]

	for {
		select {
		case job := <-sw.jobCh:
			sw.cancelPendingJob(job)
		case job := <-sw.smallCh:
			sw.cancelPendingJob(job)
		default:
			goto closeHandles
		}
	}

closeHandles:
	for id, h := range sw.openFiles {
		if h != nil {
			if h.wb != nil {
				h.wb.Close()
			}
			if h.f != nil {
				_ = h.f.Close()
			}
		}
		delete(sw.openFiles, id)
	}
}

func (sw *SerialDiskWriter) cancelPendingJob(job serialWriteJob) {
	defer sw.pendingJobs.Add(-1)
	sw.releaseJobMemory(&job)
	if job.kind == serialJobWriteChunk && job.stream != nil {
		job.stream.recordErr(context.Canceled)
		<-job.stream.inFlightSem
	}
	if job.doneCh != nil {
		job.doneCh <- context.Canceled
	}
}

func (sw *SerialDiskWriter) handleJob(job serialWriteJob) {
	defer sw.pendingJobs.Add(-1)

	switch job.kind {
	case serialJobWholeFile:
		err := sw.execWholeFile(&job)
		if job.doneCh != nil {
			job.doneCh <- err
		}
	case serialJobWriteChunk:
		sw.execWriteChunk(&job)
	case serialJobCommitFile:
		err := sw.execCommitFile(&job)
		if job.doneCh != nil {
			job.doneCh <- err
		}
	case serialJobAbortFile:
		sw.execAbortFile(&job)
		if job.doneCh != nil {
			job.doneCh <- nil
		}
	}
}

func (sw *SerialDiskWriter) execWholeFile(job *serialWriteJob) error {
	defer sw.releaseJobMemory(job)

	if job.ctx != nil && job.ctx.Err() != nil {
		return job.ctx.Err()
	}
	if err := ensureParentDir(job.dstFile, job.dirCache); err != nil {
		return err
	}

	safePath := disk.ToOSSafePath(job.dstFile)
	f, err := os.OpenFile(safePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("创建本地文件失败(%s): %w", job.dstFile, err)
	}
	if job.expectedSize >= preallocateThresholdBytes {
		_ = disk.PreallocateSequentialFile(f, job.expectedSize)
	}

	wb := disk.NewFileWriteback(f, disk.SerialWritebackWindowBytes)
	defer wb.Close()

	writeSlice := func(data []byte) error {
		if len(data) == 0 {
			return nil
		}
		wn, wErr := wb.Write(data)
		if wn > 0 && job.onBytes != nil {
			job.onBytes(int64(wn))
		}
		if wErr != nil {
			return fmt.Errorf("写入本地文件失败(%s): %w", job.dstFile, wErr)
		}
		if wn != len(data) {
			return fmt.Errorf("写入本地文件字节不完整(%s): %w", job.dstFile, io.ErrShortWrite)
		}
		return nil
	}

	if len(job.slabs) > 0 {
		for i, slab := range job.slabs {
			chunk := slab
			if i == len(job.slabs)-1 {
				chunk = slab[:job.lastSlabLen]
			}
			if wErr := writeSlice(chunk); wErr != nil {
				_ = f.Close()
				return wErr
			}
		}
	} else if len(job.smallData) > 0 {
		if wErr := writeSlice(job.smallData); wErr != nil {
			_ = f.Close()
			return wErr
		}
	}

	didFsync := false
	if job.enableFsync {
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return fmt.Errorf("Sync 落盘失败(%s): %w", job.dstFile, err)
		}
		didFsync = true
	}
	wb.Finish(didFsync)
	if err := f.Close(); err != nil {
		return fmt.Errorf("关闭文件失败(%s): %w", job.dstFile, err)
	}
	return nil
}

func (sw *SerialDiskWriter) execWriteChunk(job *serialWriteJob) {
	defer sw.releaseJobMemory(job)
	defer func() {
		if job.stream != nil {
			<-job.stream.inFlightSem
		}
	}()

	if job.stream != nil && job.stream.Err() != nil {
		return
	}
	if job.ctx != nil && job.ctx.Err() != nil {
		if job.stream != nil {
			job.stream.recordErr(job.ctx.Err())
		}
		sw.closeAndRemoveHandle(job.fileID)
		return
	}

	h, ok := sw.openFiles[job.fileID]
	if !ok {
		if err := ensureParentDir(job.dstFile, job.dirCache); err != nil {
			if job.stream != nil {
				job.stream.recordErr(err)
			}
			return
		}
		f, err := os.OpenFile(disk.ToOSSafePath(job.dstFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			if job.stream != nil {
				job.stream.recordErr(fmt.Errorf("创建本地文件失败(%s): %w", job.dstFile, err))
			}
			return
		}
		if job.expectedSize >= preallocateThresholdBytes {
			_ = disk.PreallocateSequentialFile(f, job.expectedSize)
		}
		h = &serialOpenHandle{
			f:           f,
			wb:          disk.NewFileWriteback(f, disk.SerialWritebackWindowBytes),
			dstFile:     job.dstFile,
			enableFsync: job.enableFsync,
		}
		sw.openFiles[job.fileID] = h
	}
	if h.failed {
		return
	}

	for i, slab := range job.slabs {
		chunk := slab
		if i == len(job.slabs)-1 {
			chunk = slab[:job.lastSlabLen]
		}
		if len(chunk) == 0 {
			continue
		}
		wn, wErr := h.wb.Write(chunk)
		if wn > 0 && job.onBytes != nil {
			job.onBytes(int64(wn))
		}
		if wErr != nil {
			h.failed = true
			if job.stream != nil {
				job.stream.recordErr(fmt.Errorf("写入本地文件失败(%s): %w", job.dstFile, wErr))
			}
			sw.closeAndRemoveHandle(job.fileID)
			return
		}
		if wn != len(chunk) {
			h.failed = true
			if job.stream != nil {
				job.stream.recordErr(fmt.Errorf("写入本地文件字节不完整(%s): %w", job.dstFile, io.ErrShortWrite))
			}
			sw.closeAndRemoveHandle(job.fileID)
			return
		}
	}
}

func (sw *SerialDiskWriter) execCommitFile(job *serialWriteJob) error {
	h, ok := sw.openFiles[job.fileID]
	delete(sw.openFiles, job.fileID)

	if job.stream != nil {
		if prevErr := job.stream.Err(); prevErr != nil {
			if ok && h != nil {
				if h.wb != nil {
					h.wb.Close()
				}
				if h.f != nil {
					_ = h.f.Close()
					_ = os.Remove(disk.ToOSSafePath(h.dstFile))
				}
			}
			return prevErr
		}
	}
	if !ok || h == nil || h.f == nil {
		// 空文件或句柄缺失保护：确保落盘空文件
		if job.expectedSize == 0 {
			if err := ensureParentDir(job.dstFile, job.dirCache); err != nil {
				return err
			}
			f, err := os.OpenFile(disk.ToOSSafePath(job.dstFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			return f.Close()
		}
		return fmt.Errorf("串行写句柄异常缺失(%s)", job.dstFile)
	}

	didFsync := false
	if job.enableFsync {
		if err := h.f.Sync(); err != nil {
			if h.wb != nil {
				h.wb.Close()
			}
			_ = h.f.Close()
			return fmt.Errorf("Sync 落盘失败(%s): %w", h.dstFile, err)
		}
		didFsync = true
	}
	h.wb.Finish(didFsync)
	h.wb.Close()
	if err := h.f.Close(); err != nil {
		return fmt.Errorf("关闭文件失败(%s): %w", h.dstFile, err)
	}
	return nil
}

func (sw *SerialDiskWriter) execAbortFile(job *serialWriteJob) {
	sw.closeAndRemoveHandle(job.fileID)
}

func (sw *SerialDiskWriter) closeAndRemoveHandle(fileID uint64) {
	h, ok := sw.openFiles[fileID]
	if !ok {
		return
	}
	delete(sw.openFiles, fileID)
	if h != nil {
		if h.wb != nil {
			h.wb.Close()
		}
		if h.f != nil {
			_ = h.f.Close()
			if h.dstFile != "" {
				_ = os.Remove(disk.ToOSSafePath(h.dstFile))
			}
		}
	}
}

// WriteFromReader 将任意上游对象流（如 MinIO GetObject）经由有界内存缓冲池拉取校验并串行落盘：
// - 中小文件（<= flushChunkBytes）：内存收齐并先通过字节数与单分片 MD5 校验再一次顺写；
// - 超大文件（> flushChunkBytes）：按 32~64 MiB 突发块分批提交给单盘串行写协程，受防死锁约束与单文件在途块上限保护。
func (sw *SerialDiskWriter) WriteFromReader(
	ctx context.Context,
	r io.Reader,
	key string,
	expectedSize int64,
	etag string,
	dstFile string,
	dirCache *sync.Map,
	onBytes func(delta int64),
	tuning model.DownloadTuningConfig,
	activeLargeConc int,
) (int64, error) {
	flushSlabs := sw.effectiveFlushSlabs(tuning.SerialFlushChunkMB, activeLargeConc)
	flushBytes := int64(flushSlabs) * int64(sw.pool.SlabSize())

	checkMD5 := isSinglePartMD5ETag(etag)
	srcReader := r
	hasher := md5.New()
	if checkMD5 {
		srcReader = io.TeeReader(r, hasher)
	}

	// 1. 0 字节文件直接提交空文件落盘
	if expectedSize == 0 {
		var probe [1]byte
		n, rErr := srcReader.Read(probe[:])
		if n > 0 {
			return 0, fmt.Errorf("文件字节数校验失败(%s): 期望 0，实际大于 0", key)
		}
		if rErr != nil && !errors.Is(rErr, io.EOF) {
			return 0, wrapRemoteReadError("读取 MinIO 流失败", key, rErr)
		}
		if checkMD5 {
			gotHex := hex.EncodeToString(hasher.Sum(nil))
			if !stringsEqualFoldASCII(gotHex, etag) {
				return 0, fmt.Errorf("单分片 ETag/MD5 校验失败(%s): 期望 %s，实际 %s", key, etag, gotHex)
			}
		}
		doneCh := make(chan error, 1)
		job := serialWriteJob{
			kind:         serialJobWholeFile,
			ctx:          ctx,
			dstFile:      dstFile,
			expectedSize: 0,
			dirCache:     dirCache,
			enableFsync:  tuning.EnableFileFsync,
			onBytes:      onBytes,
			doneCh:       doneCh,
		}
		if err := sw.enqueueJob(ctx, sw.smallCh, job); err != nil {
			return 0, err
		}
		if err := sw.waitDone(doneCh); err != nil {
			return 0, err
		}
		return 0, nil
	}

	// 2. 小文件（< 1 个 Slab，默认 < 4 MiB）：走小文件独立字节配额，不占用 4 MiB Slab
	if expectedSize > 0 && expectedSize < int64(sw.pool.SlabSize()) {
		return sw.writeSmallWholeFile(ctx, srcReader, hasher, checkMD5, key, expectedSize, etag, dstFile, dirCache, onBytes, tuning.EnableFileFsync)
	}

	// 3. 中等文件（1 Slab ~ flushBytes，如 4~32/64 MiB）：优先内存完整收齐并提前校验后一次性顺写；
	// 若遇极端紧内存且写盘协程空闲，则自动早刷降级为流式写，彻底杜绝多流互等死锁。
	maxInFlightChunks := sw.effectiveMaxInFlightChunks(flushSlabs, activeLargeConc)
	if expectedSize > 0 && expectedSize <= flushBytes {
		return sw.writeMediumWholeFile(ctx, srcReader, hasher, checkMD5, key, expectedSize, etag, dstFile, dirCache, onBytes, tuning.EnableFileFsync, flushSlabs, maxInFlightChunks)
	}

	// 4. 超大文件（> flushBytes）：按 flushSlabs 突发块流水线提交给串行写协程
	return sw.writeStreamingLargeFile(ctx, srcReader, hasher, checkMD5, key, expectedSize, etag, dstFile, dirCache, onBytes, tuning.EnableFileFsync, flushSlabs, maxInFlightChunks, nil, 0, 0)
}

func (sw *SerialDiskWriter) waitDone(doneCh <-chan error) error {
	select {
	case err := <-doneCh:
		return err
	case <-sw.stopCh:
		select {
		case err := <-doneCh:
			return err
		default:
			return context.Canceled
		}
	}
}

func (sw *SerialDiskWriter) writeSmallWholeFile(
	ctx context.Context,
	srcReader io.Reader,
	hasher io.Writer,
	checkMD5 bool,
	key string,
	expectedSize int64,
	etag string,
	dstFile string,
	dirCache *sync.Map,
	onBytes func(delta int64),
	enableFsync bool,
) (int64, error) {
	quota, err := sw.pool.AcquireSmall(ctx, expectedSize)
	if err != nil {
		return 0, err
	}
	released := false
	releaseQuota := func() {
		if !released {
			released = true
			sw.pool.ReleaseSmall(quota)
		}
	}
	defer releaseQuota()

	buf := make([]byte, expectedSize)
	n, rErr := readFullOrEOF(ctx, srcReader, buf)
	if rErr != nil {
		return 0, wrapRemoteReadError("读取 MinIO 流失败", key, rErr)
	}
	if int64(n) != expectedSize {
		return 0, fmt.Errorf("文件字节数校验失败(%s): 期望 %d，实际 %d", key, expectedSize, n)
	}
	// 确认流已到 EOF，防对象实际比预期更大
	var extra [1]byte
	if en, eErr := srcReader.Read(extra[:]); en > 0 {
		return 0, fmt.Errorf("文件字节数校验失败(%s): 期望 %d，实际超过期望", key, expectedSize)
	} else if eErr != nil && !errors.Is(eErr, io.EOF) {
		return 0, wrapRemoteReadError("读取 MinIO 流失败", key, eErr)
	}
	if checkMD5 {
		gotHex := hex.EncodeToString(hasher.(interface{ Sum([]byte) []byte }).Sum(nil))
		if !stringsEqualFoldASCII(gotHex, etag) {
			return 0, fmt.Errorf("单分片 ETag/MD5 校验失败(%s): 期望 %s，实际 %s", key, etag, gotHex)
		}
	}

	doneCh := make(chan error, 1)
	job := serialWriteJob{
		kind:         serialJobWholeFile,
		ctx:          ctx,
		dstFile:      dstFile,
		expectedSize: expectedSize,
		dirCache:     dirCache,
		enableFsync:  enableFsync,
		onBytes:      onBytes,
		smallData:    buf,
		smallQuota:   quota,
		doneCh:       doneCh,
	}
	// 所有权转移给 SerialDiskWriter（enqueueJob 失败会自动释放）
	released = true
	if err := sw.enqueueJob(ctx, sw.smallCh, job); err != nil {
		return 0, err
	}
	if err := sw.waitDone(doneCh); err != nil {
		return 0, err
	}
	return expectedSize, nil
}

func (sw *SerialDiskWriter) writeMediumWholeFile(
	ctx context.Context,
	srcReader io.Reader,
	hasher io.Writer,
	checkMD5 bool,
	key string,
	expectedSize int64,
	etag string,
	dstFile string,
	dirCache *sync.Map,
	onBytes func(delta int64),
	enableFsync bool,
	flushSlabs int,
	maxInFlightChunks int,
) (int64, error) {
	slabSize := sw.pool.SlabSize()
	slabs := make([][]byte, 0, int((expectedSize+int64(slabSize)-1)/int64(slabSize)))
	defer func() {
		if len(slabs) > 0 {
			sw.pool.ReleaseSlabs(slabs)
		}
	}()

	var totalRead int64
	lastLen := 0

	for totalRead < expectedSize {
		var slab []byte
		if len(slabs) > 0 {
			var ok bool
			slab, ok = sw.pool.TryAcquireSlab()
			if !ok {
				if sw.PendingJobs() == 0 {
					// 极端紧内存且写盘协程空闲：将已攒 Slab 无缝移交给流式写路径早刷，避免多流互等死锁
					handover := slabs
					slabs = nil
					return sw.writeStreamingLargeFile(
						ctx, srcReader, hasher, checkMD5, key, expectedSize, etag, dstFile,
						dirCache, onBytes, enableFsync, flushSlabs, maxInFlightChunks, handover, lastLen, totalRead,
					)
				}
				var err error
				slab, err = sw.pool.AcquireSlab(ctx)
				if err != nil {
					return 0, err
				}
			}
		} else {
			var err error
			slab, err = sw.pool.AcquireSlab(ctx)
			if err != nil {
				return 0, err
			}
		}
		slabs = append(slabs, slab)

		rem := expectedSize - totalRead
		target := slabSize
		if rem < int64(target) {
			target = int(rem)
		}
		n, rErr := readFullOrEOF(ctx, srcReader, slab[:target])
		if rErr != nil {
			return 0, wrapRemoteReadError("读取 MinIO 流失败", key, rErr)
		}
		if n == 0 {
			// 提前遇 EOF，归还刚申请的空 Slab
			sw.pool.ReleaseSlab(slabs[len(slabs)-1])
			slabs = slabs[:len(slabs)-1]
			break
		}
		totalRead += int64(n)
		lastLen = n
		if n < target {
			break
		}
	}

	if totalRead != expectedSize {
		return 0, fmt.Errorf("文件字节数校验失败(%s): 期望 %d，实际 %d", key, expectedSize, totalRead)
	}
	var extra [1]byte
	if en, eErr := srcReader.Read(extra[:]); en > 0 {
		return 0, fmt.Errorf("文件字节数校验失败(%s): 期望 %d，实际超过期望", key, expectedSize)
	} else if eErr != nil && !errors.Is(eErr, io.EOF) {
		return 0, wrapRemoteReadError("读取 MinIO 流失败", key, eErr)
	}
	if checkMD5 {
		gotHex := hex.EncodeToString(hasher.(interface{ Sum([]byte) []byte }).Sum(nil))
		if !stringsEqualFoldASCII(gotHex, etag) {
			return 0, fmt.Errorf("单分片 ETag/MD5 校验失败(%s): 期望 %s，实际 %s", key, etag, gotHex)
		}
	}

	doneCh := make(chan error, 1)
	job := serialWriteJob{
		kind:         serialJobWholeFile,
		ctx:          ctx,
		dstFile:      dstFile,
		expectedSize: expectedSize,
		dirCache:     dirCache,
		enableFsync:  enableFsync,
		onBytes:      onBytes,
		slabs:        slabs,
		lastSlabLen:  lastLen,
		doneCh:       doneCh,
	}
	// 所有权移交（enqueueJob 失败会自动归还 slabs）
	slabs = nil
	if err := sw.enqueueJob(ctx, sw.jobCh, job); err != nil {
		return 0, err
	}
	if err := sw.waitDone(doneCh); err != nil {
		return 0, err
	}
	return expectedSize, nil
}

func (sw *SerialDiskWriter) writeStreamingLargeFile(
	ctx context.Context,
	srcReader io.Reader,
	hasher io.Writer,
	checkMD5 bool,
	key string,
	expectedSize int64,
	etag string,
	dstFile string,
	dirCache *sync.Map,
	onBytes func(delta int64),
	enableFsync bool,
	flushSlabs int,
	maxInFlightChunks int,
	initialSlabs [][]byte,
	initialLastLen int,
	initialRead int64,
) (int64, error) {
	if flushSlabs < 1 {
		flushSlabs = 1
	}
	if maxInFlightChunks < 1 {
		maxInFlightChunks = sw.maxInFlightBlk
	}
	if maxInFlightChunks < 1 {
		maxInFlightChunks = defaultSerialMaxInFlightChunks
	}
	stream := &serialFileStream{
		writer:       sw,
		ctx:          ctx,
		fileID:       sw.nextFileID.Add(1),
		dstFile:      dstFile,
		expectedSize: expectedSize,
		dirCache:     dirCache,
		enableFsync:  enableFsync,
		onBytes:      onBytes,
		inFlightSem:  make(chan struct{}, maxInFlightChunks),
	}

	submittedAny := false
	committed := false
	abortStream := func() {
		if !submittedAny || committed {
			return
		}
		doneCh := make(chan error, 1)
		abortJob := serialWriteJob{
			kind:    serialJobAbortFile,
			fileID:  stream.fileID,
			dstFile: dstFile,
			stream:  stream,
			doneCh:  doneCh,
		}
		// Abort 使用后台非取消 ctx，确保写协程关闭文件句柄并清理半成品后再返回
		sw.pendingJobs.Add(1)
		select {
		case sw.jobCh <- abortJob:
			_ = sw.waitDone(doneCh)
		case <-sw.stopCh:
			sw.pendingJobs.Add(-1)
		}
	}
	defer abortStream()

	slabSize := sw.pool.SlabSize()
	curSlabs := make([][]byte, 0, maxInt(flushSlabs, len(initialSlabs)))
	curLastLen := 0
	if len(initialSlabs) > 0 {
		curSlabs = append(curSlabs, initialSlabs...)
		curLastLen = initialLastLen
	}
	defer func() {
		if len(curSlabs) > 0 {
			sw.pool.ReleaseSlabs(curSlabs)
		}
	}()

	flushCur := func() error {
		if len(curSlabs) == 0 {
			return nil
		}
		if err := stream.Err(); err != nil {
			sw.pool.ReleaseSlabs(curSlabs)
			curSlabs = curSlabs[:0]
			return err
		}
		select {
		case stream.inFlightSem <- struct{}{}:
		case <-ctx.Done():
			sw.pool.ReleaseSlabs(curSlabs)
			curSlabs = curSlabs[:0]
			return ctx.Err()
		case <-sw.stopCh:
			sw.pool.ReleaseSlabs(curSlabs)
			curSlabs = curSlabs[:0]
			return context.Canceled
		}

		batch := make([][]byte, len(curSlabs))
		copy(batch, curSlabs)
		lastLen := curLastLen
		curSlabs = curSlabs[:0]
		curLastLen = 0

		job := serialWriteJob{
			kind:         serialJobWriteChunk,
			ctx:          ctx,
			fileID:       stream.fileID,
			dstFile:      dstFile,
			expectedSize: expectedSize,
			dirCache:     dirCache,
			enableFsync:  enableFsync,
			onBytes:      onBytes,
			slabs:        batch,
			lastSlabLen:  lastLen,
			stream:       stream,
		}
		if err := sw.enqueueJob(ctx, sw.jobCh, job); err != nil {
			<-stream.inFlightSem
			return err
		}
		submittedAny = true
		return nil
	}

	totalRead := initialRead
	eofReached := false

	// 若由中等文件紧内存降级进入，立刻先把已攒 Slab 刷给写盘协程以打破死锁
	if len(curSlabs) > 0 {
		if err := flushCur(); err != nil {
			return totalRead, err
		}
	}

	for !eofReached {
		if err := stream.Err(); err != nil {
			return totalRead, err
		}
		if ctx.Err() != nil {
			return totalRead, ctx.Err()
		}

		var slab []byte
		if len(curSlabs) > 0 {
			// 非阻塞尝试拿下一块；若池空且写盘协程处于空闲（PendingJobs==0），立即早刷手中已攒数据，彻底杜绝死锁
			var ok bool
			slab, ok = sw.pool.TryAcquireSlab()
			if !ok {
				if sw.PendingJobs() == 0 {
					if err := flushCur(); err != nil {
						return totalRead, err
					}
				}
				var err error
				slab, err = sw.pool.AcquireSlab(ctx)
				if err != nil {
					return totalRead, err
				}
			}
		} else {
			var err error
			slab, err = sw.pool.AcquireSlab(ctx)
			if err != nil {
				return totalRead, err
			}
		}

		n, rErr := readFullOrEOF(ctx, srcReader, slab)
		if n > 0 {
			curSlabs = append(curSlabs, slab)
			curLastLen = n
			totalRead += int64(n)
		} else {
			sw.pool.ReleaseSlab(slab)
		}

		if rErr != nil {
			return totalRead, wrapRemoteReadError("读取 MinIO 流失败", key, rErr)
		}
		if n < slabSize {
			eofReached = true
		}

		if len(curSlabs) >= flushSlabs || eofReached {
			if err := flushCur(); err != nil {
				return totalRead, err
			}
		}
	}

	if totalRead != expectedSize {
		return totalRead, fmt.Errorf("文件字节数校验失败(%s): 期望 %d，实际 %d", key, expectedSize, totalRead)
	}
	if checkMD5 {
		gotHex := hex.EncodeToString(hasher.(interface{ Sum([]byte) []byte }).Sum(nil))
		if !stringsEqualFoldASCII(gotHex, etag) {
			return totalRead, fmt.Errorf("单分片 ETag/MD5 校验失败(%s): 期望 %s，实际 %s", key, etag, gotHex)
		}
	}

	doneCh := make(chan error, 1)
	commitJob := serialWriteJob{
		kind:         serialJobCommitFile,
		ctx:          ctx,
		fileID:       stream.fileID,
		dstFile:      dstFile,
		expectedSize: expectedSize,
		dirCache:     dirCache,
		enableFsync:  enableFsync,
		stream:       stream,
		doneCh:       doneCh,
	}
	if err := sw.enqueueJob(ctx, sw.jobCh, commitJob); err != nil {
		return totalRead, err
	}
	committed = true
	if err := sw.waitDone(doneCh); err != nil {
		return totalRead, err
	}
	return totalRead, nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// readFullOrEOF 尽量填满 dst（仅遇 io.EOF 提前结束），支持在读取间检查 ctx 取消。
func readFullOrEOF(ctx context.Context, r io.Reader, dst []byte) (int, error) {
	total := 0
	for total < len(dst) {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		n, err := r.Read(dst[total:])
		if n > 0 {
			total += n
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return total, nil
			}
			return total, err
		}
	}
	return total, nil
}

func stringsEqualFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
