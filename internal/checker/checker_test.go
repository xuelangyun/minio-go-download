package checker

import (
	"testing"

	"minio-downloader/internal/minioext"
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
