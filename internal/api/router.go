package api

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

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
	"minio-downloader/internal/webembed"
)

// Server 聚合全部后端依赖并提供 Gin HTTP 路由器。
type Server struct {
	runtimeCfg  *config.RuntimeManager
	store       *sqlite.Store
	pgClient    *pg.Client
	minioClient *minioext.Client
	querySvc    *query.Service
	manifestSvc *manifest.Service
	diskMgr     *disk.Manager
	dlMgr       *downloader.Manager
	checkerEng  *checker.Engine
	hub         *telemetry.Hub

	shutdownMu         sync.RWMutex
	onShutdown         func(reason string)
	onShutdownWithOpts func(req model.SystemShutdownRequest, reason string)
	onForceAbort       func()
	shuttingDown       atomic.Bool
	shutdownMode       string
	shutdownStartedAt  time.Time
	shutdownTimeoutSec int
	shutdownReason     string
}

// SetShutdownTrigger 注册优雅停机触发回调（向后兼容旧签名，默认按普通停机触发）。
func (s *Server) SetShutdownTrigger(fn func(reason string)) {
	s.shutdownMu.Lock()
	s.onShutdown = fn
	s.shutdownMu.Unlock()
}

// SetShutdownHandlers 注册支持 Drain 模式与随时强制中止的安全退出回调。
func (s *Server) SetShutdownHandlers(onStart func(req model.SystemShutdownRequest, reason string), onAbort func()) {
	s.shutdownMu.Lock()
	s.onShutdownWithOpts = onStart
	s.onForceAbort = onAbort
	s.shutdownMu.Unlock()
}

// MarkExternalShutdown 在进程收到 SIGINT/SIGTERM 等外部信号时同步退出状态，便于前端 SSE 实时显示收尾进度。
func (s *Server) MarkExternalShutdown(mode string, timeoutSec int, reason string) {
	s.shuttingDown.Store(true)
	s.shutdownMu.Lock()
	if s.shutdownStartedAt.IsZero() {
		s.shutdownStartedAt = time.Now()
	}
	s.shutdownMode = mode
	s.shutdownTimeoutSec = timeoutSec
	s.shutdownReason = reason
	s.shutdownMu.Unlock()
}

// ShutdownStatusSnapshot 返回当前安全退出实时状态（未处于退出流程时返回 nil，零额外 SSE 载荷）。
func (s *Server) ShutdownStatusSnapshot() *model.ShutdownStatus {
	if !s.shuttingDown.Load() {
		return nil
	}
	s.shutdownMu.RLock()
	mode := s.shutdownMode
	startedAt := s.shutdownStartedAt
	timeoutSec := s.shutdownTimeoutSec
	reason := s.shutdownReason
	s.shutdownMu.RUnlock()

	if mode == "" {
		mode = "drain"
	}
	elapsed := 0
	if !startedAt.IsZero() {
		elapsed = int(time.Since(startedAt).Seconds())
		if elapsed < 0 {
			elapsed = 0
		}
	}
	var inFlight, activeFiles int
	if s.dlMgr != nil {
		_, inFlight, activeFiles = s.dlMgr.InFlightSummary()
	}
	return &model.ShutdownStatus{
		Active:        true,
		Mode:          mode,
		InFlightItems: inFlight,
		ActiveFiles:   activeFiles,
		ElapsedSec:    elapsed,
		TimeoutSec:    timeoutSec,
		Reason:        reason,
	}
}

// NewServer 构造 HTTP API 服务器实例。
func NewServer(
	runtimeCfg *config.RuntimeManager,
	store *sqlite.Store,
	pgClient *pg.Client,
	minioClient *minioext.Client,
	querySvc *query.Service,
	manifestSvc *manifest.Service,
	diskMgr *disk.Manager,
	dlMgr *downloader.Manager,
	checkerEng *checker.Engine,
	hub *telemetry.Hub,
) *Server {
	if diskMgr != nil && dlMgr != nil {
		diskMgr.SetOnLabelSynced(dlMgr.ApplyDiskLabelUpdate)
	}
	return &Server{
		runtimeCfg:  runtimeCfg,
		store:       store,
		pgClient:    pgClient,
		minioClient: minioClient,
		querySvc:    querySvc,
		manifestSvc: manifestSvc,
		diskMgr:     diskMgr,
		dlMgr:       dlMgr,
		checkerEng:  checkerEng,
		hub:         hub,
	}
}

// NewRouter 注册全套 /api/v1 路由、CORS 中间件与内嵌 SPA 静态资源回退。
func (s *Server) NewRouter() (*gin.Engine, error) {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(corsMiddleware())

	v1 := r.Group("/api/v1")
	{
		// 1. 系统设置、连通性与安全退出
		v1.GET("/settings", s.handleGetSettings)
		v1.PUT("/settings", s.handleUpdateSettings)
		v1.PATCH("/settings/download-tuning", s.handleUpdateDownloadTuning)
		v1.POST("/settings/test-pg", s.handleTestPG)
		v1.POST("/settings/test-minio", s.handleTestMinio)
		v1.POST("/system/shutdown", s.handleSystemShutdown)

		// 2. PG 元数据、SQL 模板与查询预览
		v1.GET("/pg/tables", s.handleListPGTables)
		v1.GET("/templates", s.handleListTemplates)
		v1.POST("/templates", s.handleSaveTemplate)
		v1.DELETE("/templates/:id", s.handleDeleteTemplate)
		v1.POST("/query/preview", s.handleQueryPreview)
		v1.POST("/query/commit-manifest", s.handleCommitManifest)

		// 3. SQLite 数据集清单库
		v1.GET("/manifests", s.handleListManifests)
		v1.GET("/manifests/:id", s.handleGetManifestDetail)
		v1.GET("/manifests/:id/items", s.handleListManifestItems)
		v1.PATCH("/manifests/:id", s.handleUpdateManifest)
		v1.DELETE("/manifests/:id", s.handleDeleteManifest)

		// 4. 跨平台磁盘管理与测速
		v1.GET("/disks/scan", s.handleScanVolumes)
		v1.GET("/disks", s.handleListDisks)
		v1.POST("/disks/register", s.handleRegisterDisk)
		v1.PATCH("/disks/:uuid", s.handleUpdateDisk)
		v1.DELETE("/disks/:uuid", s.handleDeleteDisk)
		v1.POST("/disks/benchmark/batch", s.handleBenchmarkDisksBatch)
		v1.POST("/disks/:uuid/benchmark", s.handleBenchmarkDisk)

		// 5. 分盘预演与下载批次控制
		v1.POST("/downloads/plan", s.handlePlanDownload)
		v1.POST("/downloads/runs", s.handleCreateDownloadRun)
		v1.GET("/downloads/runs", s.handleListDownloadRuns)
		v1.GET("/downloads/runs/:runId", s.handleGetDownloadRunDetail)
		v1.GET("/downloads/runs/:runId/items", s.handleListDownloadRunItems)
		v1.POST("/downloads/runs/:runId/pause", s.handlePauseRun)
		v1.POST("/downloads/runs/:runId/resume", s.handleResumeRun)
		v1.POST("/downloads/runs/:runId/cancel", s.handleCancelRun)
		v1.DELETE("/downloads/runs/:runId", s.handleDeleteDownloadRun)
		v1.POST("/downloads/runs/:runId/disks/:diskUuid/force-failover", s.handleForceFailover)
		v1.POST("/downloads/runs/:runId/disks/:diskUuid/retry-online", s.handleRetryOnline)
		v1.POST("/downloads/runs/:runId/disks/:diskUuid/pause", s.handlePauseDisk)
		v1.POST("/downloads/runs/:runId/disks/:diskUuid/resume", s.handleResumeDisk)
		v1.GET("/downloads/runs/:runId/disks/:diskUuid/remove-preview", s.handlePreviewRemoveDisk)
		v1.POST("/downloads/runs/:runId/disks/:diskUuid/remove", s.handleRemoveDisk)
		v1.POST("/downloads/runs/:runId/retry-failed", s.handleRetryFailed)
		v1.POST("/downloads/runs/:runId/verify", s.handleVerifyDownloadRun)
		v1.POST("/downloads/runs/:runId/verify/requeue-missing", s.handleRequeueMissingItems)
		v1.GET("/downloads/runs/:runId/export-excel", s.handleExportDownloadRunExcel)

		// 5.1 盘间任务归类移动
		v1.POST("/consolidate/plan", s.handlePlanConsolidation)
		v1.POST("/consolidate/jobs", s.handleStartConsolidationJob)
		v1.GET("/consolidate/jobs/current", s.handleGetCurrentConsolidationJob)
		v1.POST("/consolidate/jobs/:jobId/pause", s.handlePauseConsolidationJob)
		v1.POST("/consolidate/jobs/:jobId/resume", s.handleResumeConsolidationJob)
		v1.POST("/consolidate/jobs/:jobId/cancel", s.handleCancelConsolidationJob)

		// 6. PG 数据核查中心
		v1.GET("/checker/stats", s.handleCheckerStats)
		v1.GET("/checker/jobs", s.handleListCheckJobs)
		v1.POST("/checker/jobs", s.handleStartCheckJob)
		v1.POST("/checker/jobs/:id/stop", s.handleStopCheckJob)

		// 7. SSE 实时遥测流
		v1.GET("/telemetry/stream", s.handleTelemetryStream)
	}

	spaHandler, err := webembed.NewSPAHandler()
	if err != nil {
		return nil, err
	}
	r.NoRoute(func(c *gin.Context) {
		if strings.HasPrefix(c.Request.URL.Path, "/api/") {
			c.JSON(http.StatusNotFound, model.ErrResponse(404, "API 路由不存在"))
			return
		}
		spaHandler.ServeHTTP(c.Writer, c.Request)
	})
	return r, nil
}

func corsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Access-Control-Allow-Origin", "*")
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization")
		c.Header("Access-Control-Expose-Headers", "Content-Disposition")
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

func writeOK[T any](c *gin.Context, data T) {
	c.JSON(http.StatusOK, model.OkResponse(data))
}

func writeErr(c *gin.Context, status int, msg string) {
	c.JSON(status, model.ErrResponse(status, msg))
}

func parsePageParams(c *gin.Context, defaultSize int) (int, int) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", strconv.Itoa(defaultSize)))
	if pageSize < 1 {
		pageSize = defaultSize
	}
	return page, pageSize
}
