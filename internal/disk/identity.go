package disk

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"minio-downloader/internal/model"
)

const (
	// IdentityFileName 每块 SSD 根目录存放的身份标识文件名。
	IdentityFileName = ".minio_dl_disk.json"
	// AppSignature 身份文件签名常量。
	AppSignature = "minio-downloader-v1"
)

// ReadIdentityFile 读取指定挂载点根目录下的 .minio_dl_disk.json；不存在时返回 nil, nil。
func ReadIdentityFile(mountPoint string) (*model.DiskIdentityFile, error) {
	p := ToOSSafePath(filepath.Join(mountPoint, IdentityFileName))
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var id model.DiskIdentityFile
	if err := json.Unmarshal(raw, &id); err != nil {
		return nil, fmt.Errorf("解析磁盘身份文件失败(%s): %w", p, err)
	}
	if id.DiskUUID == "" {
		return nil, fmt.Errorf("磁盘身份文件缺少 disk_uuid")
	}
	return &id, nil
}

// WriteIdentityFile 原子写入磁盘身份标识文件（先写临时文件再 Rename 防止掉电损坏）。
func WriteIdentityFile(mountPoint string, id model.DiskIdentityFile) error {
	if id.AppSignature == "" {
		id.AppSignature = AppSignature
	}
	data, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return err
	}

	target := ToOSSafePath(filepath.Join(mountPoint, IdentityFileName))
	tmp := ToOSSafePath(filepath.Join(mountPoint, IdentityFileName+".tmp"))

	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("创建身份临时文件失败: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := RenameWithRetry(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("原子提交身份文件失败: %w", err)
	}
	return nil
}
