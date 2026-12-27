package downloader

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

func TestEpisodePrefetcherHitSingleFlightErrorAndClose(t *testing.T) {
	t.Run("hit_single_flight_and_skip_empty_bucket", func(t *testing.T) {
		var calls atomic.Int32
		startedCh := make(chan struct{}, 2)
		releaseCh := make(chan struct{})

		p := newEpisodePrefetcher(context.Background(), 2, 16, func(ctx context.Context, bucket, prefix string) ([]RemoteObjectInfo, error) {
			calls.Add(1)
			startedCh <- struct{}{}
			select {
			case <-releaseCh:
				return []RemoteObjectInfo{{Key: prefix + "a.bin", Size: 12, ETag: "abc"}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		defer p.Close()

		// 空 bucket 条目不应触发列举，重复 ID 应单飞合并
		p.Submit([]episodePrefetchTarget{
			{ItemID: 1, Bucket: "", MinioPrefix: "empty/"},
			{ItemID: 10, Bucket: "b1", MinioPrefix: "ep10/"},
			{ItemID: 10, Bucket: "b1", MinioPrefix: "ep10/"},
		})

		select {
		case <-startedCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("预列举协程未按预期启动")
		}

		// 在途时 Take 应阻塞等待完成并返回结果
		resCh := make(chan struct {
			objs []RemoteObjectInfo
			ok   bool
		}, 1)
		go func() {
			objs, ok := p.Take(context.Background(), 10)
			resCh <- struct {
				objs []RemoteObjectInfo
				ok   bool
			}{objs: objs, ok: ok}
		}()

		time.Sleep(25 * time.Millisecond)
		close(releaseCh)

		select {
		case got := <-resCh:
			if !got.ok || len(got.objs) != 1 || got.objs[0].Key != "ep10/a.bin" {
				t.Fatalf("预列举结果异常: ok=%v objs=%+v", got.ok, got.objs)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("Take 未在预列举完成后及时返回")
		}
		if calls.Load() != 1 {
			t.Fatalf("期望仅列举 1 次（空桶跳过+重复ID合并），实际=%d", calls.Load())
		}
		// 消费后再次 Take 应未命中
		if _, ok := p.Take(context.Background(), 10); ok {
			t.Fatalf("同一 itemID 消费后不应重复命中")
		}
	})

	t.Run("error_not_cached_and_evict_completed", func(t *testing.T) {
		var attempts atomic.Int32
		p := newEpisodePrefetcher(context.Background(), 1, 8, func(_ context.Context, _ string, prefix string) ([]RemoteObjectInfo, error) {
			n := attempts.Add(1)
			if prefix == "fail/" && n == 1 {
				return nil, errors.New("mock list error")
			}
			return []RemoteObjectInfo{{Key: prefix + "ok.bin", Size: 1}}, nil
		})
		defer p.Close()

		// 失败条目不应缓存错误，Take 返回 false 后允许重新提交成功
		p.Submit([]episodePrefetchTarget{{ItemID: 1, Bucket: "b", MinioPrefix: "fail/"}})
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if attempts.Load() >= 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if _, ok := p.Take(context.Background(), 1); ok {
			t.Fatalf("列举失败条目 Take 应返回 false")
		}
		p.Submit([]episodePrefetchTarget{{ItemID: 1, Bucket: "b", MinioPrefix: "fail/"}})
		objs, ok := p.Take(context.Background(), 1)
		if !ok || len(objs) != 1 || objs[0].Key != "fail/ok.bin" {
			t.Fatalf("失败后重新提交应可成功命中，实际 ok=%v objs=%+v", ok, objs)
		}

		// 塞满 8 条已完成条目后提交第 9 条，应自动淘汰最旧已完成条目
		batch := make([]episodePrefetchTarget, 0, 8)
		for i := int64(10); i < 18; i++ {
			batch = append(batch, episodePrefetchTarget{ItemID: i, Bucket: "b", MinioPrefix: fmt.Sprintf("p%d/", i)})
		}
		p.Submit(batch)
		deadline = time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			p.mu.Lock()
			doneAll := len(p.entries) == 8
			if doneAll {
				for _, ent := range p.entries {
					if !isPrefetchDone(ent.done) {
						doneAll = false
						break
					}
				}
			}
			p.mu.Unlock()
			if doneAll {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		p.Submit([]episodePrefetchTarget{{ItemID: 99, Bucket: "b", MinioPrefix: "p99/"}})
		if _, ok := p.Take(context.Background(), 10); ok {
			t.Fatalf("满额淘汰后最旧已完成条目 10 应已被清除")
		}
		if got, ok := p.Take(context.Background(), 99); !ok || len(got) != 1 {
			t.Fatalf("新提交条目 99 应成功入队并可取出，实际 ok=%v got=%+v", ok, got)
		}
	})

	t.Run("close_cancels_inflight_workers", func(t *testing.T) {
		canceled := make(chan struct{}, 2)
		started := make(chan struct{}, 2)
		p := newEpisodePrefetcher(context.Background(), 2, 8, func(ctx context.Context, _ string, _ string) ([]RemoteObjectInfo, error) {
			started <- struct{}{}
			<-ctx.Done()
			canceled <- struct{}{}
			return nil, ctx.Err()
		})
		p.Submit([]episodePrefetchTarget{{ItemID: 5, Bucket: "b", MinioPrefix: "hang/"}})
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("在途预列举未启动")
		}
		p.Close()
		select {
		case <-canceled:
		default:
			t.Fatalf("Close 应立即取消并等待在途预列举协程退出")
		}
	})
}

func testMD5Hex(b []byte) string {
	sum := md5.Sum(b)
	return hex.EncodeToString(sum[:])
}

func newMockS3Client(t *testing.T, rawURL string) *minio.Client {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("解析 mock S3 URL 失败: %v", err)
	}
	cli, err := minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4("testak", "testsk", ""),
		Secure:       false,
		Region:       "us-east-1",
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		t.Fatalf("构造 mock minio.Client 失败: %v", err)
	}
	return cli
}

func TestTransferEpisodeCoreGetSerialAndPrefetchSkipList(t *testing.T) {
	largeData := bytes.Repeat([]byte("L"), 5*1024*1024)
	smallData := []byte(`{"ok":true}`)
	files := map[string][]byte{
		"ep1/big.mcap":  largeData,
		"ep1/meta.json": smallData,
	}
	var listCount atomic.Int32
	var getCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("list-type") == "2" {
			listCount.Add(1)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprintf(w, `<ListBucketResult><Name>testb</Name><Prefix>ep1/</Prefix><IsTruncated>false</IsTruncated>`)
			for k, data := range files {
				_, _ = fmt.Fprintf(w, `<Contents><Key>%s</Key><Size>%d</Size><ETag>"%s"</ETag></Contents>`, k, len(data), testMD5Hex(data))
			}
			_, _ = fmt.Fprintf(w, `</ListBucketResult>`)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/testb/")
		data, ok := files[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		getCount.Add(1)
		w.Header().Set("ETag", `"`+testMD5Hex(data)+`"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	cli := newMockS3Client(t, srv.URL)
	mountDir := t.TempDir()
	dataRoot := filepath.Join(mountDir, "data")
	devID, _ := disk.GetMountDeviceID(mountDir)
	sw := NewSerialDiskWriter(NewDiskMemPool(minDiskBufferBytes))
	defer sw.Close()

	prefetched := []RemoteObjectInfo{
		{Key: "ep1/big.mcap", Size: int64(len(largeData)), ETag: testMD5Hex(largeData)},
		{Key: "ep1/meta.json", Size: int64(len(smallData)), ETag: testMD5Hex(smallData)},
	}
	res, err := TransferEpisodeAtomic(context.Background(), model.DownloadRunItemView{
		ID:           7,
		EpisodeID:    "ep1",
		Bucket:       "testb",
		MinioPrefix:  "ep1/",
		FolderName:   "ep1",
		LocalRelPath: "grp/ep1",
	}, EpisodeTransferOptions{
		MinioClient:       cli,
		RunID:             "run_prefetch",
		MountPoint:        mountDir,
		DataRoot:          dataRoot,
		ExpectedDev:       devID,
		LargeFileSem:      newDynamicSemaphore(2),
		SmallFileSem:      newDynamicSemaphore(4),
		SerialWriter:      sw,
		PrefetchedObjects: prefetched,
		PrefetchedListed:  true,
		Tuning: model.DownloadTuningConfig{
			SmallFileThresholdBytes: 4 * 1024 * 1024,
			WriteBufferBytes:        1024 * 1024,
			SerialFlushChunkMB:      16,
			MaxRetries:              1,
		},
	})
	if err != nil {
		t.Fatalf("预列举 + Core.GetObject + SerialDiskWriter 传输失败: %v", err)
	}
	if listCount.Load() != 0 {
		t.Fatalf("传入 PrefetchedListed=true 时不应再发 ListObjectsV2，实际=%d", listCount.Load())
	}
	if getCount.Load() != 2 || res.FileCount != 2 || res.ActualBytes != int64(len(largeData)+len(smallData)) {
		t.Fatalf("传输统计异常: get=%d res=%+v", getCount.Load(), res)
	}
	gotMeta, err := os.ReadFile(filepath.Join(dataRoot, "grp", "ep1", "meta.json"))
	if err != nil || !bytes.Equal(gotMeta, smallData) {
		t.Fatalf("落盘小文件内容异常: err=%v data=%q", err, string(gotMeta))
	}
}

func TestTransferEpisodeSmallFilesNotBlockedByLargeSem(t *testing.T) {
	big1 := bytes.Repeat([]byte("A"), 5*1024*1024)
	big2 := bytes.Repeat([]byte("B"), 5*1024*1024)
	small := []byte(`{"fast":true}`)
	files := map[string][]byte{
		"ep2/big1.mcap": big1,
		"ep2/big2.mcap": big2,
		"ep2/meta.json": small,
	}

	smallDone := make(chan struct{})
	releaseBig := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/testb/")
		data, ok := files[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if key == "ep2/big1.mcap" {
			// 等待小文件在 largeSem 满载时率先完成，证明无队头阻塞
			select {
			case <-smallDone:
			case <-releaseBig:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("ETag", `"`+testMD5Hex(data)+`"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		if key == "ep2/meta.json" {
			close(smallDone)
		}
	}))
	defer func() {
		close(releaseBig)
		srv.Close()
	}()

	cli := newMockS3Client(t, srv.URL)
	mountDir := t.TempDir()
	dataRoot := filepath.Join(mountDir, "data")
	devID, _ := disk.GetMountDeviceID(mountDir)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 刻意将大文件信号量设为 1，如果单循环同步 Acquire，末尾小文件会被 big2 卡住直到超时
	res, err := TransferEpisodeAtomic(ctx, model.DownloadRunItemView{
		ID:           8,
		EpisodeID:    "ep2",
		Bucket:       "testb",
		MinioPrefix:  "ep2/",
		FolderName:   "ep2",
		LocalRelPath: "grp/ep2",
	}, EpisodeTransferOptions{
		MinioClient:  cli,
		RunID:        "run_dual_dispatch",
		MountPoint:   mountDir,
		DataRoot:     dataRoot,
		ExpectedDev:  devID,
		LargeFileSem: newDynamicSemaphore(1),
		SmallFileSem: newDynamicSemaphore(2),
		PrefetchedObjects: []RemoteObjectInfo{
			{Key: "ep2/big1.mcap", Size: int64(len(big1)), ETag: testMD5Hex(big1)},
			{Key: "ep2/big2.mcap", Size: int64(len(big2)), ETag: testMD5Hex(big2)},
			{Key: "ep2/meta.json", Size: int64(len(small)), ETag: testMD5Hex(small)},
		},
		PrefetchedListed: true,
		Tuning: model.DownloadTuningConfig{
			SmallFileThresholdBytes: 4 * 1024 * 1024,
			WriteBufferBytes:        1024 * 1024,
			MaxRetries:              0,
		},
	})
	if err != nil {
		t.Fatalf("大小文件双通道并行派发测试失败（疑似队头阻塞）: %v", err)
	}
	if res.FileCount != 3 || res.ActualBytes != int64(len(big1)+len(big2)+len(small)) {
		t.Fatalf("双通道派发统计异常: %+v", res)
	}
}

func TestListObjectsRetryAndHDDPrefetchWorkerCount(t *testing.T) {
	payload := []byte("retry-ok")
	var listAttempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("list-type") == "2" {
			if listAttempts.Add(1) <= 2 {
				// 使用不可被 minio-go SDK 内部重试的 403 错误，精确验证外层 listEpisodeRemoteObjectsWithRetry 退避重试
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprintf(w, `<Error><Code>AccessDenied</Code><Message>transient list error</Message></Error>`)
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprintf(w, `<ListBucketResult><Name>testb</Name><Prefix>ep3/</Prefix><IsTruncated>false</IsTruncated><Contents><Key>ep3/ok.txt</Key><Size>%d</Size><ETag>"%s"</ETag></Contents></ListBucketResult>`, len(payload), testMD5Hex(payload))
			return
		}
		w.Header().Set("ETag", `"`+testMD5Hex(payload)+`"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	cli := newMockS3Client(t, srv.URL)
	mountDir := t.TempDir()
	dataRoot := filepath.Join(mountDir, "data")
	devID, _ := disk.GetMountDeviceID(mountDir)

	res, err := TransferEpisodeAtomic(context.Background(), model.DownloadRunItemView{
		ID:           9,
		EpisodeID:    "ep3",
		Bucket:       "testb",
		MinioPrefix:  "ep3/",
		FolderName:   "ep3",
		LocalRelPath: "grp/ep3",
	}, EpisodeTransferOptions{
		MinioClient:      cli,
		RunID:            "run_list_retry",
		MountPoint:       mountDir,
		DataRoot:         dataRoot,
		ExpectedDev:      devID,
		LargeFileSem:     newDynamicSemaphore(2),
		SmallFileSem:     newDynamicSemaphore(2),
		PrefetchedListed: false,
		Tuning: model.DownloadTuningConfig{
			SmallFileThresholdBytes: 4 * 1024 * 1024,
			WriteBufferBytes:        1024 * 1024,
			MaxRetries:              3,
		},
	})
	if err != nil {
		t.Fatalf("ListObjects 前两次瞬时失败应退避重试成功，实际错误: %v", err)
	}
	if listAttempts.Load() != 3 || res.FileCount != 1 || res.ActualBytes != int64(len(payload)) {
		t.Fatalf("重试统计异常: attempts=%d res=%+v", listAttempts.Load(), res)
	}

	// MaxRetries=0（收尾模式）时不应额外重试，立即返回错误
	var zeroAttempts atomic.Int32
	srvFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zeroAttempts.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, `<Error><Code>AccessDenied</Code><Message>fail</Message></Error>`)
	}))
	defer srvFail.Close()
	if _, err := listEpisodeRemoteObjectsWithRetry(context.Background(), newMockS3Client(t, srvFail.URL), "testb", "ep/", 0); err == nil {
		t.Fatalf("MaxRetries=0 时期望立即返回错误")
	}
	if zeroAttempts.Load() != 1 {
		t.Fatalf("MaxRetries=0 时不应重试，实际请求=%d", zeroAttempts.Load())
	}

	// 验证 HDD 预列举并发收敛为 1、SSD 保持 4
	ar := &activeRun{runID: "run_pf_cnt"}
	w := NewDiskWorker(ar, model.DownloadRunDisk{
		DiskUUID:     "d1",
		MountPoint:   mountDir,
		DataRoot:     dataRoot,
		RuntimeState: model.DiskStateOnline,
	}, 0, 4, nil)
	w.mu.Lock()
	w.mediaType = disk.MediaTypeHDD
	w.mu.Unlock()
	if got := w.prefetchWorkerCount(); got != 1 {
		t.Fatalf("HDD 预列举并发期望为 1，实际=%d", got)
	}
	w.mu.Lock()
	w.mediaType = disk.MediaTypeSSD
	w.mu.Unlock()
	if got := w.prefetchWorkerCount(); got != 4 {
		t.Fatalf("SSD 预列举并发期望为 4，实际=%d", got)
	}
}
