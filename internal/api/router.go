package api

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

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

	shutdownMu   sync.RWMutex
	onShutdown   func(reason string)
	shuttingDown atomic.Bool
}

// SetShutdownTrigger 注册优雅停机触发回调（供 Web UI 点击「安全退出」时触发主进程有序停机）。
func (s *Server) SetShutdownTrigger(fn func(reason string)) {
	s.shutdownMu.Lock()
	s.onShutdown = fn
	s.shutdownMu.Unlock()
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
