package minioext

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
)

// BucketCache 基于 TTL 的 MinIO 桶集合内存缓存，支撑高频动态多桶首段剥离。
type BucketCache struct {
	mu      sync.RWMutex
	ttl     time.Duration
	loaded  time.Time
	buckets map[string]struct{}
}

// NewBucketCache 创建指定 TTL 的桶名缓存。
func NewBucketCache(ttl time.Duration) *BucketCache {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &BucketCache{
		ttl:     ttl,
		buckets: make(map[string]struct{}),
	}
}

// SetBuckets 直接写入已知桶列表（便于测试或离线预热）。
func (b *BucketCache) SetBuckets(names []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	next := make(map[string]struct{}, len(names))
	for _, n := range names {
		if n != "" {
			next[n] = struct{}{}
		}
	}
	b.buckets = next
	b.loaded = time.Now()
}

// Invalidate 清空桶缓存。
func (b *BucketCache) Invalidate() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loaded = time.Time{}
	b.buckets = make(map[string]struct{})
}

// EnsureLoaded 仅在缓存过期或为空时触发一次 ListBuckets。
func (b *BucketCache) EnsureLoaded(ctx context.Context, cli *minio.Client) error {
	b.mu.RLock()
	valid := !b.loaded.IsZero() && time.Since(b.loaded) < b.ttl && len(b.buckets) > 0
	b.mu.RUnlock()
	if valid {
		return nil
	}
	_, err := b.Refresh(ctx, cli)
	return err
}

// Refresh 立即调用 MinIO ListBuckets 刷新缓存。
func (b *BucketCache) Refresh(ctx context.Context, cli *minio.Client) ([]string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	infos, err := cli.ListBuckets(reqCtx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(infos))
	next := make(map[string]struct{}, len(infos))
	for _, info := range infos {
		names = append(names, info.Name)
		next[info.Name] = struct{}{}
	}
	sort.Strings(names)

	b.mu.Lock()
	b.buckets = next
	b.loaded = time.Now()
	b.mu.Unlock()
	return names, nil
}

// HasBucket 判断给定桶名是否存在于 MinIO 已知桶集合中。
func (b *BucketCache) HasBucket(name string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	_, ok := b.buckets[name]
	return ok
}
