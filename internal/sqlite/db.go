package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Store 封装读写分离的纯 Go SQLite 连接池（WAL 模式防 SQLITE_BUSY）。
type Store struct {
	writeDB *sql.DB // 单连接写池，串行化事务写入
	readDB  *sql.DB // 多连接只读池，保障高频分页查询不阻塞写入
	dbPath  string  // 数据库文件路径
}

// Open 初始化 SQLite 读写连接池，自动建表并预置内置 SQL 模板。
func Open(ctx context.Context, dbPath string) (*Store, error) {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return nil, fmt.Errorf("创建数据库目录失败: %w", err)
	}

	writeDSN := fmt.Sprintf("file:%s?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)", filepath.ToSlash(absPath))
	writeDB, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 写连接失败: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)

	if err := applyWritePragmas(ctx, writeDB); err != nil {
		_ = writeDB.Close()
		return nil, err
	}

	s := &Store{
		writeDB: writeDB,
		dbPath:  absPath,
	}

	if err := s.migrate(ctx); err != nil {
		_ = writeDB.Close()
		return nil, err
	}

	readDSN := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=query_only(ON)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)", filepath.ToSlash(absPath))
	readDB, err := sql.Open("sqlite", readDSN)
	if err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("打开 SQLite 读连接失败: %w", err)
	}
	readDB.SetMaxOpenConns(4)
	readDB.SetMaxIdleConns(4)
	readDB.SetConnMaxLifetime(0)
	if err := readDB.PingContext(ctx); err != nil {
		_ = readDB.Close()
		_ = writeDB.Close()
		return nil, fmt.Errorf("SQLite 读连接探针失败: %w", err)
	}
	s.readDB = readDB
	return s, nil
}

// applyWritePragmas 显式执行 WAL、增量空间回收与并发保护 PRAGMA。
func applyWritePragmas(ctx context.Context, db *sql.DB) error {
	pragmas := []string{
		"PRAGMA auto_vacuum = INCREMENTAL;",
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA busy_timeout = 10000;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA temp_store = MEMORY;",
		"PRAGMA cache_size = -65536;",
	}
	for _, stmt := range pragmas {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("执行 %s 失败: %w", stmt, err)
		}
	}
	return nil
}

// Close 优雅关闭 SQLite 读写连接池。
func (s *Store) Close() error {
	var firstErr error
	if s.readDB != nil {
		if err := s.readDB.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.writeDB != nil {
		// 所有只读连接已关闭，退出前尽力执行 TRUNCATE WAL checkpoint 将事务日志安全刷回主库文件
		_, _ = s.writeDB.Exec("PRAGMA wal_checkpoint(TRUNCATE);")
		if err := s.writeDB.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// nowRFC3339 返回当前 RFC3339 格式时间字符串。
func nowRFC3339() string {
	return time.Now().Format(time.RFC3339)
}

// boolToInt 将布尔值转换为 SQLite 整型标记。
func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
