package checker

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
	"minio-downloader/internal/pg"
)

func TestEvaluateCheckStatus(t *testing.T) {
	if s := EvaluateCheckStatus(0, 0, 0, ""); s != "empty" {
		t.Fatalf("期望 empty，实际 %s", s)
	}
	if s := EvaluateCheckStatus(5, 1, 2, ""); s != "normal" {
		t.Fatalf("期望 normal，实际 %s", s)
	}
	if s := EvaluateCheckStatus(5, 0, 2, ""); s != "missing_mcap" {
		t.Fatalf("期望 missing_mcap，实际 %s", s)
	}
	if s := EvaluateCheckStatus(5, 1, 0, ""); s != "missing_video" {
		t.Fatalf("期望 missing_video，实际 %s", s)
	}
	if s := EvaluateCheckStatus(3, 0, 0, ""); s != "partial_other" {
		t.Fatalf("期望 partial_other，实际 %s", s)
	}
	if s := EvaluateCheckStatus(5, 1, 2, "probe failed"); s != "error" {
		t.Fatalf("期望 error，实际 %s", s)
	}
}

func TestAdapterMcapAndMultiBucketRules(t *testing.T) {
	g22 := &GalbotV22Adapter{}
	if g22.IsValidMcap("a/b/data.mcap") {
		t.Fatalf("银河2.2 应排除 data.mcap")
	}
	if !g22.IsValidMcap("a/b/20261204_record0.SYNC.MCAP") {
		t.Fatalf("银河2.2 应统计普通 .mcap（忽略大小写）")
	}

	k21 := &KupasiV21Adapter{}
	if !k21.IsValidMcap("a/b/data.mcap") {
		t.Fatalf("银河2.1 应统计全部 .mcap 含 data.mcap")
	}

	cache := minioext.NewBucketCache(0)
	cache.SetBuckets([]string{"kupasi-data", "industry-zuzhuang"})
	resolved := k21.ResolveTarget(CheckTarget{
		EpisodeID: "8c8d1b742c2641fbbf98fa644c77c756",
		ParentKey: "industry-zuzhuang/data_processed/test/output/",
	}, cache)
	if resolved.Bucket != "industry-zuzhuang" || resolved.Prefix != "data_processed/test/output/8c8d1b742c2641fbbf98fa644c77c756/" {
		t.Fatalf("银河2.1 动态多桶解析错误: %+v", resolved)
	}
}

func TestStartJobDoesNotBlockSnapshotAndPreventsConcurrentStart(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("启动本地占位监听失败: %v", err)
	}
	defer ln.Close()

	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		conn, aErr := ln.Accept()
		if aErr != nil {
			return
		}
		// 挂起握手 250ms 模拟慢网络 PG 连接
		time.Sleep(250 * time.Millisecond)
		_ = conn.Close()
	}()

	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	pgCli := pg.NewClient(model.PgConnectionConfig{
		Host:     "127.0.0.1",
		Port:     port,
		Database: "minio_event",
		User:     "postgres",
		Password: "secret",
		SSLMode:  "disable",
		MaxConns: 2,
	})
	defer pgCli.Close()

	eng := NewEngine(pgCli, minioext.NewClient(model.MinioConnectionConfig{}), nil)

	firstErrCh := make(chan error, 1)
	go func() {
		_, sErr := eng.StartJob(context.Background(), model.StartCheckJobRequest{
			DatasetType: model.DatasetKupasiV21,
			Mode:        model.CheckModeIncremental,
		})
		firstErrCh <- sErr
	}()

	// 等待首个 StartJob 进入慢网络 I/O
	time.Sleep(40 * time.Millisecond)

	// ActiveJobSnapshot 不应被 StartJob 的网络 I/O 阻塞
	snapStart := time.Now()
	if snap := eng.ActiveJobSnapshot(); snap != nil {
		t.Fatalf("启动尚未完成时不应暴露 activeJob: %+v", snap)
	}
	if elapsed := time.Since(snapStart); elapsed > 100*time.Millisecond {
		t.Fatalf("ActiveJobSnapshot 被 StartJob 持锁阻塞了 %v", elapsed)
	}

	// 并发第二次 StartJob 应立即返回初始化中防重错误
	if _, err2 := eng.StartJob(context.Background(), model.StartCheckJobRequest{
		DatasetType: model.DatasetKupasiV21,
		Mode:        model.CheckModeIncremental,
	}); err2 == nil || !strings.Contains(err2.Error(), "正在初始化启动中") {
		t.Fatalf("并发 StartJob 期望返回初始化中提示，实际=%v", err2)
	}

	// 首个 StartJob 失败后 starting 标记必须复位
	if err1 := <-firstErrCh; err1 == nil {
		t.Fatalf("模拟无效 PG 应返回连接错误")
	}
	<-acceptDone

	ctxCancel, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err3 := eng.StartJob(ctxCancel, model.StartCheckJobRequest{
		DatasetType: model.DatasetKupasiV21,
		Mode:        model.CheckModeIncremental,
	}); err3 != nil && strings.Contains(err3.Error(), "正在初始化启动中") {
		t.Fatalf("StartJob 失败后 starting 标记未复位: %v", err3)
	}
}

func TestStopAllWithTimeoutWaitsForJobDone(t *testing.T) {
	eng := NewEngine(nil, nil, nil)
	if !eng.StopAllWithTimeout(50 * time.Millisecond) {
		t.Fatalf("无活跃任务时 StopAllWithTimeout 应立即返回 true")
	}

	canceled := false
	doneCh := make(chan struct{})
	eng.mu.Lock()
	eng.activeJob = &model.CheckJobSummary{CheckJobID: "chk_wait_1"}
	eng.cancelFunc = func() { canceled = true }
	eng.jobDone = doneCh
	eng.mu.Unlock()

	if eng.StopAllWithTimeout(40 * time.Millisecond) {
		t.Fatalf("doneCh 未关闭时应超时返回 false")
	}
	if !canceled {
		t.Fatalf("StopAllWithTimeout 必须先触发 cancelFunc")
	}

	go func() {
		time.Sleep(50 * time.Millisecond)
		close(doneCh)
	}()
	start := time.Now()
	if !eng.StopAllWithTimeout(500 * time.Millisecond) {
		t.Fatalf("doneCh 按时关闭时应返回 true")
	}
	if waited := time.Since(start); waited < 40*time.Millisecond {
		t.Fatalf("StopAllWithTimeout 未真正等待收尾完成，仅等待 %v", waited)
	}
}
