package config

import (
	"errors"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"minio-downloader/internal/model"
)

// MaskPlaceholder 敏感凭证脱敏展示占位符。
const MaskPlaceholder = "******"

// AppConfig 系统完整启动配置结构。
type AppConfig struct {
	Server         model.ServerConfig          `yaml:"server"`          // HTTP 服务与数据目录配置
	PG             model.PgConnectionConfig    `yaml:"pg"`              // PostgreSQL 连接配置
	MinIO          model.MinioConnectionConfig `yaml:"minio"`           // MinIO 连接配置
	DownloadTuning model.DownloadTuningConfig  `yaml:"download_tuning"` // 全局下载调优配置
}

// DefaultConfig 返回内建默认配置（与实测环境对齐）。
func DefaultConfig() AppConfig {
	return AppConfig{
		Server: model.ServerConfig{
			Host:    "0.0.0.0",
			Port:    8080,
			DataDir: ".",
		},
		PG: model.PgConnectionConfig{
			Host:     "10.20.100.10",
			Port:     5432,
			Database: "minio_event",
			User:     "postgres",
			Password: "postgres@123",
			SSLMode:  "disable",
			MaxConns: 10,
		},
		MinIO: model.MinioConnectionConfig{
			Endpoint:  "10.20.100.10:9000",
			AccessKey: "minioadmin",
			SecretKey: "minioadmin@123",
			UseSSL:    false,
			Region:    "",
		},
		DownloadTuning: model.DownloadTuningConfig{
			DefaultReserveBytes:      5 * 1024 * 1024 * 1024,
			DefaultDiskConcurrency:   3,
			DefaultDisconnectWaitSec: 30,
			EnableMultiRange:         false,
			MultiRangeThresholdBytes: 64 * 1024 * 1024,
			MultiRangeParts:          2,
			WriteBufferBytes:         4 * 1024 * 1024,
			MaxRetries:               3,
		},
	}
}

// LoadFromFile 读取 config.yaml 并与默认值合并；文件不存在时直接返回默认配置。
func LoadFromFile(path string) (AppConfig, error) {
	cfg := DefaultConfig()
	if strings.TrimSpace(path) == "" {
		return cfg, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return cfg, err
	}
	NormalizeConfig(&cfg)
	return cfg, nil
}

// NormalizeConfig 校验并修正配置边界值与默认值。
func NormalizeConfig(cfg *AppConfig) {
	def := DefaultConfig()
	if strings.TrimSpace(cfg.Server.Host) == "" {
		cfg.Server.Host = def.Server.Host
	}
	if cfg.Server.Port <= 0 || cfg.Server.Port > 65535 {
		cfg.Server.Port = def.Server.Port
	}
	if strings.TrimSpace(cfg.Server.DataDir) == "" {
		cfg.Server.DataDir = def.Server.DataDir
	}
	if cfg.PG.Port <= 0 {
		cfg.PG.Port = def.PG.Port
	}
	if strings.TrimSpace(cfg.PG.SSLMode) == "" {
		cfg.PG.SSLMode = def.PG.SSLMode
	}
	if cfg.PG.MaxConns <= 0 {
		cfg.PG.MaxConns = def.PG.MaxConns
	}
	NormalizeMinioConfig(&cfg.MinIO)
	NormalizeTuningConfig(&cfg.DownloadTuning)
}

// NormalizeMinioConfig 规范化 MinIO 地址协议头与 SSL 标记。
func NormalizeMinioConfig(m *model.MinioConnectionConfig) {
	ep := strings.TrimSpace(m.Endpoint)
	if strings.HasPrefix(strings.ToLower(ep), "https://") {
		m.UseSSL = true
		ep = strings.TrimPrefix(ep, "https://")
		ep = strings.TrimPrefix(ep, "HTTPS://")
	} else if strings.HasPrefix(strings.ToLower(ep), "http://") {
		m.UseSSL = false
		ep = strings.TrimPrefix(ep, "http://")
		ep = strings.TrimPrefix(ep, "HTTP://")
	}
	m.Endpoint = strings.TrimRight(ep, "/")
}

// NormalizeTuningConfig 校验并约束下载调优参数在安全范围内。
func NormalizeTuningConfig(t *model.DownloadTuningConfig) {
	def := DefaultConfig().DownloadTuning
	if t.DefaultReserveBytes < 0 {
		t.DefaultReserveBytes = def.DefaultReserveBytes
	}
	if t.DefaultDiskConcurrency < 1 {
		t.DefaultDiskConcurrency = def.DefaultDiskConcurrency
	} else if t.DefaultDiskConcurrency > 6 {
		t.DefaultDiskConcurrency = 6
	}
	if t.DefaultDisconnectWaitSec < -1 {
		t.DefaultDisconnectWaitSec = def.DefaultDisconnectWaitSec
	}
	if t.MultiRangeThresholdBytes <= 0 {
		t.MultiRangeThresholdBytes = def.MultiRangeThresholdBytes
	}
	if t.MultiRangeParts < 1 {
		t.MultiRangeParts = def.MultiRangeParts
	} else if t.MultiRangeParts > 8 {
		t.MultiRangeParts = 8
	}
	if t.WriteBufferBytes < 256*1024 {
		t.WriteBufferBytes = def.WriteBufferBytes
	}
	if t.MaxRetries < 0 {
		t.MaxRetries = def.MaxRetries
	}
}
