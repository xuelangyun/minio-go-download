package query

import (
	"fmt"
	"strings"
)

// ValidateReadOnlySQL 校验自由 SQL 为单条只读 SELECT/WITH 语句并去除末尾分号。
func ValidateReadOnlySQL(raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", fmt.Errorf("SQL 语句不能为空")
	}

	// 去除末尾允许出现的单个分号
	cleaned = strings.TrimRight(cleaned, " \t\r\n")
	if strings.HasSuffix(cleaned, ";") {
		cleaned = strings.TrimRight(cleaned[:len(cleaned)-1], " \t\r\n")
	}
	if cleaned == "" {
		return "", fmt.Errorf("SQL 语句不能为空")
	}

	// 扫描词法状态，禁止在字符串与注释外部出现额外分号（防多语句注入）
	if hasUnquotedSemicolon(cleaned) {
		return "", fmt.Errorf("仅允许执行单条 SQL 查询语句，禁止包含多条分号分隔语句")
	}

	firstKeyword := extractLeadingKeyword(cleaned)
	if firstKeyword != "SELECT" && firstKeyword != "WITH" {
		return "", fmt.Errorf("仅允许只读 SELECT 或 WITH 查询语句，当前起始关键字: %s", firstKeyword)
	}

	// 防御性拦截在 WITH CTE 中混入写关键字
	if hasForbiddenWriteKeyword(cleaned) {
		return "", fmt.Errorf("检测到禁止的写操作关键字，SQL 工作台严格只读")
	}
	return cleaned, nil
}

// ContractCheckResult 标准 SQL 输出列契约检查结果。
type ContractCheckResult struct {
	Columns             []string // 原始列名
	Roles               []string // 对应契约角色
	MissingRequiredCols []string // 缺失的必填列描述
	Valid               bool     // 是否满足固化清单条件
	EpisodeIdx          int      // episode_id 列索引（-1 表示不存在）
	MinioPathIdx        int      // minio_path 列索引
	BucketIdx           int      // bucket 列索引
	MinioPrefixIdx      int      // minio_prefix 列索引
	TaskGroupIdx        int      // task_group 列索引（分盘亲和分组键）
	ParentDirIdx        int      // parent_dir 列索引（本地多级相对父目录，-1 表示未显式提供）
	FolderNameIdx       int      // folder_name 列索引（单条专属文件夹名）
	LocalRelPathIdx     int      // local_rel_path 列索引（完整相对路径直出覆盖）
	ExpectedSizeIdx     int      // expected_size 列索引
	DurationIdx         int      // duration 列索引
	DatasetTypeIdx      int      // dataset_type 列索引
}

// CheckContractColumns 根据列名列表识别标准契约角色并检查必填列。
func CheckContractColumns(colNames []string) ContractCheckResult {
	res := ContractCheckResult{
		Columns:         colNames,
		Roles:           make([]string, len(colNames)),
		EpisodeIdx:      -1,
		MinioPathIdx:    -1,
		BucketIdx:       -1,
		MinioPrefixIdx:  -1,
		TaskGroupIdx:    -1,
		ParentDirIdx:    -1,
		FolderNameIdx:   -1,
		LocalRelPathIdx: -1,
		ExpectedSizeIdx: -1,
		DurationIdx:     -1,
		DatasetTypeIdx:  -1,
	}
	for i, name := range colNames {
		lower := strings.ToLower(strings.TrimSpace(name))
		role := "extra"
		switch lower {
		case "episode_id":
			role = "episode_id"
			if res.EpisodeIdx == -1 {
				res.EpisodeIdx = i
			}
		case "minio_path":
			role = "minio_path"
			if res.MinioPathIdx == -1 {
				res.MinioPathIdx = i
			}
		case "bucket":
			role = "bucket"
			if res.BucketIdx == -1 {
				res.BucketIdx = i
			}
		case "minio_prefix":
			role = "minio_prefix"
			if res.MinioPrefixIdx == -1 {
				res.MinioPrefixIdx = i
			}
		case "task_group":
			role = "task_group"
			if res.TaskGroupIdx == -1 {
				res.TaskGroupIdx = i
			}
		case "parent_dir":
			role = "parent_dir"
			if res.ParentDirIdx == -1 {
				res.ParentDirIdx = i
			}
		case "folder_name":
			role = "folder_name"
			if res.FolderNameIdx == -1 {
				res.FolderNameIdx = i
			}
		case "local_rel_path":
			role = "local_rel_path"
			if res.LocalRelPathIdx == -1 {
				res.LocalRelPathIdx = i
			}
		case "expected_size":
			role = "expected_size"
			if res.ExpectedSizeIdx == -1 {
				res.ExpectedSizeIdx = i
			}
		case "duration":
			role = "duration"
			if res.DurationIdx == -1 {
				res.DurationIdx = i
			}
		case "dataset_type":
			role = "dataset_type"
			if res.DatasetTypeIdx == -1 {
				res.DatasetTypeIdx = i
			}
		}
		res.Roles[i] = role
	}

	missing := make([]string, 0)
	if res.EpisodeIdx == -1 {
		missing = append(missing, "episode_id")
	}
	hasPath := res.MinioPathIdx != -1 || (res.BucketIdx != -1 && res.MinioPrefixIdx != -1)
	if !hasPath {
		missing = append(missing, "minio_path 或 (bucket + minio_prefix)")
	}
	res.MissingRequiredCols = missing
	res.Valid = len(missing) == 0
	return res
}

// hasUnquotedSemicolon 检测 SQL 字符串字面量与注释之外是否存在分号。
func hasUnquotedSemicolon(s string) bool {
	inSingle := false
	inDouble := false
	inLineComment := false
	inBlockComment := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		var next byte
		if i+1 < len(s) {
			next = s[i+1]
		}
		if inLineComment {
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			if ch == '*' && next == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				if next == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if inDouble {
			if ch == '"' {
				if next == '"' {
					i++
					continue
				}
				inDouble = false
			}
			continue
		}
		if ch == '-' && next == '-' {
			inLineComment = true
			i++
			continue
		}
		if ch == '/' && next == '*' {
			inBlockComment = true
			i++
			continue
		}
		if ch == '\'' {
			inSingle = true
			continue
		}
		if ch == '"' {
			inDouble = true
			continue
		}
		if ch == ';' {
			return true
		}
	}
	return false
}

// extractLeadingKeyword 跳过前导空白和 SQL 注释后提取首个关键字。
func extractLeadingKeyword(s string) string {
	i := 0
	n := len(s)
	for i < n {
		// 跳过空白
		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
			i++
		}
		if i+1 < n && s[i] == '-' && s[i+1] == '-' {
			i += 2
			for i < n && s[i] != '\n' {
				i++
			}
			continue
		}
		if i+1 < n && s[i] == '/' && s[i+1] == '*' {
			i += 2
			for i+1 < n && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		break
	}
	start := i
	for i < n && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z')) {
		i++
	}
	return strings.ToUpper(s[start:i])
}

// hasForbiddenWriteKeyword 检测字面量与注释之外是否出现危险写操作关键字。
func hasForbiddenWriteKeyword(s string) bool {
	tokens := tokenizeOutsideStrings(s)
	forbidden := map[string]struct{}{
		"INSERT":   {},
		"UPDATE":   {},
		"DELETE":   {},
		"DROP":     {},
		"TRUNCATE": {},
		"ALTER":    {},
		"CREATE":   {},
		"GRANT":    {},
		"REVOKE":   {},
		"COPY":     {},
		"CALL":     {},
	}
	for _, tok := range tokens {
		if _, bad := forbidden[tok]; bad {
			return true
		}
	}
	return false
}

// tokenizeOutsideStrings 提取 SQL 注释与引号外部的标识符单词（大写）。
func tokenizeOutsideStrings(s string) []string {
	var out []string
	inSingle := false
	inDouble := false
	inLineComment := false
	inBlockComment := false
	n := len(s)

	for i := 0; i < n; i++ {
		ch := s[i]
		var next byte
		if i+1 < n {
			next = s[i+1]
		}
		if inLineComment {
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			if ch == '*' && next == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				if next == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if inDouble {
			if ch == '"' {
				if next == '"' {
					i++
					continue
				}
				inDouble = false
			}
			continue
		}
		if ch == '-' && next == '-' {
			inLineComment = true
			i++
			continue
		}
		if ch == '/' && next == '*' {
			inBlockComment = true
			i++
			continue
		}
		if ch == '\'' {
			inSingle = true
			continue
		}
		if ch == '"' {
			inDouble = true
			continue
		}
		if isWordChar(ch) {
			start := i
			for i < n && isWordChar(s[i]) {
				i++
			}
			out = append(out, strings.ToUpper(s[start:i]))
			i--
		}
	}
	return out
}

func isWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}
