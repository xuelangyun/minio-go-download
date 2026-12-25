package config

import (
	"strings"

	"minio-downloader/internal/model"
)

// MaskPlaceholder 敏感凭证脱敏展示占位符。
const MaskPlaceholder = "******"

// AppConfig 系统完整运行时配置结构（统一由 SQLite app_settings 持久化控制）。
type AppConfig struct {
	Server         model.ServerConfig          // HTTP 服务与数据目录配置
	PG             model.PgConnectionConfig    // PostgreSQL 连接配置
	MinIO          model.MinioConnectionConfig // MinIO 连接配置
	DownloadTuning model.DownloadTuningConfig  // 全局下载调优配置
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
			DefaultReserveBytes:       5 * 1024 * 1024 * 1024,
			DefaultDiskConcurrency:    4,
			EpisodeConcurrencyPerDisk: 2,
			SmallFileConcurrency:      6,
			SmallFileThresholdBytes:   4 * 1024 * 1024,
			EnableFileFsync:           false,
			DefaultDisconnectWaitSec:  30,
			EnableMultiRange:          false,
			MultiRangeThresholdBytes:  256 * 1024 * 1024,
			MultiRangeParts:           4,
			WriteBufferBytes:          8 * 1024 * 1024,
			MaxRetries:                5,
			SerialWriteMode:           model.SerialWriteModeAuto,
			DiskMemBufferMB:           1024,
			SerialFlushChunkMB:        32,
		},
	}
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

// NormalizeTuningConfig 校验并约束下载调优参数在安全范围内（零值自动补全默认值，兼容旧库升级）。
func NormalizeTuningConfig(t *model.DownloadTuningConfig) {
	def := DefaultConfig().DownloadTuning
	if t.DefaultReserveBytes < 0 {
		t.DefaultReserveBytes = def.DefaultReserveBytes
	}
	if t.DefaultDiskConcurrency < 1 {
		t.DefaultDiskConcurrency = def.DefaultDiskConcurrency
	} else if t.DefaultDiskConcurrency > 16 {
		t.DefaultDiskConcurrency = 16
	}
	if t.EpisodeConcurrencyPerDisk < 1 {
		t.EpisodeConcurrencyPerDisk = def.EpisodeConcurrencyPerDisk
	} else if t.EpisodeConcurrencyPerDisk > 16 {
		t.EpisodeConcurrencyPerDisk = 16
	}
	if t.SmallFileConcurrency < 1 {
		t.SmallFileConcurrency = def.SmallFileConcurrency
	} else if t.SmallFileConcurrency > 16 {
		t.SmallFileConcurrency = 16
	}
	if t.SmallFileThresholdBytes <= 0 {
		t.SmallFileThresholdBytes = def.SmallFileThresholdBytes
	} else if t.SmallFileThresholdBytes < 64*1024 {
		t.SmallFileThresholdBytes = 64 * 1024
	} else if t.SmallFileThresholdBytes > 64*1024*1024 {
		t.SmallFileThresholdBytes = 64 * 1024 * 1024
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
	} else if t.WriteBufferBytes > 64*1024*1024 {
		t.WriteBufferBytes = 64 * 1024 * 1024
	}
	if t.MaxRetries < 0 {
		t.MaxRetries = def.MaxRetries
	}
	mode := strings.ToLower(strings.TrimSpace(t.SerialWriteMode))
	switch mode {
	case model.SerialWriteModeAuto, model.SerialWriteModeOn, model.SerialWriteModeOff:
		t.SerialWriteMode = mode
	default:
		t.SerialWriteMode = def.SerialWriteMode
	}
	if t.DiskMemBufferMB <= 0 {
		t.DiskMemBufferMB = def.DiskMemBufferMB
	} else if t.DiskMemBufferMB < 128 {
		t.DiskMemBufferMB = 128
	} else if t.DiskMemBufferMB > 4096 {
		t.DiskMemBufferMB = 4096
	}
	if t.SerialFlushChunkMB <= 0 {
		t.SerialFlushChunkMB = def.SerialFlushChunkMB
	} else if t.SerialFlushChunkMB <= 16 {
		t.SerialFlushChunkMB = 16
	} else if t.SerialFlushChunkMB <= 32 {
		t.SerialFlushChunkMB = 32
	} else {
		t.SerialFlushChunkMB = 64
	}
}
