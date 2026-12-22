package pg

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"minio-downloader/internal/model"
)

// Client 管理可热重建的 PostgreSQL pgx 连接池。
type Client struct {
	mu   sync.RWMutex
	cfg  model.PgConnectionConfig
	pool *pgxpool.Pool
}

// NewClient 创建 PG 客户端容器（支持延迟连接与热更新重连）。
func NewClient(cfg model.PgConnectionConfig) *Client {
	return &Client{cfg: cfg}
}

// BuildConnString 按强类型配置组装 PostgreSQL 连接串。
func BuildConnString(cfg model.PgConnectionConfig) string {
	sslMode := strings.TrimSpace(cfg.SSLMode)
	if sslMode == "" {
		sslMode = "disable"
	}
	port := cfg.Port
	if port <= 0 {
		port = 5432
	}
	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(cfg.User, cfg.Password),
		Host:   net.JoinHostPort(cfg.Host, strconv.Itoa(port)),
		Path:   "/" + cfg.Database,
	}
	q := u.Query()
	q.Set("sslmode", sslMode)
	u.RawQuery = q.Encode()
	return u.String()
}

// Pool 获取当前可用连接池，必要时按当前配置懒加载创建。
func (c *Client) Pool(ctx context.Context) (*pgxpool.Pool, error) {
	c.mu.RLock()
	if c.pool != nil {
		p := c.pool
		c.mu.RUnlock()
		return p, nil
	}
	cfg := c.cfg
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pool != nil {
		return c.pool, nil
	}
	pool, err := newPool(ctx, cfg)
	if err != nil {
		return nil, err
	}
	c.pool = pool
	return pool, nil
}

// Reconfigure 替换 PG 连接配置并关闭旧连接池（下次请求时按新配置建立）。
func (c *Client) Reconfigure(cfg model.PgConnectionConfig) {
	c.mu.Lock()
	old := c.pool
	c.cfg = cfg
	c.pool = nil
	c.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

// Close 释放连接池资源。
func (c *Client) Close() {
	c.mu.Lock()
	old := c.pool
	c.pool = nil
	c.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

// TestConnection 独立测试给定 PG 配置的连通性与只读事务能力。
func TestConnection(ctx context.Context, cfg model.PgConnectionConfig) model.ConnectionTestResult {
	start := time.Now()
	testCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	pool, err := newPool(testCtx, cfg)
	if err != nil {
		return model.ConnectionTestResult{
			OK:        false,
			LatencyMs: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		}
	}
	defer pool.Close()

	var version string
	if err := pool.QueryRow(testCtx, "SELECT version()").Scan(&version); err != nil {
		return model.ConnectionTestResult{
			OK:        false,
			LatencyMs: time.Since(start).Milliseconds(),
			Error:     fmt.Sprintf("查询数据库版本失败: %v", err),
		}
	}

	readOnlyOK := false
	tx, err := pool.BeginTx(testCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err == nil {
		var one int
		if qErr := tx.QueryRow(testCtx, "SELECT 1").Scan(&one); qErr == nil && one == 1 {
			readOnlyOK = true
		}
		_ = tx.Rollback(testCtx)
	}

	return model.ConnectionTestResult{
		OK:            true,
		LatencyMs:     time.Since(start).Milliseconds(),
		ServerVersion: version,
		ReadOnlyOK:    readOnlyOK,
	}
}

// BeginReadOnlyTx 开启带 statement_timeout 保护的 PG 只读事务（SQL 工作台红线）。
func (c *Client) BeginReadOnlyTx(ctx context.Context, timeoutSec int) (pgx.Tx, error) {
	pool, err := c.Pool(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("开启只读事务失败: %w", err)
	}
	if timeoutSec <= 0 {
		timeoutSec = 30
	}
	// SET LOCAL 仅作用于当前事务，防止长查询拖垮源库
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = '%ds'", timeoutSec)); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("设置 statement_timeout 失败: %w", err)
	}
	return tx, nil
}

// newPool 按连接配置创建 pgxpool 连接池。
func newPool(ctx context.Context, cfg model.PgConnectionConfig) (*pgxpool.Pool, error) {
	poolCfg, err := pgxpool.ParseConfig(BuildConnString(cfg))
	if err != nil {
		return nil, fmt.Errorf("解析 PG 连接串失败: %w", err)
	}
	maxConns := cfg.MaxConns
	if maxConns <= 0 {
		maxConns = 10
	}
	poolCfg.MaxConns = maxConns
	poolCfg.MinConns = 0
	poolCfg.MaxConnIdleTime = 5 * time.Minute
	poolCfg.ConnConfig.ConnectTimeout = 8 * time.Second

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("初始化 PG 连接池失败: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("连接 PostgreSQL 失败: %w", err)
	}
	return pool, nil
}
