package minioext

import "testing"

func TestResolveBucketAndPrefix(t *testing.T) {
	cache := NewBucketCache(0)
	cache.SetBuckets([]string{
		"rocp-data",
		"kupasi-data",
		"industry-zuzhuang",
		"industry-lingshou",
		"lingdong-data",
		"real-data",
		"tianqixindongli",
	})

	// 银河2.1 跨桶样本（文档实测关键用例）
	got := ResolveBucketAndPrefix(PathResolveInput{
		RawPath:       "industry-zuzhuang/data_processed/test/output/Factory/Pipe_fittings_connection/assemble_pipeline_supports/",
		DefaultBucket: "kupasi-data",
		EpisodeID:     "8c8d1b742c2641fbbf98fa644c77c756",
		AppendEpisode: true,
	}, cache)
	if got.Bucket != "industry-zuzhuang" {
		t.Fatalf("期望桶 industry-zuzhuang，实际 %s", got.Bucket)
	}
	wantPrefix := "data_processed/test/output/Factory/Pipe_fittings_connection/assemble_pipeline_supports/8c8d1b742c2641fbbf98fa644c77c756/"
	if got.Prefix != wantPrefix {
		t.Fatalf("期望前缀 %s，实际 %s", wantPrefix, got.Prefix)
	}

	// 幂等校验：末尾已含 episode_id 时不重复拼接
	gotIdem := ResolveBucketAndPrefix(PathResolveInput{
		RawPath:       "kupasi-data/a/b/ep001",
		DefaultBucket: "kupasi-data",
		EpisodeID:     "ep001",
		AppendEpisode: true,
	}, cache)
	if gotIdem.Bucket != "kupasi-data" || gotIdem.Prefix != "a/b/ep001/" {
		t.Fatalf("幂等拼接异常: %+v", gotIdem)
	}

	// 银河2.2 固定桶 rocp-data
	got22 := ResolveBucketAndPrefix(PathResolveInput{
		RawPath:        "collect-data/2026/job1/12345",
		ExplicitBucket: "rocp-data",
		EpisodeID:      "12345",
		AppendEpisode:  false,
	}, cache)
	if got22.Bucket != "rocp-data" || got22.Prefix != "collect-data/2026/job1/12345/" {
		t.Fatalf("银河2.2 解析异常: %+v", got22)
	}
}
