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

// telemetrySampler 聚合下载批次与 PG 核查引擎状态，为 SSE Hub 生成 500ms 遥测帧。
type telemetrySampler struct {
	dlMgr      *downloader.Manager
	checkerEng *checker.Engine
}

func (t *telemetrySampler) SampleFrame() model.TelemetryFrame {
	return model.TelemetryFrame{
		TimestampMs: time.Now().UnixMilli(),
		ActiveRuns:  t.dlMgr.ActiveRunsTelemetry(),
		ActiveCheck: t.checkerEng.ActiveJobSnapshot(),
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
	dlMgr := downloader.NewManager(store, manifestSvc, diskMgr, minioClient, runtimeCfg)
	checkerEng := checker.NewEngine(pgClient, minioClient, store)

	hub := telemetry.NewHub(&telemetrySampler{
		dlMgr:      dlMgr,
		checkerEng: checkerEng,
	})
	go hub.Run(rootCtx)

	apiServer := api.NewServer(
		runtimeCfg, store, pgClient, minioClient,
		querySvc, manifestSvc, diskMgr, dlMgr, checkerEng, hub,
	)
	webShutdownCh := make(chan string, 1)
	apiServer.SetShutdownTrigger(func(reason string) {
		select {
		case webShutdownCh <- reason:
		default:
		}
	})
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

	// 监听 SIGINT / SIGTERM 与 Web UI 安全退出请求
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	go func() {
		log.Printf("MinIO 多盘高速核查与下载系统已启动: http://%s (SQLite: %s)", addr, dbPath)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("HTTP 服务异常退出: %v", err)
		}
	}()

	select {
	case sig := <-sigCh:
		log.Printf("收到系统信号 %v，开始优雅停机...", sig)
	case reason := <-webShutdownCh:
		log.Printf("收到安全退出指令 (%s)，开始优雅停机...", reason)
	}
	rootCancel()

	// 先暂停在途下载与核查，确保 .staging 清理完毕且当前批次状态刷新到 SQLite
	dlMgr.Shutdown()
	checkerEng.StopAll()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP 优雅停机超时: %v", err)
	}
	log.Printf("服务已安全退出。")
}
