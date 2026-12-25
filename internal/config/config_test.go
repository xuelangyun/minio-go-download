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

	// 验证仅热更新下载调优参数（含新字段）不影响既有 PG/MinIO 配置
	dt := got.DownloadTuning
	dt.EpisodeConcurrencyPerDisk = 3
	dt.SmallFileConcurrency = 8
	dt.SmallFileThresholdBytes = 2 * 1024 * 1024
	dt.EnableFileFsync = true
	updatedDT, err := rmRestarted.UpdateDownloadTuning(context.Background(), dt)
	if err != nil {
		t.Fatalf("UpdateDownloadTuning 失败: %v", err)
	}
	if updatedDT.EpisodeConcurrencyPerDisk != 3 || updatedDT.SmallFileConcurrency != 8 || !updatedDT.EnableFileFsync {
		t.Fatalf("下载调优热更新值异常: %+v", updatedDT)
	}
	if rmRestarted.Get().PG.Host != "127.0.0.1" || rmRestarted.Get().PG.Password != "postgres@123" {
		t.Fatalf("仅更新下载调优不应影响 PG 配置")
	}

	// 验证旧库升级兼容：SQLite 中缺少新增调优字段时自动补全合理默认值
	legacyStore := &memSettingsStore{
		data: map[string]string{
			KeyDownloadTuning: `{"default_reserve_bytes":5368709120,"default_disk_concurrency":3,"default_disconnect_wait_sec":30,"enable_multi_range":false,"multi_range_threshold_bytes":268435456,"multi_range_parts":4,"write_buffer_bytes":8388608,"max_retries":5}`,
		},
	}
	rmLegacy, err := NewRuntimeManager(context.Background(), DefaultConfig(), legacyStore)
	if err != nil {
		t.Fatalf("旧配置升级加载失败: %v", err)
	}
	ldt := rmLegacy.Get().DownloadTuning
	if ldt.EpisodeConcurrencyPerDisk != 2 || ldt.SmallFileConcurrency != 6 || ldt.SmallFileThresholdBytes != 4*1024*1024 || ldt.EnableFileFsync {
		t.Fatalf("旧配置升级补全默认值异常: %+v", ldt)
	}
	if ldt.SerialWriteMode != model.SerialWriteModeAuto || ldt.DiskMemBufferMB != 1024 || ldt.SerialFlushChunkMB != 32 {
		t.Fatalf("旧配置升级串行写默认值异常: %+v", ldt)
	}

	// 验证写缓冲上限已放宽至 64MB 且超界值会被钳制，同时校验串行写参数边界
	bigBuf := DefaultConfig().DownloadTuning
	bigBuf.WriteBufferBytes = 32 * 1024 * 1024
	bigBuf.SerialWriteMode = "ON"
	bigBuf.DiskMemBufferMB = 8192
	bigBuf.SerialFlushChunkMB = 48
	NormalizeTuningConfig(&bigBuf)
	if bigBuf.WriteBufferBytes != 32*1024*1024 {
		t.Fatalf("32MB 写缓冲应被保留，实际=%d", bigBuf.WriteBufferBytes)
	}
	if bigBuf.SerialWriteMode != model.SerialWriteModeOn || bigBuf.DiskMemBufferMB != 4096 || bigBuf.SerialFlushChunkMB != 64 {
		t.Fatalf("串行写参数规范化异常: %+v", bigBuf)
	}
	bigBuf.WriteBufferBytes = 128 * 1024 * 1024
	bigBuf.SerialWriteMode = "invalid"
	bigBuf.DiskMemBufferMB = 32
	bigBuf.SerialFlushChunkMB = 12
	NormalizeTuningConfig(&bigBuf)
	if bigBuf.WriteBufferBytes != 64*1024*1024 {
		t.Fatalf("超限写缓冲应钳制到 64MB，实际=%d", bigBuf.WriteBufferBytes)
	}
	if bigBuf.SerialWriteMode != model.SerialWriteModeAuto || bigBuf.DiskMemBufferMB != 128 || bigBuf.SerialFlushChunkMB != 16 {
		t.Fatalf("串行写参数下限/非法值规范化异常: %+v", bigBuf)
	}

	// 验证单盘并发 Episode 上限已放宽至 16 且超限值钳制到 16
	epTuning := DefaultConfig().DownloadTuning
	epTuning.EpisodeConcurrencyPerDisk = 12
	NormalizeTuningConfig(&epTuning)
	if epTuning.EpisodeConcurrencyPerDisk != 12 {
		t.Fatalf("EpisodeConcurrencyPerDisk=12 应被保留，实际=%d", epTuning.EpisodeConcurrencyPerDisk)
	}
	epTuning.EpisodeConcurrencyPerDisk = 32
	NormalizeTuningConfig(&epTuning)
	if epTuning.EpisodeConcurrencyPerDisk != 16 {
		t.Fatalf("EpisodeConcurrencyPerDisk=32 应钳制到 16，实际=%d", epTuning.EpisodeConcurrencyPerDisk)
	}
}
