package videoprobe

import (
	"context"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/minio/minio-go/v7"
)

// RangeReader 抽象按字节区间读取视频流的能力（兼容 MinIO HTTP Range 与单元测试）。
type RangeReader interface {
	Size() int64
	ReadRange(ctx context.Context, start, end int64) ([]byte, error)
}

// VideoDurationResult 视频时长探测结果。
type VideoDurationResult struct {
	DurationSec float64 // 视频时长（秒，保留 3 位小数）
	SourceFile  string  // 参与探测的代表视频文件名
	ErrorMsg    string  // 探测失败时的错误信息
}

// minioRangeReader 基于 minio-go GetObject + SetRange 的零 CGO 区间读取器。
type minioRangeReader struct {
	cli    *minio.Client
	bucket string
	key    string
	size   int64
}

func (r *minioRangeReader) Size() int64 {
	return r.size
}

func (r *minioRangeReader) ReadRange(ctx context.Context, start, end int64) ([]byte, error) {
	if start < 0 {
		start = 0
	}
	if end >= r.size {
		end = r.size - 1
	}
	if start > end {
		return nil, fmt.Errorf("无效字节区间 [%d, %d]", start, end)
	}
	opts := minio.GetObjectOptions{}
	if err := opts.SetRange(start, end); err != nil {
		return nil, err
	}
	obj, err := r.cli.GetObject(ctx, r.bucket, r.key, opts)
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	return io.ReadAll(obj)
}

// ProbeMinioVideo 统一视频时长探测入口（自动识别 MP4/MOV 与 MKV）。
func ProbeMinioVideo(ctx context.Context, cli *minio.Client, bucket string, candidate VideoCandidate) VideoDurationResult {
	baseName := path.Base(candidate.Key)
	if candidate.Size <= 0 {
		return VideoDurationResult{
			SourceFile: baseName,
			ErrorMsg:   "代表视频文件大小为0",
		}
	}
	reader := &minioRangeReader{
		cli:    cli,
		bucket: bucket,
		key:    candidate.Key,
		size:   candidate.Size,
	}
	return ProbeVideoWithReader(ctx, baseName, reader)
}

// ProbeVideoWithReader 使用指定 RangeReader 执行视频时长探测（便于离线单元测试）。
func ProbeVideoWithReader(ctx context.Context, fileName string, reader RangeReader) VideoDurationResult {
	if reader.Size() <= 0 {
		return VideoDurationResult{
			SourceFile: fileName,
			ErrorMsg:   "代表视频文件大小为0",
		}
	}
	ext := strings.ToLower(path.Ext(fileName))
	var sec float64
	var err error
	switch ext {
	case ".mp4", ".mov":
		sec, err = ProbeMP4Duration(ctx, reader)
	case ".mkv":
		sec, err = ProbeMKVDuration(ctx, reader)
	default:
		return VideoDurationResult{
			SourceFile: fileName,
			ErrorMsg:   fmt.Sprintf("暂不支持纯 Go 时长探测的视频格式: %s", ext),
		}
	}
	if err != nil {
		return VideoDurationResult{
			SourceFile: fileName,
			ErrorMsg:   err.Error(),
		}
	}
	return VideoDurationResult{
		DurationSec: sec,
		SourceFile:  fileName,
	}
}
