package config

import (
	"context"
	"os"
	"path/filepath"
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

func TestLoadFromFileAndRuntimeUpdate(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	yamlContent := `
server:
  port: 9090
minio:
  endpoint: "http://10.20.100.10:9000/"
`
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o644); err != nil {
		t.Fatalf("写入临时配置失败: %v", err)
	}

	cfg, err := LoadFromFile(cfgPath)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if cfg.Server.Port != 9090 {
		t.Fatalf("期望端口 9090，实际 %d", cfg.Server.Port)
	}
	if cfg.MinIO.Endpoint != "10.20.100.10:9000" || cfg.MinIO.UseSSL {
		t.Fatalf("MinIO 地址规范化异常: %+v", cfg.MinIO)
	}

	store := &memSettingsStore{data: map[string]string{}}
	rm, err := NewRuntimeManager(context.Background(), cfg, store)
	if err != nil {
		t.Fatalf("初始化 RuntimeManager 失败: %v", err)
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
}
