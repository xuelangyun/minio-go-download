package minioext

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"minio-downloader/internal/config"
	"minio-downloader/internal/model"
)

// Client 封装高吞吐 MinIO 客户端与桶名缓存，支持运行时热重建。
type Client struct {
	mu    sync.RWMutex
	cfg   model.MinioConnectionConfig
	raw   *minio.Client
	cache *BucketCache
}

// NewClient 创建 MinIO 扩展客户端容器。
func NewClient(cfg model.MinioConnectionConfig) *Client {
	config.NormalizeMinioConfig(&cfg)
	c := &Client{
		cfg:   cfg,
		cache: NewBucketCache(5 * time.Minute),
	}
	return c
}

// NewHighThroughputTransport 创建面向局域网 400MB/s 极速下载调优的 HTTP Transport。
func NewHighThroughputTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     false,
		DisableCompression:    true, // 视频与 mcap 为二进制/已压缩流，禁用 gzip 节省 CPU
		MaxIdleConns:          512,
		MaxIdleConnsPerHost:   256,
		MaxConnsPerHost:       256,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ReadBufferSize:        512 * 1024,
		WriteBufferSize:       512 * 1024,
	}
}

// Raw 获取底层 minio.Client 实例，必要时按当前配置懒加载。
func (c *Client) Raw() (*minio.Client, error) {
	c.mu.RLock()
	if c.raw != nil {
		r := c.raw
		c.mu.RUnlock()
		return r, nil
	}
	cfg := c.cfg
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.raw != nil {
		return c.raw, nil
	}
	cli, err := buildMinioClient(cfg)
	if err != nil {
		return nil, err
	}
	c.raw = cli
	return cli, nil
}

// Core 获取底层 minio.Core 实例（直读原生响应流，绕过高级 Client.GetObject 中转协程与逐次 Read 加锁）。
func (c *Client) Core() (*minio.Core, error) {
	raw, err := c.Raw()
	if err != nil {
		return nil, err
	}
	return &minio.Core{Client: raw}, nil
}

// Reconfigure 替换 MinIO 配置并清空桶缓存与旧客户端。
func (c *Client) Reconfigure(cfg model.MinioConnectionConfig) {
	config.NormalizeMinioConfig(&cfg)
	c.mu.Lock()
	c.cfg = cfg
	c.raw = nil
	c.mu.Unlock()
	c.cache.Invalidate()
}

// BucketLookup 返回具备自动刷新能力的桶名查找器。
func (c *Client) BucketLookup(ctx context.Context) BucketLookup {
	cli, err := c.Raw()
	if err == nil {
		_ = c.cache.EnsureLoaded(ctx, cli)
	}
	return c.cache
}

// RefreshBuckets 主动刷新 MinIO 可见桶列表并返回。
func (c *Client) RefreshBuckets(ctx context.Context) ([]string, error) {
	cli, err := c.Raw()
	if err != nil {
		return nil, err
	}
	return c.cache.Refresh(ctx, cli)
}

// TestConnection 独立测试给定 MinIO 配置并列举可见桶列表。
func TestConnection(ctx context.Context, cfg model.MinioConnectionConfig) model.MinioTestResult {
	start := time.Now()
	config.NormalizeMinioConfig(&cfg)
	testCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cli, err := buildMinioClient(cfg)
	if err != nil {
		return model.MinioTestResult{
			OK:        false,
			LatencyMs: time.Since(start).Milliseconds(),
			Buckets:   []string{},
			Error:     err.Error(),
		}
	}

	infos, err := cli.ListBuckets(testCtx)
	if err != nil {
		return model.MinioTestResult{
			OK:        false,
			LatencyMs: time.Since(start).Milliseconds(),
			Buckets:   []string{},
			Error:     fmt.Sprintf("列举 MinIO 桶失败: %v", err),
		}
	}
	names := make([]string, 0, len(infos))
	for _, info := range infos {
		names = append(names, info.Name)
	}
	sort.Strings(names)
	return model.MinioTestResult{
		OK:        true,
		LatencyMs: time.Since(start).Milliseconds(),
		Buckets:   names,
	}
}

// buildMinioClient 构造带高吞吐 Transport 的 minio.Client。
func buildMinioClient(cfg model.MinioConnectionConfig) (*minio.Client, error) {
	if cfg.Endpoint == "" {
		return nil, fmt.Errorf("MinIO endpoint 不能为空")
	}
	return minio.New(cfg.Endpoint, &minio.Options{
		Creds:     credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:    cfg.UseSSL,
		Region:    cfg.Region,
		Transport: NewHighThroughputTransport(),
	})
}
