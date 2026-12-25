package downloader

import (
	"context"
	"strings"
	"sync"
)

// episodePrefetchTarget 描述待异步预列举的单条 Episode 目标前缀。
type episodePrefetchTarget struct {
	ItemID      int64  // 下载运行明细 ID
	Bucket      string // MinIO 桶名
	MinioPrefix string // MinIO 对象前缀
}

// episodeListFunc 定义单条 Episode 前缀对象列举回调类型。
type episodeListFunc func(ctx context.Context, bucket, prefix string) ([]RemoteObjectInfo, error)

// episodePrefetchEntry 保存单条 Episode 的单飞预列举状态与结果。
type episodePrefetchEntry struct {
	target episodePrefetchTarget // 目标前缀信息
	done   chan struct{}         // 列举结束关闭信号
	objs   []RemoteObjectInfo    // 预列举成功的对象清单
	ok     bool                  // 是否列举成功（失败时为 false，消费方自动回退同步列举）
}

// episodePrefetcher 提供有界并发的后台预列举缓存器，将 ListObjectsV2 延迟移出下载并发槽位。
type episodePrefetcher struct {
	ctx        context.Context
	cancel     context.CancelFunc
	listFn     episodeListFunc
	maxEntries int
	workCh     chan *episodePrefetchEntry
	wg         sync.WaitGroup

	mu      sync.Mutex
	closed  bool
	entries map[int64]*episodePrefetchEntry
	order   []int64 // 仅记录入队顺序，用于满额时 FIFO 淘汰已完成条目
}

// newEpisodePrefetcher 创建并启动指定并发数的后台预列举池（parentCtx 取消时自动终止全部协程）。
func newEpisodePrefetcher(parentCtx context.Context, workers int, maxEntries int, listFn episodeListFunc) *episodePrefetcher {
	if workers < 1 {
		workers = 2
	}
	if maxEntries < 8 {
		maxEntries = 32
	}
	ctx, cancel := context.WithCancel(parentCtx)
	p := &episodePrefetcher{
		ctx:        ctx,
		cancel:     cancel,
		listFn:     listFn,
		maxEntries: maxEntries,
		workCh:     make(chan *episodePrefetchEntry, maxEntries),
		entries:    make(map[int64]*episodePrefetchEntry, maxEntries),
		order:      make([]int64, 0, maxEntries),
	}
	if listFn == nil {
		return p
	}
	for i := 0; i < workers; i++ {
		p.wg.Add(1)
		go p.workerLoop()
	}
	return p
}

// workerLoop 从有界通道消费预列举任务，成功写入结果，失败则清除缓存条目避免污染重试。
func (p *episodePrefetcher) workerLoop() {
	defer p.wg.Done()
	for {
		select {
		case <-p.ctx.Done():
			return
		case ent := <-p.workCh:
			if ent == nil {
				return
			}
			objs, err := p.listFn(p.ctx, ent.target.Bucket, ent.target.MinioPrefix)
			p.mu.Lock()
			if err == nil && p.ctx.Err() == nil && !p.closed {
				ent.objs = objs
				ent.ok = true
			} else {
				// 失败或取消时不保留错误缓存，消费方自动回退同步列举与标准错误分类
				if cur, exists := p.entries[ent.target.ItemID]; exists && cur == ent {
					delete(p.entries, ent.target.ItemID)
				}
			}
			close(ent.done)
			p.mu.Unlock()
		}
	}
}

// Submit 非阻塞投递队头候选目标进行后台预列举（跳过空桶名与重复 ID，队满不阻塞调度主循环）。
func (p *episodePrefetcher) Submit(targets []episodePrefetchTarget) {
	if p == nil || p.listFn == nil || len(targets) == 0 {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.ctx.Err() != nil {
		return
	}

	for _, t := range targets {
		if t.ItemID <= 0 || strings.TrimSpace(t.Bucket) == "" {
			continue
		}
		if _, dup := p.entries[t.ItemID]; dup {
			continue
		}
		if len(p.entries) >= p.maxEntries {
			p.evictCompletedLocked(targets)
			if len(p.entries) >= p.maxEntries {
				return
			}
		}
		ent := &episodePrefetchEntry{
			target: t,
			done:   make(chan struct{}),
		}
		select {
		case p.workCh <- ent:
			p.entries[t.ItemID] = ent
			p.order = append(p.order, t.ItemID)
		default:
			// 队列已满直接放弃本次预取，绝不阻塞 DiskWorker 主事件循环
			return
		}
	}
}

// evictCompletedLocked 在持有 p.mu 时按 FIFO 顺序淘汰已完成且不在当前前瞻窗口内的缓存条目。
func (p *episodePrefetcher) evictCompletedLocked(keepTargets []episodePrefetchTarget) {
	kept := p.order[:0]
	for _, id := range p.order {
		ent, exists := p.entries[id]
		if !exists {
			continue
		}
		inWindow := false
		for _, kt := range keepTargets {
			if kt.ItemID == id {
				inWindow = true
				break
			}
		}
		if !inWindow && isPrefetchDone(ent.done) {
			delete(p.entries, id)
			continue
		}
		kept = append(kept, id)
	}
	p.order = kept
}

// isPrefetchDone 非阻塞检查预列举任务是否已完成。
func isPrefetchDone(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// Take 取出并释放指定 itemID 的预列举结果（若正在列举则等待完成或 ctx 取消）；未命中或失败时返回 (nil, false)。
func (p *episodePrefetcher) Take(ctx context.Context, itemID int64) ([]RemoteObjectInfo, bool) {
	if p == nil || itemID <= 0 {
		return nil, false
	}
	p.mu.Lock()
	ent, ok := p.entries[itemID]
	if ok {
		delete(p.entries, itemID)
	}
	p.mu.Unlock()
	if !ok {
		return nil, false
	}

	select {
	case <-ent.done:
		if !ent.ok {
			return nil, false
		}
		return ent.objs, true
	case <-ctx.Done():
		return nil, false
	}
}

// Close 幂等停止后台预列举池、取消在途请求并清空缓存等待全部协程退出。
func (p *episodePrefetcher) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		p.wg.Wait()
		return
	}
	p.closed = true
	clear(p.entries)
	p.order = p.order[:0]
	p.mu.Unlock()

	p.cancel()
	p.wg.Wait()
}
