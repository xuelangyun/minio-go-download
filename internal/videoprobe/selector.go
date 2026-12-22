package videoprobe

import (
	"path"
	"sort"
	"strings"
)

// VideoCandidate 表示单个可参与时长探测的视频对象元信息。
type VideoCandidate struct {
	Key  string // MinIO 对象完整键名
	Size int64  // 对象字节大小
}

// IsVideoFile 判断对象键是否属于受统计的视频后缀。
func IsVideoFile(key string) bool {
	ext := strings.ToLower(path.Ext(key))
	switch ext {
	case ".mp4", ".mov", ".mkv", ".avi":
		return true
	default:
		return false
	}
}

// SelectRepresentativeVideo 根据数据集口径优先级选取代表视频。
// 注意：若最高优先级文件为 0 字节仍返回该文件，由上层探测阶段记录“代表视频文件大小为0”。
func SelectRepresentativeVideo(datasetType string, videos []VideoCandidate) (VideoCandidate, bool) {
	if len(videos) == 0 {
		return VideoCandidate{}, false
	}
	ranked := make([]VideoCandidate, len(videos))
	copy(ranked, videos)

	sort.SliceStable(ranked, func(i, j int) bool {
		pi := videoPriority(datasetType, ranked[i].Key)
		pj := videoPriority(datasetType, ranked[j].Key)
		if pi != pj {
			return pi < pj
		}
		// 同优先级优先非空文件
		iNonEmpty := ranked[i].Size > 0
		jNonEmpty := ranked[j].Size > 0
		if iNonEmpty != jNonEmpty {
			return iNonEmpty
		}
		return ranked[i].Key < ranked[j].Key
	})
	return ranked[0], true
}

// videoPriority 返回代表视频的优先级数值（越小优先级越高）。
func videoPriority(datasetType, key string) int {
	base := strings.ToLower(path.Base(key))
	if datasetType == "kupasi_v21" {
		switch {
		case base == "camera_head_color.mp4" || base == "camera_head_left_color.mp4":
			return 1
		case strings.Contains(base, "head_left"):
			return 2
		case strings.Contains(base, "head_color") || strings.Contains(base, "camera_head"):
			return 3
		case strings.Contains(base, "head_right"):
			return 4
		case strings.Contains(base, "hand_left"):
			return 5
		case strings.Contains(base, "hand_right"):
			return 6
		default:
			return 99
		}
	}

	// 默认按银河2.2 优先级规则
	switch {
	case base == "camera_head_left_color.mp4":
		return 1
	case strings.Contains(base, "head_left"):
		return 2
	case base == "camera_head_right_color.mp4" || strings.Contains(base, "head_right"):
		return 3
	case base == "camera_hand_left_color.mp4" || strings.Contains(base, "hand_left"):
		return 4
	case base == "camera_hand_right_color.mp4" || strings.Contains(base, "hand_right"):
		return 5
	default:
		return 99
	}
}
