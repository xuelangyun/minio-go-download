package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"

	"minio-downloader/internal/checker"
	"minio-downloader/internal/config"
	"minio-downloader/internal/disk"
	"minio-downloader/internal/downloader"
	"minio-downloader/internal/manifest"
	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
	"minio-downloader/internal/pg"
	"minio-downloader/internal/query"
	"minio-downloader/internal/sqlite"
	"minio-downloader/internal/telemetry"
	"minio-downloader/internal/videoprobe"
)

type testSampler struct {
	dlMgr      *downloader.Manager
	checkerEng *checker.Engine
}

func (s *testSampler) SampleFrame() model.TelemetryFrame {
	return model.TelemetryFrame{
		TimestampMs: time.Now().UnixMilli(),
		ActiveRuns:  s.dlMgr.ActiveRunsTelemetry(),
		ActiveCheck: s.checkerEng.ActiveJobSnapshot(),
	}
}

func TestEndToEndSmokeRouterAndEmbeddedSPA(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmpDir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(tmpDir, "smoke.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	baseCfg := config.DefaultConfig()
	baseCfg.Server.DataDir = tmpDir
	rtCfg, err := config.NewRuntimeManager(ctx, baseCfg, store)
	if err != nil {
		t.Fatalf("初始化运行时配置失败: %v", err)
	}

	cur := rtCfg.Get()
	pgCli := pg.NewClient(cur.PG)
	defer pgCli.Close()
	minioCli := minioext.NewClient(cur.MinIO)
	querySvc := query.NewService(pgCli, minioCli, store)
	manifestSvc := manifest.NewService(store)
	diskMgr := disk.NewManager(store)
	dlMgr := downloader.NewManager(store, manifestSvc, diskMgr, minioCli, rtCfg)
	checkerEng := checker.NewEngine(pgCli, minioCli, store)

	hub := telemetry.NewHub(&testSampler{dlMgr: dlMgr, checkerEng: checkerEng})
	go hub.Run(ctx)

	srv := NewServer(rtCfg, store, pgCli, minioCli, querySvc, manifestSvc, diskMgr, dlMgr, checkerEng, hub)
	shutdownTriggeredCh := make(chan string, 2)
	srv.SetShutdownTrigger(func(reason string) {
		shutdownTriggeredCh <- reason
	})
	router, err := srv.NewRouter()
	if err != nil {
		t.Fatalf("构建路由失败: %v", err)
	}

	ts := httptest.NewServer(router)
	defer ts.Close()

	// 1. 验证内嵌前端 SPA 首页与 History 路由回退
	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("请求首页失败: %v", err)
	}
	var rootBuf bytes.Buffer
	_, _ = rootBuf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(rootBuf.String(), `id="root"`) {
		t.Fatalf("内嵌 SPA 首页异常: status=%d", resp.StatusCode)
	}
	if !strings.Contains(rootBuf.String(), "/assets/index-") {
		t.Fatalf("内嵌首页未引用构建后的 Vite 静态资源: %s", rootBuf.String())
	}

	respFallback, err := http.Get(ts.URL + "/downloads/any-route")
	if err != nil {
		t.Fatalf("SPA 回退路由请求失败: %v", err)
	}
	_ = respFallback.Body.Close()
	if respFallback.StatusCode != http.StatusOK {
		t.Fatalf("SPA History 回退应返回 200，实际=%d", respFallback.StatusCode)
	}

	// 2. 验证 GET /api/v1/settings 密码脱敏返回
	respSet, err := http.Get(ts.URL + "/api/v1/settings")
	if err != nil {
		t.Fatalf("请求 settings 失败: %v", err)
	}
	var setOut model.ApiResponse[model.RuntimeSettingsView]
	if err := json.NewDecoder(respSet.Body).Decode(&setOut); err != nil {
		t.Fatalf("解析 settings JSON 失败: %v", err)
	}
	_ = respSet.Body.Close()
	if setOut.Code != 0 || setOut.Data.PG.Password != config.MaskPlaceholder || setOut.Data.MinIO.SecretKey != config.MaskPlaceholder {
		t.Fatalf("settings 脱敏返回值异常: %+v", setOut)
	}

	// 2.1 验证 PATCH /api/v1/settings/download-tuning 零中断热更新接口
	tuningBody, _ := json.Marshal(model.DownloadTuningConfig{
		DefaultReserveBytes:       5 * 1024 * 1024 * 1024,
		DefaultDiskConcurrency:    6,
		EpisodeConcurrencyPerDisk: 3,
		SmallFileConcurrency:      8,
		SmallFileThresholdBytes:   4 * 1024 * 1024,
		EnableFileFsync:           false,
		DefaultDisconnectWaitSec:  30,
		EnableMultiRange:          false,
		MultiRangeThresholdBytes:  256 * 1024 * 1024,
		MultiRangeParts:           2,
		WriteBufferBytes:          8 * 1024 * 1024,
		MaxRetries:                5,
	})
	patchTuningReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/settings/download-tuning", bytes.NewReader(tuningBody))
	patchTuningReq.Header.Set("Content-Type", "application/json")
	respPatchTuning, err := http.DefaultClient.Do(patchTuningReq)
	if err != nil {
		t.Fatalf("PATCH download-tuning 失败: %v", err)
	}
	var tuningOut model.ApiResponse[model.DownloadTuningConfig]
	if err := json.NewDecoder(respPatchTuning.Body).Decode(&tuningOut); err != nil {
		t.Fatalf("解析 PATCH download-tuning 响应失败: %v", err)
	}
	_ = respPatchTuning.Body.Close()
	if tuningOut.Code != 0 || tuningOut.Data.EpisodeConcurrencyPerDisk != 3 || tuningOut.Data.SmallFileConcurrency != 8 || tuningOut.Data.DefaultDiskConcurrency != 6 {
		t.Fatalf("PATCH download-tuning 返回异常: %+v", tuningOut)
	}

	// 3. 验证 GET /api/v1/templates 返回 4 套内置模板
	respTpl, err := http.Get(ts.URL + "/api/v1/templates")
	if err != nil {
		t.Fatalf("请求 templates 失败: %v", err)
	}
	var tplOut model.ApiResponse[[]model.SqlTemplate]
	if err := json.NewDecoder(respTpl.Body).Decode(&tplOut); err != nil {
		t.Fatalf("解析 templates JSON 失败: %v", err)
	}
	_ = respTpl.Body.Close()
	if tplOut.Code != 0 || len(tplOut.Data) < 4 {
		t.Fatalf("内置 SQL 模板数量异常: %+v", tplOut)
	}

	// 4. 验证 GET /api/v1/disks/scan 系统盘保护探测
	respScan, err := http.Get(ts.URL + "/api/v1/disks/scan")
	if err != nil {
		t.Fatalf("请求 disks/scan 失败: %v", err)
	}
	var scanOut model.ApiResponse[[]model.DetectedVolume]
	if err := json.NewDecoder(respScan.Body).Decode(&scanOut); err != nil {
		t.Fatalf("解析 disks/scan JSON 失败: %v", err)
	}
	_ = respScan.Body.Close()
	if scanOut.Code != 0 || len(scanOut.Data) == 0 {
		t.Fatalf("系统卷探测结果异常: %+v", scanOut)
	}
	hasSystemProtected := false
	for _, v := range scanOut.Data {
		if v.IsSystemDisk {
			hasSystemProtected = true
			break
		}
	}
	if !hasSystemProtected {
		t.Fatalf("系统盘保护标记未生效: %+v", scanOut.Data)
	}

	// 5. 验证注册临时目录 + 写入身份文件 + 清单 1:N 复用分盘预演（Dry-Run）
	diskDir := t.TempDir()
	regReqBody, _ := json.Marshal(model.RegisterDiskRequest{
		MountPoint:     diskDir,
		Label:          "Smoke-SSD",
		DataSubdir:     "minio_data",
		ReserveBytes:   1024 * 1024,
		MaxConcurrency: 3,
		Enabled:        true,
	})
	respReg, err := http.Post(ts.URL+"/api/v1/disks/register", "application/json", bytes.NewReader(regReqBody))
	if err != nil {
		t.Fatalf("注册磁盘失败: %v", err)
	}
	var regOut model.ApiResponse[model.RegisteredDiskView]
	if err := json.NewDecoder(respReg.Body).Decode(&regOut); err != nil {
		t.Fatalf("解析磁盘注册返回失败: %v", err)
	}
	_ = respReg.Body.Close()
	if regOut.Code != 0 || !regOut.Data.Online || !regOut.Data.IdentityValid {
		t.Fatalf("磁盘注册后状态异常: %+v", regOut)
	}

	// 创建一条测试清单并调用 POST /api/v1/downloads/plan 预演分盘
	_, err = store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID:  "man_smoke_1",
		Name:        "冒烟清单",
		SourceSQL:   "SELECT 1",
		DatasetType: "kupasi_v21",
	}, []model.ManifestItem{
		{
			EpisodeID:    "8c8d1b742c2641fbbf98fa644c77c756",
			Bucket:       "industry-zuzhuang",
			MinioPrefix:  "data_processed/test/output/Factory/Pipe_fittings_connection/assemble_pipeline_supports/8c8d1b742c2641fbbf98fa644c77c756/",
			TaskGroup:    "Pipe_fittings_connection",
			FolderName:   "8c8d1b742c2641fbbf98fa644c77c756",
			LocalRelPath: "Pipe_fittings_connection/8c8d1b742c2641fbbf98fa644c77c756",
			ExpectedSize: 1024 * 1024,
			DurationSec:  12.3,
			DatasetType:  "kupasi_v21",
		},
	})
	if err != nil {
		t.Fatalf("写入冒烟清单失败: %v", err)
	}

	planBody, _ := json.Marshal(model.PlanDownloadRequest{
		ManifestID: "man_smoke_1",
		DiskUUIDs:  []string{regOut.Data.DiskUUID},
	})
	respPlan, err := http.Post(ts.URL+"/api/v1/downloads/plan", "application/json", bytes.NewReader(planBody))
	if err != nil {
		t.Fatalf("调用分盘预演失败: %v", err)
	}
	var planOut model.ApiResponse[model.DownloadPlanPreview]
	if err := json.NewDecoder(respPlan.Body).Decode(&planOut); err != nil {
		t.Fatalf("解析分盘预演结果失败: %v", err)
	}
	_ = respPlan.Body.Close()
	if planOut.Code != 0 || planOut.Data.UnassignedItems != 0 || planOut.Data.SingleDiskGroupRate != 1.0 {
		t.Fatalf("分盘预演结果异常: %+v", planOut)
	}

	// 6. 验证 500ms SSE 实时遥测推送通道首帧
	sseCtx, sseCancel := context.WithTimeout(ctx, 3*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v1/telemetry/stream", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("连接 SSE 失败: %v", err)
	}
	defer sseResp.Body.Close()

	scanner := bufio.NewScanner(sseResp.Body)
	gotEvent := false
	gotData := false
	for scanner.Scan() {
		line := scanner.Text()
		if line == "event: telemetry" {
			gotEvent = true
		}
		if strings.HasPrefix(line, "data: ") {
			var frame model.TelemetryFrame
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
				t.Fatalf("解析 SSE TelemetryFrame 失败: %v", err)
			}
			if frame.TimestampMs <= 0 {
				t.Fatalf("SSE 帧时间戳异常: %+v", frame)
			}
			gotData = true
			break
		}
	}
	if !gotEvent || !gotData {
		t.Fatalf("未收到完整 SSE telemetry 首帧: gotEvent=%v gotData=%v", gotEvent, gotData)
	}

	// 6.1 验证 POST /api/v1/system/shutdown 安全退出接口与幂等防重
	respShut1, err := http.Post(ts.URL+"/api/v1/system/shutdown", "application/json", nil)
	if err != nil {
		t.Fatalf("首次调用安全退出接口失败: %v", err)
	}
	var shutOut1 model.ApiResponse[model.SystemShutdownResult]
	if err := json.NewDecoder(respShut1.Body).Decode(&shutOut1); err != nil {
		t.Fatalf("解析首次安全退出响应失败: %v", err)
	}
	_ = respShut1.Body.Close()
	if shutOut1.Code != 0 || !shutOut1.Data.Accepted || shutOut1.Data.AlreadyShuttingDown {
		t.Fatalf("首次安全退出返回异常: %+v", shutOut1)
	}

	respShut2, err := http.Post(ts.URL+"/api/v1/system/shutdown", "application/json", nil)
	if err != nil {
		t.Fatalf("重复调用安全退出接口失败: %v", err)
	}
	var shutOut2 model.ApiResponse[model.SystemShutdownResult]
	if err := json.NewDecoder(respShut2.Body).Decode(&shutOut2); err != nil {
		t.Fatalf("解析重复安全退出响应失败: %v", err)
	}
	_ = respShut2.Body.Close()
	if shutOut2.Code != 0 || !shutOut2.Data.Accepted || !shutOut2.Data.AlreadyShuttingDown {
		t.Fatalf("重复安全退出应返回幂等 already_shutting_down=true，实际: %+v", shutOut2)
	}

	select {
	case reason := <-shutdownTriggeredCh:
		if reason == "" {
			t.Fatalf("安全退出回调原因不应为空")
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("安全退出触发器未按预期在 1s 内被调用")
	}

	// 7. 探测内网默认 PG 与 MinIO 连通性（仅输出实测日志，不因离线环境阻断单元测试）
	pgRes := pg.TestConnection(ctx, cur.PG)
	t.Logf("实机 PG 探针: ok=%v latency=%dms read_only=%v err=%s", pgRes.OK, pgRes.LatencyMs, pgRes.ReadOnlyOK, pgRes.Error)
	minioRes := minioext.TestConnection(ctx, cur.MinIO)
	t.Logf("实机 MinIO 探针: ok=%v latency=%dms buckets=%d err=%s", minioRes.OK, minioRes.LatencyMs, len(minioRes.Buckets), minioRes.Error)

	// 8. 若实机 PG 与 MinIO 均在线，执行文档冒烟验收项 #2（只读查询与真实 Range 视频时长探测，绝不写 PG）
	if pgRes.OK && minioRes.OK {
		prevReqBody, _ := json.Marshal(model.SqlPreviewRequest{
			SQLText: `SELECT
				t.episode_id AS episode_id,
				CASE
					WHEN rtrim(t.parent_key, '/') LIKE '%/' || t.episode_id THEN rtrim(t.parent_key, '/')
					ELSE rtrim(t.parent_key, '/') || '/' || t.episode_id
				END AS minio_path,
				COALESCE(NULLIF(t.task_name, ''), 'kupasi_v21') AS task_group,
				COALESCE(t.file_size, 0) AS expected_size
			FROM public.minio_kupasi_scene_task t
			WHERE t.episode_id = '8c8d1b742c2641fbbf98fa644c77c756'
			LIMIT 1`,
			Page:      1,
			PageSize:  5,
			WithStats: true,
			Quota:     model.QuotaOptions{SkipEmptyPath: true},
		})
		respPrev, err := http.Post(ts.URL+"/api/v1/query/preview", "application/json", bytes.NewReader(prevReqBody))
		if err != nil {
			t.Fatalf("实机 SQL 预览调用失败: %v", err)
		}
		var prevOut model.ApiResponse[model.SqlPreviewResult]
		if err := json.NewDecoder(respPrev.Body).Decode(&prevOut); err != nil {
			t.Fatalf("解析 SQL 预览响应失败: %v", err)
		}
		_ = respPrev.Body.Close()
		if prevOut.Code != 0 || !prevOut.Data.ContractValid || len(prevOut.Data.Rows) != 1 {
			t.Fatalf("银河2.1 样本 SQL 预览异常: %+v", prevOut)
		}
		rawPath := prevOut.Data.Rows[0][1].Text
		resolved := minioext.ResolveBucketAndPrefix(minioext.PathResolveInput{
			RawPath:       rawPath,
			DefaultBucket: "kupasi-data",
			EpisodeID:     "8c8d1b742c2641fbbf98fa644c77c756",
			AppendEpisode: true,
		}, minioCli.BucketLookup(ctx))
		if resolved.Bucket != "industry-zuzhuang" {
			t.Fatalf("银河2.1 样本跨桶解析期望 industry-zuzhuang，实际=%s (prefix=%s)", resolved.Bucket, resolved.Prefix)
		}

		rawCli, err := minioCli.Raw()
		if err != nil {
			t.Fatalf("获取 MinIO 客户端失败: %v", err)
		}
		var fileCount int
		var videos []videoprobe.VideoCandidate
		for obj := range rawCli.ListObjects(ctx, resolved.Bucket, minio.ListObjectsOptions{Prefix: resolved.Prefix, Recursive: true}) {
			if obj.Err != nil {
				t.Fatalf("列举真实 MinIO 对象失败: %v", obj.Err)
			}
			if strings.HasSuffix(obj.Key, "/") {
				continue
			}
			fileCount++
			if videoprobe.IsVideoFile(obj.Key) {
				videos = append(videos, videoprobe.VideoCandidate{Key: obj.Key, Size: obj.Size})
			}
		}
		if fileCount == 0 {
			t.Fatalf("银河2.1 跨桶样本列举对象数不应为 0: bucket=%s prefix=%s", resolved.Bucket, resolved.Prefix)
		}
		if rep, ok := videoprobe.SelectRepresentativeVideo(model.DatasetKupasiV21, videos); ok {
			probeRes := videoprobe.ProbeMinioVideo(ctx, rawCli, resolved.Bucket, rep)
			if probeRes.ErrorMsg != "" || probeRes.DurationSec <= 0 {
				t.Fatalf("实机纯 Go HTTP Range 视频时长探测失败: %+v", probeRes)
			}
			t.Logf("实机银河2.1 跨桶+Range探测通过: bucket=%s files=%d rep=%s duration=%.3fs", resolved.Bucket, fileCount, probeRes.SourceFile, probeRes.DurationSec)
		}
	}
}
