package config

import (
	"context"
	"testing"

	"minio-downloader/internal/model"
)

type memSettingsStore struct {
	data map[string]string
}

func (s *memSettingsStore) GetSetting(_ context.Context, key string) (string, bool, error) {
	v, ok := s.data[key]
	return v, ok, nil
}

func (s *memSettingsStore) UpsertSetting(_ context.Context, key string, value string) error {
	s.data[key] = value
	return nil
}

func TestSQLiteSeedAndRuntimeUpdate(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MinIO.Endpoint = "http://10.20.100.10:9000/"
	NormalizeConfig(&cfg)
	if cfg.MinIO.Endpoint != "10.20.100.10:9000" || cfg.MinIO.UseSSL {
		t.Fatalf("MinIO 地址规范化异常: %+v", cfg.MinIO)
	}

	store := &memSettingsStore{data: map[string]string{}}
	rm, err := NewRuntimeManager(context.Background(), cfg, store)
	if err != nil {
		t.Fatalf("初始化 RuntimeManager 失败: %v", err)
	}

	// 首次初始化后，三组默认配置均应已持久化至 SQLite 存储
	for _, key := range []string{KeyPGConfig, KeyMinioConfig, KeyDownloadTuning} {
		if _, ok := store.data[key]; !ok {
			t.Fatalf("默认配置 %s 未自动写入存储", key)
		}
	}

	masked := rm.GetMaskedView()
	if masked.PG.Password != MaskPlaceholder || masked.MinIO.SecretKey != MaskPlaceholder {
		t.Fatalf("敏感密码未正确掩码: pg=%s minio=%s", masked.PG.Password, masked.MinIO.SecretKey)
	}

	req := model.UpdateSettingsRequest{
		PG:             masked.PG,
		MinIO:          masked.MinIO,
		DownloadTuning: masked.DownloadTuning,
	}
	req.PG.Host = "127.0.0.1"
	req.DownloadTuning.DefaultDiskConcurrency = 4

	updated, err := rm.Update(context.Background(), req)
	if err != nil {
		t.Fatalf("热更新配置失败: %v", err)
	}
	if updated.PG.Password != "postgres@123" {
		t.Fatalf("掩码提交不应覆盖原密码，实际=%s", updated.PG.Password)
	}
	if updated.PG.Host != "127.0.0.1" || updated.DownloadTuning.DefaultDiskConcurrency != 4 {
		t.Fatalf("配置更新未生效: %+v", updated)
	}

	// 模拟进程重启：重新用 DefaultConfig + 已有 store 构造，应以 SQLite 持久化的值为准
	rmRestarted, err := NewRuntimeManager(context.Background(), DefaultConfig(), store)
	if err != nil {
		t.Fatalf("重启加载配置失败: %v", err)
	}
	got := rmRestarted.Get()
	if got.PG.Host != "127.0.0.1" || got.DownloadTuning.DefaultDiskConcurrency != 4 {
		t.Fatalf("重启后未能从 SQLite 恢复配置: %+v", got)
	}
}
