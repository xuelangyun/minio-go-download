package downloader

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"minio-downloader/internal/model"
)

func TestDiskCSVWriterBOMAndDedup(t *testing.T) {
	dir := t.TempDir()
	w := NewDiskCSVWriter(dir, "run_001")

	item := model.DownloadRunItemView{
		EpisodeID:     "ep_1001",
		DatasetType:   "galbot_v22",
		TaskGroup:     "抓取开关",
		ParentDir:     "抓取开关/job_1",
		FolderName:    "7483ed4270cb4b59b905ccad050c21eb",
		Bucket:        "rocp-data",
		MinioPrefix:   "collect-data/1001/",
		LocalRelPath:  "抓取开关/job_1/7483ed4270cb4b59b905ccad050c21eb",
		FileCount:     4,
		ActualBytes:   4096,
		DurationSec:   12.345,
		ExtraMetaJSON: `{"sn_code":"SN01"}`,
	}

	if err := w.AppendCompleted(item, "disk-uuid-1"); err != nil {
		t.Fatalf("写入 CSV 失败: %v", err)
	}
	// 重复写入应被去重
	if err := w.AppendCompleted(item, "disk-uuid-1"); err != nil {
		t.Fatalf("重复写入不应报错: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "manifest_run_001.csv"))
	if err != nil {
		t.Fatalf("读取 CSV 失败: %v", err)
	}
	if !bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("随盘 CSV 必须包含 UTF-8 BOM 头")
	}
	lines := strings.Split(strings.TrimSpace(string(raw[3:])), "\n")
	if len(lines) != 2 {
		t.Fatalf("去重后期望 2 行（表头+1条数据），实际 %d 行", len(lines))
	}
}

func TestIsSinglePartMD5ETag(t *testing.T) {
	if !isSinglePartMD5ETag("d41d8cd98f00b204e9800998ecf8427e") {
		t.Fatalf("合法 32 位 MD5 ETag 校验应返回 true")
	}
	if isSinglePartMD5ETag("d41d8cd98f00b204e9800998ecf8427e-4") {
		t.Fatalf("多分片 ETag 不应作为整文件 MD5 校验")
	}
}

func TestSelectWriteBufBucketUpTo64MB(t *testing.T) {
	_, sz32 := selectWriteBufBucket(32*1024*1024, 200*1024*1024)
	if sz32 != 32*1024*1024 {
		t.Fatalf("32MB 配置期望命中 32MB 档位，实际=%d", sz32)
	}
	_, sz64 := selectWriteBufBucket(64*1024*1024, 512*1024*1024)
	if sz64 != 64*1024*1024 {
		t.Fatalf("64MB 配置期望命中 64MB 档位，实际=%d", sz64)
	}
	_, szClamped := selectWriteBufBucket(128*1024*1024, 512*1024*1024)
	if szClamped != 64*1024*1024 {
		t.Fatalf("超上限配置期望钳制到 64MB 档位，实际=%d", szClamped)
	}
	_, szSmall := selectWriteBufBucket(64*1024*1024, 128*1024)
	if szSmall != 256*1024 {
		t.Fatalf("128KB 小文件期望降档至 256KB，实际=%d", szSmall)
	}
}
