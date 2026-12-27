package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"minio-downloader/internal/api"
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
)

// telemetrySampler 聚合下载批次、PG 核查引擎与安全退出进度，为 SSE Hub 生成 500ms 遥测帧。
type telemetrySampler struct {
	dlMgr            *downloader.Manager
	checkerEng       *checker.Engine
	shutdownStatusFn func() *model.ShutdownStatus
}

func (t *telemetrySampler) SampleFrame() model.TelemetryFrame {
	var shut *model.ShutdownStatus
	if t.shutdownStatusFn != nil {
		shut = t.shutdownStatusFn()
	}
	return model.TelemetryFrame{
		TimestampMs:         time.Now().UnixMilli(),
		ActiveRuns:          t.dlMgr.ActiveRunsTelemetry(),
		ActiveCheck:         t.checkerEng.ActiveJobSnapshot(),
		ActiveConsolidation: t.dlMgr.ActiveConsolidationTelemetry(),
		Shutdown:            shut,
	}
}

func main() {
	var (
		dataDir    string
		listenAddr string
	)
	flag.StringVar(&dataDir, "data-dir", ".", "本地运行数据目录（存放 downloader.db 与日志）")
	flag.StringVar(&listenAddr, "addr", "", "HTTP 监听地址覆盖（默认 0.0.0.0:8080）")
	flag.Parse()

	baseCfg := config.DefaultConfig()
	if dataDir != "" {
		baseCfg.Server.DataDir = dataDir
	}

	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	// 初始化本地 SQLite WAL 存储（单写池 + 多读池）
	dbPath := filepath.Join(baseCfg.Server.DataDir, "downloader.db")
	store, err := sqlite.Open(rootCtx, dbPath)
	if err != nil {
		log.Fatalf("初始化 SQLite 失败: %v", err)
	}
	defer func() {
		if cErr := store.Close(); cErr != nil {
			log.Printf("关闭 SQLite 警告: %v", cErr)
		}
	}()

	// 恢复上次异常退出残留的 RUNNING 状态，避免假死
	_ = store.ResetInterruptedRuns(rootCtx)
	_ = store.ResetInterruptedCheckJobs(rootCtx)

	runtimeCfg, err := config.NewRuntimeManager(rootCtx, baseCfg, store)
	if err != nil {
		log.Fatalf("初始化运行时配置失败: %v", err)
	}

	curCfg := runtimeCfg.Get()
	pgClient := pg.NewClient(curCfg.PG)
	defer pgClient.Close()

	minioClient := minioext.NewClient(curCfg.MinIO)
	querySvc := query.NewService(pgClient, minioClient, store)
	manifestSvc := manifest.NewService(store)
	diskMgr := disk.NewManager(store)
	diskMgr.SetTuningProvider(func() model.DownloadTuningConfig {
		return runtimeCfg.Get().DownloadTuning
	})
	diskMgr.OptimizeOnlineDisks(rootCtx)
	dlMgr := downloader.NewManager(store, manifestSvc, diskMgr, minioClient, runtimeCfg)
	checkerEng := checker.NewEngine(pgClient, minioClient, store)

	sampler := &telemetrySampler{
		dlMgr:      dlMgr,
		checkerEng: checkerEng,
	}
	hub := telemetry.NewHub(sampler)
	go hub.Run(rootCtx)

	apiServer := api.NewServer(
		runtimeCfg, store, pgClient, minioClient,
		querySvc, manifestSvc, diskMgr, dlMgr, checkerEng, hub,
	)
	sampler.shutdownStatusFn = apiServer.ShutdownStatusSnapshot

	type shutdownRequestSignal struct {
		drainInFlight bool
		timeout       time.Duration
		reason        string
	}
	webShutdownCh := make(chan shutdownRequestSignal, 1)
	abortCh := make(chan struct{})
	var abortOnce sync.Once
	triggerForceAbort := func() {
		abortOnce.Do(func() {
			close(abortCh)
		})
	}
	apiServer.SetShutdownHandlers(
		func(req model.SystemShutdownRequest, reason string) {
			drain := true
			if req.DrainInFlight != nil {
				drain = *req.DrainInFlight
			}
			timeout := time.Duration(req.DrainTimeoutSec) * time.Second
			if drain && timeout <= 0 {
				timeout = 180 * time.Second
			}
			select {
			case webShutdownCh <- shutdownRequestSignal{
				drainInFlight: drain,
				timeout:       timeout,
				reason:        reason,
			}:
			default:
			}
		},
		triggerForceAbort,
	)
	router, err := apiServer.NewRouter()
	if err != nil {
		log.Fatalf("初始化 HTTP 路由失败: %v", err)
	}

	addr := listenAddr
	if addr == "" {
		addr = fmt.Sprintf("%s:%d", curCfg.Server.Host, curCfg.Server.Port)
	}
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           router,
		ReadHeaderTimeout: 15 * time.Second,
	}

	// 监听 SIGINT / SIGTERM 与 Web UI 安全退出请求（缓冲区为 2，确保二次信号可立刻强退）
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	go func() {
		log.Printf("MinIO 多盘高速核查与下载系统已启动: http://%s (SQLite: %s)", addr, dbPath)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("HTTP 服务异常退出: %v", err)
		}
	}()

	var drainInFlight bool
	var drainTimeout time.Duration
	select {
	case sig := <-sigCh:
		// 系统信号（如 Ctrl+C / systemd stop）：默认给 15s 短收尾窗口，再次收到信号立即强退
		drainInFlight = true
		drainTimeout = 15 * time.Second
		apiServer.MarkExternalShutdown("drain", 15, fmt.Sprintf("收到系统信号 %v", sig))
		log.Printf("收到系统信号 %v，开始等待在途下载收尾（最长 15s，再次发送信号可立即中止）...", sig)
	case req := <-webShutdownCh:
		drainInFlight = req.drainInFlight
		drainTimeout = req.timeout
		if drainInFlight {
			log.Printf("收到安全退出指令 (%s)，开始等待在途下载落盘（最长 %v）...", req.reason, drainTimeout)
		} else {
			log.Printf("收到立即安全退出指令 (%s)，开始中止在途传输并停机...", req.reason)
		}
	}

	// 收尾等待期间监听二次系统信号，随时允许立刻中止退出
	drainDone := make(chan struct{})
	go func() {
		select {
		case sig2 := <-sigCh:
			log.Printf("安全退出收尾期间收到系统信号 %v，立即转为强制中止...", sig2)
			apiServer.MarkExternalShutdown("immediate", 0, fmt.Sprintf("收到信号 %v 强制中止", sig2))
			triggerForceAbort()
		case <-drainDone:
		}
	}()

	// 收尾期间保持 HTTP 与 SSE 在线，让前端实时看到剩余在途条数并可随时点击「立即中止退出」
	checkerEng.StopAll()
	dlMgr.ShutdownWithOptions(downloader.ShutdownOptions{
		DrainInFlight: drainInFlight,
		DrainTimeout:  drainTimeout,
		AbortCh:       abortCh,
	})
	close(drainDone)

	// 所有在途下载与 SQLite 统计均已落盘后，再停止 SSE Hub 与 HTTP 服务
	rootCancel()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP 优雅停机超时: %v", err)
	}
	log.Printf("服务已安全退出。")
}
