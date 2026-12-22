package disk

import (
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// windowsReservedNames 需规避的 Windows 保留设备名集合。
var windowsReservedNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// SanitizePathSegment 对单层目录或文件名进行跨平台非法字符净化与长度截断。
func SanitizePathSegment(raw string, maxRunes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}

	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7F {
			b.WriteByte('_')
			continue
		}
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}

	out := strings.TrimSpace(b.String())
	// Windows 禁止目录名以点号或空格结尾
	out = strings.TrimRight(out, ". ")
	out = strings.TrimLeft(out, " ")

	if out == "" || out == "." || out == ".." {
		return ""
	}

	// 按 UTF-8 字符数截断，避免中文字符从中间切裂
	if maxRunes > 0 && utf8.RuneCountInString(out) > maxRunes {
		runes := []rune(out)
		out = strings.TrimRight(string(runes[:maxRunes]), ". ")
	}
	if out == "" || out == "." || out == ".." {
		return ""
	}

	// 规避 Windows 保留设备名（含带扩展名形式如 CON.txt）
	upper := strings.ToUpper(out)
	baseUpper := upper
	if dot := strings.IndexByte(upper, '.'); dot >= 0 {
		baseUpper = upper[:dot]
	}
	if _, reserved := windowsReservedNames[baseUpper]; reserved {
		out += "_dir"
	}
	return out
}

// BuildEpisodeRelPath 按锁定模板组装单条 episode 相对盘数据目录的路径（斜杠风格，供落库与展示）：
// <task_group>/<可选 sub_task_group>/<episode_id>，当 sub_task_group 净化后为空时省略该层。
func BuildEpisodeRelPath(taskGroup, subTaskGroup, episodeID string) string {
	tg := SanitizePathSegment(taskGroup, 80)
	if tg == "" {
		tg = "default_task"
	}
	stg := SanitizePathSegment(subTaskGroup, 80)
	ep := SanitizePathSegment(episodeID, 120)
	if ep == "" {
		ep = "unknown_episode"
	}
	if stg != "" {
		return path.Join(tg, stg, ep)
	}
	return path.Join(tg, ep)
}

// SanitizeObjectRelPath 净化 MinIO 对象在 episode 内部的相对路径，彻底阻断 ".." 路径穿越。
func SanitizeObjectRelPath(rel string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")
	clean = strings.TrimLeft(clean, "/")
	if clean == "" {
		return ""
	}
	parts := strings.Split(clean, "/")
	safeParts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			// 严禁路径穿越段
			safeParts = append(safeParts, "_up_")
			continue
		}
		seg := SanitizePathSegment(p, 160)
		if seg != "" {
			safeParts = append(safeParts, seg)
		}
	}
	if len(safeParts) == 0 {
		return ""
	}
	return filepath.Join(safeParts...)
}
