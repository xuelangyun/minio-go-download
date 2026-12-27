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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/minio/minio-go/v7"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

const (
	// preallocateThresholdBytes 触发 fallocate / SetEndOfFile 连续空间预分配的最小文件大小（4 MiB）。
	// 对 XFS / ext4 / NTFS 可显著减少大中型文件 extent 碎片、降低机械盘寻道开销。
	preallocateThresholdBytes int64 = 4 * 1024 * 1024
)

// EpisodeTransferResult 单条 episode 原子落盘的返回统计。
type EpisodeTransferResult struct {
	SkippedEmpty bool  // MinIO 目录为空（无真实文件）
	FileCount    int   // 实际落盘文件总数
	ActualBytes  int64 // 实际落盘总字节
}

// RemoteObjectInfo 描述从 MinIO 前缀列举得到的单个远端对象元数据。
type RemoteObjectInfo struct {
	Key  string // 对象完整键名
	Size int64  // 对象字节大小
	ETag string // 去除双引号后的对象 ETag
}

// ListEpisodeRemoteObjects 递归列举指定 bucket/prefix 下的全部真实文件（保留 45s 超时与 ctx 取消语义）。
func ListEpisodeRemoteObjects(ctx context.Context, cli *minio.Client, bucket, prefix string) ([]RemoteObjectInfo, error) {
	var objs []RemoteObjectInfo
	listCtx, listCancel := context.WithTimeout(ctx, 45*time.Second)
	defer listCancel()

	// 继续使用带 ctx 的 ListObjects 而非 minio.Core.ListObjectsV2（v7.0.84 内部硬编码 context.Background()）
	objCh := cli.ListObjects(listCtx, bucket, minio.ListObjectsOptions{
		Prefix:    prefix,
		Recursive: true,
	})
	for obj := range objCh {
		if obj.Err != nil {
			return nil, wrapRemoteReadError("列举 MinIO 前缀失败", bucket+"/"+prefix, obj.Err)
		}
		if strings.HasSuffix(obj.Key, "/") {
			continue
		}
		objs = append(objs, RemoteObjectInfo{
			Key:  obj.Key,
			Size: obj.Size,
			ETag: strings.Trim(obj.ETag, `"`),
		})
	}
	return objs, nil
}

// listEpisodeRemoteObjectsWithRetry 在未命中预列举时带退避重试列举对象前缀，避免高负载源盘偶发 45s 超时直接判整条失败。
func listEpisodeRemoteObjectsWithRetry(ctx context.Context, cli *minio.Client, bucket, prefix string, maxRetries int) ([]RemoteObjectInfo, error) {
	retries := maxRetries
	if retries < 0 {
		retries = 2
	} else if retries > 3 {
		// 列举单次超时已达 45s，封顶重试 3 次避免异常前缀长期占住并发槽位
		retries = 3
	}

	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt > 0 {
			backoff := time.Duration(attempt) * 800 * time.Millisecond
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		objs, err := ListEpisodeRemoteObjects(ctx, cli, bucket, prefix)
		if err == nil {
			return objs, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

// openMinioObjectStream 使用 minio.Core.GetObject 直连读取原生 HTTP 响应体，避免 Client.GetObject 的中转协程与每次 Read 互斥锁。
func openMinioObjectStream(ctx context.Context, cli *minio.Client, bucket, key string, getOpts minio.GetObjectOptions) (io.ReadCloser, error) {
	core := minio.Core{Client: cli}
	body, _, _, err := core.GetObject(ctx, bucket, key, getOpts)
	if err != nil {
		return nil, err
	}
	return body, nil
}

// EpisodeTransferOptions 单条 episode 传输上下文与调优参数。
type EpisodeTransferOptions struct {
	MinioClient       *minio.Client                     // 高吞吐 MinIO 客户端
	RunID             string                            // 批次 ID
	MountPoint        string                            // 磁盘挂载点
	DataRoot          string                            // 盘数据根目录
	ReserveBytes      int64                             // 安全预留空间字节
	ExpectedDev       uint64                            // 挂载设备号（Linux 防卸载写爆根分区）
	Tuning            model.DownloadTuningConfig        // 初始调优参数快照
	GetTuning         func() model.DownloadTuningConfig // 实时读取最新热更新调优参数（非空时优先）
	LargeFileSem      *dynamicSemaphore                 // 单盘大文件并发流信号量（动态可调）
	SmallFileSem      *dynamicSemaphore                 // 单盘小文件独立并发槽位（动态可调，不抢占大文件流）
	SerialWriter      *SerialDiskWriter                 // 可选单盘串行顺序写引擎（非空时走大内存有界缓冲 + 单协程顺写）
	PrefetchedObjects []RemoteObjectInfo                // 异步预列举已就绪的对象清单（非空时配合 PrefetchedListed 跳过重复列举）
	PrefetchedListed  bool                              // 是否已完成预列举（用于区分真实空目录与未预列举）
	OnBytes           func(delta int64)                 // 热路径字节原子增量回调
	OnFileActive      func(delta int32)                 // 活跃并发写文件数原子回调
	dirCache          *sync.Map                         // 单条 Episode 内已创建父目录缓存，减少小文件重复 MkdirAll
}

func (o EpisodeTransferOptions) effectiveTuning() model.DownloadTuningConfig {
	if o.GetTuning != nil {
		return o.GetTuning()
	}
	return o.Tuning
}

// TransferEpisodeAtomic 将整条 episode 从 MinIO 原样拉取到同盘 .staging 校验后原子 Rename 到正式目录。
// 任何中途失败或掉盘都会清理 .staging，保证正式目录绝不落入半条数据。
func TransferEpisodeAtomic(
	ctx context.Context,
	item model.DownloadRunItemView,
	opts EpisodeTransferOptions,
) (EpisodeTransferResult, error) {
	// 1. 写入前先校验磁盘挂载完整性（Linux 校验 st_dev，Windows 校验卷序列号）
	if err := disk.CheckMountIntegrity(opts.MountPoint, opts.ExpectedDev); err != nil {
		return EpisodeTransferResult{}, fmt.Errorf("%w: %v", ErrDiskIntegrityFailed, err)
	}

	// 2. 获取前缀下全部真实文件（优先复用异步预列举结果，不拦截 mcap 或视频缺失，原样拉取）
	var objs []RemoteObjectInfo
	var totalBytes int64
	if opts.PrefetchedListed {
		// 拷贝本地切片，避免后续降序排序修改外部预取切片
		objs = make([]RemoteObjectInfo, len(opts.PrefetchedObjects))
		copy(objs, opts.PrefetchedObjects)
	} else {
		var listErr error
		objs, listErr = listEpisodeRemoteObjectsWithRetry(ctx, opts.MinioClient, item.Bucket, item.MinioPrefix, opts.effectiveTuning().MaxRetries)
		if listErr != nil {
			return EpisodeTransferResult{}, listErr
		}
	}
	for _, o := range objs {
		totalBytes += o.Size
	}

	if len(objs) == 0 {
		return EpisodeTransferResult{SkippedEmpty: true}, nil
	}

	// 按文件体积降序优先拉取大对象，避免大文件留在末尾造成尾部单流空转
	sort.SliceStable(objs, func(i, j int) bool {
		return objs[i].Size > objs[j].Size
	})

	// 3. 实时核验目标盘可用空间（扣除安全预留）
	space, err := disk.GetDiskSpace(opts.MountPoint)
	if err != nil {
		return EpisodeTransferResult{}, fmt.Errorf("%w: %v", ErrDiskIntegrityFailed, err)
	}
	usable := space.FreeBytes - opts.ReserveBytes
	if usable < totalBytes {
		return EpisodeTransferResult{}, fmt.Errorf("%w: 需要 %d 字节，当前可用 %d 字节", ErrInsufficientSpace, totalBytes, usable)
	}

	// 4. 准备同盘 .staging/<run_id>/<folder_name>_<item_id>/（带 item.ID 防并发重名碰撞）
	safeRun := disk.SanitizePathSegment(opts.RunID, 64)
	safeFolder := disk.SanitizePathSegment(item.FolderName, 72)
	if safeFolder == "" {
		safeFolder = disk.SanitizePathSegment(item.EpisodeID, 72)
	}
	if safeFolder == "" {
		safeFolder = "item"
	}
	stagingLeaf := safeFolder
	if item.ID > 0 {
		stagingLeaf = fmt.Sprintf("%s_%d", safeFolder, item.ID)
	}
	stagingDir := filepath.Join(opts.DataRoot, ".staging", safeRun, stagingLeaf)
	_ = os.RemoveAll(disk.ToOSSafePath(stagingDir))
	if err := os.MkdirAll(disk.ToOSSafePath(stagingDir), 0o755); err != nil {
		return EpisodeTransferResult{}, fmt.Errorf("创建 .staging 目录失败: %w", err)
	}
	var dirCache sync.Map
	dirCache.Store(filepath.Clean(stagingDir), struct{}{})
	opts.dirCache = &dirCache

	// 失败或中止时清理本条 .staging 残片，并回滚本条已上报的无效进度字节，避免已写字节虚高
	rawOnBytes := opts.OnBytes
	var episodeReported atomic.Int64
	if rawOnBytes != nil {
		opts.OnBytes = func(delta int64) {
			if delta == 0 {
				return
			}
			episodeReported.Add(delta)
			rawOnBytes(delta)
		}
	}

	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(disk.ToOSSafePath(stagingDir))
			if rawOnBytes != nil {
				if rem := episodeReported.Swap(0); rem > 0 {
					rawOnBytes(-rem)
				}
			}
		}
	}()

	// 5. 并发拉取 episode 内全部文件（大小文件分槽调度，小文件不抢占大文件顺序流槽位）
	fileCtx, fileCancel := context.WithCancel(ctx)
	defer fileCancel()

	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex
	var actualTotal atomic.Int64

	recordErr := func(e error) {
		if e == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
			fileCancel()
		}
		errMu.Unlock()
	}

	largeSem := opts.LargeFileSem
	if largeSem == nil {
		largeSem = newDynamicSemaphore(4)
	}
	smallSem := opts.SmallFileSem
	if smallSem == nil {
		smallSem = largeSem
	}

	dispatchList := func(list []RemoteObjectInfo, sem *dynamicSemaphore) {
		for _, o := range list {
			if fileCtx.Err() != nil {
				break
			}
			rel := strings.TrimPrefix(o.Key, item.MinioPrefix)
			rel = disk.SanitizeObjectRelPath(rel)
			if rel == "" {
				rel = disk.SanitizePathSegment(filepath.Base(o.Key), 120)
			}
			dstFile := filepath.Join(stagingDir, rel)

			if err := sem.Acquire(fileCtx); err != nil {
				break
			}

			wg.Add(1)
			objCopy := o
			activeSem := sem
			go func() {
				defer wg.Done()
				defer activeSem.Release()
				if opts.OnFileActive != nil {
					opts.OnFileActive(1)
					defer opts.OnFileActive(-1)
				}
				written, dlErr := downloadSingleFileWithRetry(fileCtx, opts, item.Bucket, objCopy.Key, objCopy.Size, objCopy.ETag, dstFile)
				if dlErr != nil {
					recordErr(dlErr)
					return
				}
				actualTotal.Add(written)
			}()
		}
	}

	if smallSem == largeSem {
		dispatchList(objs, largeSem)
	} else {
		// 拆分大小文件切片并双协程并行派发，防止末尾小文件被 largeSem 阻塞形成队头等待
		threshold := opts.effectiveTuning().SmallFileThresholdBytes
		if threshold <= 0 {
			threshold = 4 * 1024 * 1024
		}
		var largeObjs []RemoteObjectInfo
		var smallObjs []RemoteObjectInfo
		for _, o := range objs {
			if o.Size < threshold {
				smallObjs = append(smallObjs, o)
			} else {
				largeObjs = append(largeObjs, o)
			}
		}

		var dispatchWG sync.WaitGroup
		if len(largeObjs) > 0 {
			dispatchWG.Add(1)
			go func() {
				defer dispatchWG.Done()
				dispatchList(largeObjs, largeSem)
			}()
		}
		if len(smallObjs) > 0 {
			dispatchWG.Add(1)
			go func() {
				defer dispatchWG.Done()
				dispatchList(smallObjs, smallSem)
			}()
		}
		// 必须先等派发协程全部完成 wg.Add，再调用 wg.Wait 避免竞态
		dispatchWG.Wait()
	}

	wg.Wait()
	if firstErr != nil {
		return EpisodeTransferResult{}, firstErr
	}
	if ctx.Err() != nil {
		return EpisodeTransferResult{}, ctx.Err()
	}

	// 6. 同盘原子 Rename 到正式目录（Windows 遇杀毒/索引锁自动指数退避重试）
	finalRel := strings.TrimSpace(item.LocalRelPath)
	if finalRel == "" {
		finalRel = disk.ResolveLocalTarget(disk.LocalTargetInput{
			HasParentDir: item.ParentDir != "",
			ParentDir:    item.ParentDir,
			FolderName:   item.FolderName,
			TaskGroup:    item.TaskGroup,
			EpisodeID:    item.EpisodeID,
			MinioPrefix:  item.MinioPrefix,
		}).LocalRelPath
	}
	finalDir := filepath.Join(opts.DataRoot, filepath.FromSlash(finalRel))
	if err := os.MkdirAll(disk.ToOSSafePath(filepath.Dir(finalDir)), 0o755); err != nil {
		return EpisodeTransferResult{}, fmt.Errorf("创建正式父目录失败: %w", err)
	}

	// 若正式目录已有旧数据残余（如重跑同批次），先移入 .staging/_old_<ts> 再原子替换
	if _, statErr := os.Stat(disk.ToOSSafePath(finalDir)); statErr == nil {
		oldTrash := filepath.Join(opts.DataRoot, ".staging", safeRun, fmt.Sprintf("_old_%s_%d", stagingLeaf, time.Now().UnixNano()))
		if rErr := disk.RenameWithRetry(finalDir, oldTrash); rErr != nil {
			return EpisodeTransferResult{}, fmt.Errorf("腾挪旧目录失败: %w", rErr)
		}
		defer func() { _ = os.RemoveAll(disk.ToOSSafePath(oldTrash)) }()
	}

	if err := disk.RenameWithRetry(stagingDir, finalDir); err != nil {
		return EpisodeTransferResult{}, fmt.Errorf("原子提交正式目录失败(%s -> %s): %w", stagingDir, finalDir, err)
	}
	committed = true

	return EpisodeTransferResult{
		SkippedEmpty: false,
		FileCount:    len(objs),
		ActualBytes:  actualTotal.Load(),
	}, nil
}

// downloadSingleFileWithRetry 下载单个文件（网络抖动最多重试 MaxRetries 次，物理掉盘/满盘立即上抛）。
func downloadSingleFileWithRetry(
	ctx context.Context,
	opts EpisodeTransferOptions,
	bucket, key string,
	expectedSize int64,
	etag string,
	dstFile string,
) (int64, error) {
	maxRetries := opts.effectiveTuning().MaxRetries
	if maxRetries < 0 {
		maxRetries = 3
	}

	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if attempt > 0 {
			backoff := time.Duration(attempt) * 800 * time.Millisecond
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}

		attemptOpts := opts
		var attemptReported atomic.Int64
		if opts.OnBytes != nil {
			outerOnBytes := opts.OnBytes
			attemptOpts.OnBytes = func(delta int64) {
				if delta == 0 {
					return
				}
				attemptReported.Add(delta)
				outerOnBytes(delta)
			}
		}

		curTuning := attemptOpts.effectiveTuning()
		attemptOpts.Tuning = curTuning

		var written int64
		var err error
		if opts.SerialWriter != nil {
			// 单盘大内存有界缓冲 + 串行顺序写模式：多连接从 MinIO 并发拉取，由单盘独占写协程按大块顺序落盘
			written, err = downloadStreamSerialBuffered(ctx, attemptOpts, bucket, key, expectedSize, etag, dstFile)
		} else if curTuning.EnableMultiRange &&
			expectedSize >= curTuning.MultiRangeThresholdBytes &&
			curTuning.MultiRangeParts > 1 &&
			!isSinglePartMD5ETag(etag) {
			// 大文件可选多 Range 分段并发 WriteAt（预分配后并发写不同偏移）
			written, err = downloadMultiRangeFile(ctx, attemptOpts, bucket, key, expectedSize, dstFile)
		} else {
			written, err = downloadStreamSequential(ctx, attemptOpts, bucket, key, expectedSize, etag, dstFile)
		}
		if err == nil {
			return written, nil
		}
		// 单次尝试失败时立即回滚本次写入的有效进度字节，避免重试累加导致进度超过 100%
		if opts.OnBytes != nil {
			if rep := attemptReported.Swap(0); rep > 0 {
				opts.OnBytes(-rep)
			}
		}
		lastErr = err

		// 检查是否磁盘级故障（满盘或掉盘），立即中止重试交由上层状态机处理
		mountOK := disk.CheckMountIntegrity(opts.MountPoint, opts.ExpectedDev) == nil
		kind := ClassifyTransferError(err, mountOK)
		if kind == FaultDiskFull || kind == FaultDiskOffline {
			return 0, err
		}
	}
	return 0, lastErr
}

// downloadStreamSerialBuffered 通过单盘有界内存缓冲池与独占串行写协程拉取并顺序落盘单个文件。
func downloadStreamSerialBuffered(
	ctx context.Context,
	opts EpisodeTransferOptions,
	bucket, key string,
	expectedSize int64,
	etag string,
	dstFile string,
) (int64, error) {
	obj, err := openMinioObjectStream(ctx, opts.MinioClient, bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return 0, wrapRemoteReadError("请求 MinIO 对象失败", key, err)
	}
	defer obj.Close()

	activeLargeConc := 4
	if opts.LargeFileSem != nil && opts.LargeFileSem.Limit() > 0 {
		activeLargeConc = opts.LargeFileSem.Limit()
	}
	return opts.SerialWriter.WriteFromReader(
		ctx, obj, key, expectedSize, etag, dstFile, opts.dirCache,
		opts.OnBytes, opts.effectiveTuning(), activeLargeConc,
	)
}

// downloadStreamSequential 单流顺序写（写缓冲池 + Linux 异步滑窗回写/页缓存释放 + io.TeeReader 零回读校验）。
func downloadStreamSequential(
	ctx context.Context,
	opts EpisodeTransferOptions,
	bucket, key string,
	expectedSize int64,
	etag string,
	dstFile string,
) (int64, error) {
	if err := ensureParentDir(dstFile, opts.dirCache); err != nil {
		return 0, err
	}

	obj, err := openMinioObjectStream(ctx, opts.MinioClient, bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return 0, wrapRemoteReadError("请求 MinIO 对象失败", key, err)
	}
	defer obj.Close()

	f, err := os.OpenFile(disk.ToOSSafePath(dstFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, fmt.Errorf("创建本地文件失败(%s): %w", dstFile, err)
	}

	// 大中型文件预分配连续空间（Linux 顺序流自动跳过 fallocate 以避免 XFS unwritten extent 转换开销）
	if expectedSize >= preallocateThresholdBytes {
		_ = disk.PreallocateSequentialFile(f, expectedSize)
	}

	wb := disk.NewFileWriteback(f, disk.DefaultWritebackWindowBytes)
	defer wb.Close()
	bw, wbIdx := acquireBufWriter(wb, opts.Tuning.WriteBufferBytes, expectedSize)
	defer releaseBufWriter(bw, wbIdx)

	checkMD5 := isSinglePartMD5ETag(etag)
	var srcReader io.Reader = obj
	hasher := md5.New()
	if checkMD5 {
		// 使用 io.TeeReader 在流式写入的同时计算 MD5，实现零二次读盘校验
		srcReader = io.TeeReader(obj, hasher)
	}

	cBufPtr := acquireCopyBuf()
	defer releaseCopyBuf(cBufPtr)
	copyBuf := *cBufPtr

	var written int64
	for {
		n, rErr := srcReader.Read(copyBuf)
		if n > 0 {
			wn, wErr := bw.Write(copyBuf[:n])
			if wErr != nil {
				_ = f.Close()
				return written, fmt.Errorf("写入本地文件失败(%s): %w", dstFile, wErr)
			}
			written += int64(wn)
			if opts.OnBytes != nil {
				opts.OnBytes(int64(wn))
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			_ = f.Close()
			return written, wrapRemoteReadError("读取 MinIO 流失败", key, rErr)
		}
	}

	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return written, fmt.Errorf("刷新写缓冲失败(%s): %w", dstFile, err)
	}
	// 默认关闭逐文件 f.Sync()（依靠同盘 .staging + 原子 Rename 容错），避免高频刷盘抖动；按热更新配置决定是否刷盘
	didFsync := false
	if opts.effectiveTuning().EnableFileFsync {
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return written, fmt.Errorf("Sync 落盘失败(%s): %w", dstFile, err)
		}
		didFsync = true
	}
	// Linux 下触发尾部异步回写并释放已落盘页缓存，避免挤占同机读缓存或攒出大块脏页抖动
	wb.Finish(didFsync)
	if err := f.Close(); err != nil {
		return written, fmt.Errorf("关闭文件失败(%s): %w", dstFile, err)
	}

	if written != expectedSize {
		return written, fmt.Errorf("文件字节数校验失败(%s): 期望 %d，实际 %d", key, expectedSize, written)
	}
	if checkMD5 {
		gotHex := hex.EncodeToString(hasher.Sum(nil))
		if !strings.EqualFold(gotHex, etag) {
			return written, fmt.Errorf("单分片 ETag/MD5 校验失败(%s): 期望 %s，实际 %s", key, etag, gotHex)
		}
	}
	return written, nil
}

// downloadMultiRangeFile 针对超大文件启用多 Range 分段并发 WriteAt 写回预分配偏移。
func downloadMultiRangeFile(
	ctx context.Context,
	opts EpisodeTransferOptions,
	bucket, key string,
	expectedSize int64,
	dstFile string,
) (int64, error) {
	if err := ensureParentDir(dstFile, opts.dirCache); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(disk.ToOSSafePath(dstFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	_ = disk.PreallocateFile(f, expectedSize)

	parts := opts.Tuning.MultiRangeParts
	if parts < 2 {
		parts = 2
	}
	chunkSize := (expectedSize + int64(parts) - 1) / int64(parts)

	partCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	var totalWritten atomic.Int64

	for p := 0; p < parts; p++ {
		start := int64(p) * chunkSize
		if start >= expectedSize {
			break
		}
		end := start + chunkSize - 1
		if end >= expectedSize {
			end = expectedSize - 1
		}

		wg.Add(1)
		go func(rangeStart, rangeEnd int64) {
			defer wg.Done()
			getOpts := minio.GetObjectOptions{}
			if err := getOpts.SetRange(rangeStart, rangeEnd); err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				errMu.Unlock()
				return
			}
			obj, err := openMinioObjectStream(partCtx, opts.MinioClient, bucket, key, getOpts)
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = wrapRemoteReadError("请求 MinIO 分段对象失败", key, err)
					cancel()
				}
				errMu.Unlock()
				return
			}
			defer obj.Close()

			bufPtr := acquireCopyBuf()
			defer releaseCopyBuf(bufPtr)
			buf := *bufPtr

			offset := rangeStart
			for {
				n, rErr := obj.Read(buf)
				if n > 0 {
					wn, wErr := f.WriteAt(buf[:n], offset)
					if wErr != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = wErr
							cancel()
						}
						errMu.Unlock()
						return
					}
					offset += int64(wn)
					totalWritten.Add(int64(wn))
					if opts.OnBytes != nil {
						opts.OnBytes(int64(wn))
					}
				}
				if rErr != nil {
					if errors.Is(rErr, io.EOF) {
						break
					}
					errMu.Lock()
					if firstErr == nil {
						firstErr = wrapRemoteReadError("读取 MinIO 分段流失败", key, rErr)
						cancel()
					}
					errMu.Unlock()
					return
				}
			}
		}(start, end)
	}

	wg.Wait()
	if firstErr != nil {
		_ = f.Close()
		return totalWritten.Load(), firstErr
	}
	didFsync := false
	if opts.effectiveTuning().EnableFileFsync {
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return totalWritten.Load(), err
		}
		didFsync = true
	}
	disk.FinishFileWriteback(f, totalWritten.Load(), didFsync)
	if err := f.Close(); err != nil {
		return totalWritten.Load(), err
	}
	if totalWritten.Load() != expectedSize {
		return totalWritten.Load(), fmt.Errorf("多分段字节数校验失败(%s): 期望 %d，实际 %d", key, expectedSize, totalWritten.Load())
	}
	return totalWritten.Load(), nil
}

func ensureParentDir(dstFile string, dirCache *sync.Map) error {
	parent := filepath.Clean(filepath.Dir(dstFile))
	if dirCache != nil {
		if _, ok := dirCache.Load(parent); ok {
			return nil
		}
	}
	if err := os.MkdirAll(disk.ToOSSafePath(parent), 0o755); err != nil {
		return err
	}
	if dirCache != nil {
		dirCache.Store(parent, struct{}{})
	}
	return nil
}

// isSinglePartMD5ETag 判断对象 ETag 是否为标准 32 位单分片 MD5（非分段上传含 "-N" 后缀）。
func isSinglePartMD5ETag(etag string) bool {
	if len(etag) != 32 || strings.Contains(etag, "-") {
		return false
	}
	for i := 0; i < len(etag); i++ {
		c := etag[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}
