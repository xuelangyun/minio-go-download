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

// LocalTargetInput 描述计算单条记录本地落盘目录所需的输入参数。
type LocalTargetInput struct {
	ExplicitLocalRelPath string // SQL 列 local_rel_path（最高优先级，非空时拆分为 parent_dir + folder_name）
	HasParentDir         bool   // SQL 结果集中是否显式包含 parent_dir 列（区分“显式留空无父目录”与“未提供该列”）
	ParentDir            string // SQL 列 parent_dir（支持任意多级 '/' 分隔）
	FolderName           string // SQL 列 folder_name（专属单条文件夹名）
	TaskGroup            string // 分盘亲和分组键（未提供 parent_dir 列时作为默认父目录）
	EpisodeID            string // 业务原始 ID（未提供 folder_name 列时兜底作为文件夹名）
	MinioPrefix          string // MinIO 前缀（仅在 folder_name 与 episode_id 均为空时取末段兜底）
}

// ResolvedLocalTarget 规范化后的本地目录分解结果。
type ResolvedLocalTarget struct {
	ParentDir    string // 多级相对父目录（斜杠风格，无前导/尾随 '/'，可为空）
	FolderName   string // 净化后的单条专属文件夹名（单段，保证非空）
	LocalRelPath string // 最终相对盘数据目录的路径（<parent_dir>/<folder_name> 或 <folder_name>）
}

// SanitizeRelDir 对任意多级相对目录进行逐段净化（统一转 '/'、丢弃 '.'、阻断 '..'、规避 Windows 非法字符与保留名）。
func SanitizeRelDir(raw string, maxSegRunes int) string {
	clean := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	clean = strings.Trim(clean, "/")
	if clean == "" {
		return ""
	}
	parts := strings.Split(clean, "/")
	safeParts := make([]string, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" || trimmed == "." {
			continue
		}
		if trimmed == ".." {
			safeParts = append(safeParts, "_up_")
			continue
		}
		seg := SanitizePathSegment(trimmed, maxSegRunes)
		if seg != "" {
			safeParts = append(safeParts, seg)
		}
	}
	return path.Join(safeParts...)
}

// lastNonEmptySegment 提取斜杠路径的最后一个非空段。
func lastNonEmptySegment(raw string) string {
	clean := strings.Trim(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "/")
	if clean == "" {
		return ""
	}
	if idx := strings.LastIndexByte(clean, '/'); idx >= 0 {
		return clean[idx+1:]
	}
	return clean
}

// ResolveLocalTarget 按统一优先级解耦并规范化单条记录的本地目录结构：
// 1. 若显式提供 local_rel_path，逐段净化后拆分为 parent_dir + folder_name；
// 2. 否则 folder_name 取 SQL folder_name -> episode_id -> minio_prefix 末段 -> "unknown_item"；
// 3. parent_dir 若 SQL 含 parent_dir 列则严格采用（空值表示直接置于数据根目录），否则回退为净化后的 task_group。
func ResolveLocalTarget(in LocalTargetInput) ResolvedLocalTarget {
	if strings.TrimSpace(in.ExplicitLocalRelPath) != "" {
		full := SanitizeRelDir(in.ExplicitLocalRelPath, 120)
		if full != "" && full != "." {
			parent := ""
			folder := full
			if idx := strings.LastIndexByte(full, '/'); idx >= 0 {
				parent = full[:idx]
				folder = full[idx+1:]
			}
			return ResolvedLocalTarget{
				ParentDir:    parent,
				FolderName:   folder,
				LocalRelPath: full,
			}
		}
	}

	folder := SanitizePathSegment(in.FolderName, 120)
	if folder == "" {
		folder = SanitizePathSegment(in.EpisodeID, 120)
	}
	if folder == "" {
		folder = SanitizePathSegment(lastNonEmptySegment(in.MinioPrefix), 120)
	}
	if folder == "" {
		folder = "unknown_item"
	}

	var parent string
	if in.HasParentDir {
		parent = SanitizeRelDir(in.ParentDir, 80)
	} else {
		parent = SanitizePathSegment(in.TaskGroup, 80)
	}
	if parent == "." {
		parent = ""
	}

	localRel := folder
	if parent != "" {
		localRel = path.Join(parent, folder)
	}
	return ResolvedLocalTarget{
		ParentDir:    parent,
		FolderName:   folder,
		LocalRelPath: localRel,
	}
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
