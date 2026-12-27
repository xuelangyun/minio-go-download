//go:build windows

package disk

import "minio-downloader/internal/model"

// OptimizeDiskWriteParams Windows 平台无需修改 Linux 挂载与块层队列参数，返回不支持标记。
func OptimizeDiskWriteParams(_ string) model.DiskWriteTuning {
	return model.DiskWriteTuning{Supported: false}
}
