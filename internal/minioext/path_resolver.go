package minioext

import "strings"

// PathResolveInput 统一 MinIO 路径解析入参。
type PathResolveInput struct {
	RawPath        string // SQL 返回的原始 minio_path 或 parent_key
	ExplicitBucket string // 显式指定的桶名（可为空，优先于首段推断）
	DefaultBucket  string // 兜底默认桶名（如银河2.2 为 rocp-data，银河2.1 为 kupasi-data）
	EpisodeID      string // 当前 episode_id（用于必要时拼接末段目录）
	AppendEpisode  bool   // 是否要求末段幂等包含 EpisodeID（银河2.1 为 true，银河2.2 为 false）
}

// ResolvedMinioTarget 解析后的规范 MinIO 桶与前缀。
type ResolvedMinioTarget struct {
	Bucket string // 真实存在的目标 MinIO 桶名
	Prefix string // 不含前导 '/' 且以 '/' 结尾的目录前缀
}

// BucketLookup 提供已存在桶名的快速集合查询（由 ListBuckets TTL 缓存实现）。
type BucketLookup interface {
	HasBucket(name string) bool
}

// ResolveBucketAndPrefix 动态剥离首段真实桶名并幂等拼接 episode_id。
func ResolveBucketAndPrefix(in PathResolveInput, lookup BucketLookup) ResolvedMinioTarget {
	cleaned := strings.ReplaceAll(strings.TrimSpace(in.RawPath), "\\", "/")
	cleaned = strings.Trim(cleaned, "/")
	bucket := strings.TrimSpace(in.ExplicitBucket)

	// 1. 若未显式传桶名，检查 RawPath 首段是否为 MinIO 中真实存在的桶名
	if bucket == "" && cleaned != "" {
		firstSeg, rest, hasSlash := strings.Cut(cleaned, "/")
		if lookup != nil && lookup.HasBucket(firstSeg) {
			bucket = firstSeg
			if hasSlash {
				cleaned = strings.Trim(rest, "/")
			} else {
				cleaned = ""
			}
		}
	}

	// 2. 若仍未确定桶名则回退到默认桶，并防呆剥离重复的默认桶前缀
	if bucket == "" {
		bucket = strings.TrimSpace(in.DefaultBucket)
	}
	if bucket != "" {
		prefixTag := bucket + "/"
		if strings.HasPrefix(cleaned, prefixTag) {
			cleaned = strings.Trim(strings.TrimPrefix(cleaned, prefixTag), "/")
		} else if cleaned == bucket {
			cleaned = ""
		}
	}

	// 3. 按数据集规则幂等拼接 episode_id（末段已包含时禁止重复拼接）
	ep := strings.Trim(strings.TrimSpace(in.EpisodeID), "/")
	if in.AppendEpisode && ep != "" {
		if cleaned == "" {
			cleaned = ep
		} else if cleaned != ep && !strings.HasSuffix(cleaned, "/"+ep) {
			cleaned = cleaned + "/" + ep
		}
	}

	if cleaned != "" {
		cleaned += "/"
	}
	return ResolvedMinioTarget{
		Bucket: bucket,
		Prefix: cleaned,
	}
}
