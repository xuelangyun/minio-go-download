package config

import (
	"context"
	"encoding/json"
	"strings"
	"sync"

	"minio-downloader/internal/model"
)

// SettingsStore 定义持久化运行时配置的存储抽象（由 SQLite 仓库实现）。
type SettingsStore interface {
	GetSetting(ctx context.Context, key string) (string, bool, error)
	UpsertSetting(ctx context.Context, key string, value string) error
}

// 配置存储键常量。
const (
	KeyPGConfig       = "pg_config"
	KeyMinioConfig    = "minio_config"
	KeyDownloadTuning = "download_tuning"
)

// RuntimeManager 线程安全的运行时配置热更新管理器。
type RuntimeManager struct {
	mu    sync.RWMutex
	cfg   AppConfig
	store SettingsStore
}

// NewRuntimeManager 创建运行时配置管理器，从 SQLite 加载配置并在首次启动时写入默认项。
func NewRuntimeManager(ctx context.Context, base AppConfig, store SettingsStore) (*RuntimeManager, error) {
	NormalizeConfig(&base)
	m := &RuntimeManager{
		cfg:   base,
		store: store,
	}
	if store != nil {
		if err := m.loadOrSeed(ctx); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// loadOrSeed 从 SQLite 读取已保存配置，若对应键尚不存在则自动落库默认值。
func (m *RuntimeManager) loadOrSeed(ctx context.Context) error {
	if raw, ok, err := m.store.GetSetting(ctx, KeyPGConfig); err != nil {
		return err
	} else if ok && strings.TrimSpace(raw) != "" {
		var pg model.PgConnectionConfig
		if err := json.Unmarshal([]byte(raw), &pg); err == nil {
			m.cfg.PG = pg
		}
	} else {
		if b, err := json.Marshal(m.cfg.PG); err != nil {
			return err
		} else if err := m.store.UpsertSetting(ctx, KeyPGConfig, string(b)); err != nil {
			return err
		}
	}

	if raw, ok, err := m.store.GetSetting(ctx, KeyMinioConfig); err != nil {
		return err
	} else if ok && strings.TrimSpace(raw) != "" {
		var mc model.MinioConnectionConfig
		if err := json.Unmarshal([]byte(raw), &mc); err == nil {
			m.cfg.MinIO = mc
		}
	} else {
		if b, err := json.Marshal(m.cfg.MinIO); err != nil {
			return err
		} else if err := m.store.UpsertSetting(ctx, KeyMinioConfig, string(b)); err != nil {
			return err
		}
	}

	if raw, ok, err := m.store.GetSetting(ctx, KeyDownloadTuning); err != nil {
		return err
	} else if ok && strings.TrimSpace(raw) != "" {
		var dt model.DownloadTuningConfig
		if err := json.Unmarshal([]byte(raw), &dt); err == nil {
			m.cfg.DownloadTuning = dt
		}
	} else {
		if b, err := json.Marshal(m.cfg.DownloadTuning); err != nil {
			return err
		} else if err := m.store.UpsertSetting(ctx, KeyDownloadTuning, string(b)); err != nil {
			return err
		}
	}

	NormalizeConfig(&m.cfg)
	return nil
}

// Get 获取当前完整运行时配置副本（含真实凭证，仅供后端内部使用）。
func (m *RuntimeManager) Get() AppConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

// GetMaskedView 获取脱敏后的运行时配置视图（供前端展示）。
func (m *RuntimeManager) GetMaskedView() model.RuntimeSettingsView {
	m.mu.RLock()
	defer m.mu.RUnlock()

	pg := m.cfg.PG
	if pg.Password != "" {
		pg.Password = MaskPlaceholder
	}
	mc := m.cfg.MinIO
	if mc.SecretKey != "" {
		mc.SecretKey = MaskPlaceholder
	}
	return model.RuntimeSettingsView{
		PG:             pg,
		MinIO:          mc,
		DownloadTuning: m.cfg.DownloadTuning,
	}
}

// ResolvePGConfig 解析测试请求中的 PG 配置（密码为空或占位符时自动沿用当前密码）。
func (m *RuntimeManager) ResolvePGConfig(in model.PgConnectionConfig) model.PgConnectionConfig {
	m.mu.RLock()
	cur := m.cfg.PG
	m.mu.RUnlock()

	if in.Password == "" || in.Password == MaskPlaceholder {
		in.Password = cur.Password
	}
	if in.Port <= 0 {
		in.Port = cur.Port
	}
	if strings.TrimSpace(in.SSLMode) == "" {
		in.SSLMode = cur.SSLMode
	}
	if in.MaxConns <= 0 {
		in.MaxConns = cur.MaxConns
	}
	return in
}

// ResolveMinioConfig 解析测试请求中的 MinIO 配置（密钥为空或占位符时沿用当前密钥）。
func (m *RuntimeManager) ResolveMinioConfig(in model.MinioConnectionConfig) model.MinioConnectionConfig {
	m.mu.RLock()
	cur := m.cfg.MinIO
	m.mu.RUnlock()

	if in.SecretKey == "" || in.SecretKey == MaskPlaceholder {
		in.SecretKey = cur.SecretKey
	}
	NormalizeMinioConfig(&in)
	return in
}

// Update 热更新配置并持久化到 SQLite app_settings。
func (m *RuntimeManager) Update(ctx context.Context, req model.UpdateSettingsRequest) (AppConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	next := m.cfg
	nextPG := req.PG
	if nextPG.Password == "" || nextPG.Password == MaskPlaceholder {
		nextPG.Password = m.cfg.PG.Password
	}
	nextMinIO := req.MinIO
	if nextMinIO.SecretKey == "" || nextMinIO.SecretKey == MaskPlaceholder {
		nextMinIO.SecretKey = m.cfg.MinIO.SecretKey
	}
	next.PG = nextPG
	next.MinIO = nextMinIO
	next.DownloadTuning = req.DownloadTuning
	NormalizeConfig(&next)

	if m.store != nil {
		if b, err := json.Marshal(next.PG); err != nil {
			return m.cfg, err
		} else if err := m.store.UpsertSetting(ctx, KeyPGConfig, string(b)); err != nil {
			return m.cfg, err
		}
		if b, err := json.Marshal(next.MinIO); err != nil {
			return m.cfg, err
		} else if err := m.store.UpsertSetting(ctx, KeyMinioConfig, string(b)); err != nil {
			return m.cfg, err
		}
		if b, err := json.Marshal(next.DownloadTuning); err != nil {
			return m.cfg, err
		} else if err := m.store.UpsertSetting(ctx, KeyDownloadTuning, string(b)); err != nil {
			return m.cfg, err
		}
	}

	m.cfg = next
	return m.cfg, nil
}

// UpdateDownloadTuning 仅热更新下载调优参数并持久化到 SQLite，不触碰 PG/MinIO 连接配置。
func (m *RuntimeManager) UpdateDownloadTuning(ctx context.Context, dt model.DownloadTuningConfig) (model.DownloadTuningConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	NormalizeTuningConfig(&dt)
	if m.store != nil {
		b, err := json.Marshal(dt)
		if err != nil {
			return m.cfg.DownloadTuning, err
		}
		if err := m.store.UpsertSetting(ctx, KeyDownloadTuning, string(b)); err != nil {
			return m.cfg.DownloadTuning, err
		}
	}
	m.cfg.DownloadTuning = dt
	return m.cfg.DownloadTuning, nil
}
