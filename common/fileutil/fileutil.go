package fileutil

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// SafeBaseName 只保留文件名本身，防路径穿越；空名或非法名返回 ""。
func SafeBaseName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "" || name == "." || name == "/" || name == `\` {
		return ""
	}
	return name
}

// SanitizeFileName 把文件名中的非法字符替换为下划线，用于归档名等场景。
func SanitizeFileName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '/', ':', '*', '?', '"', '<', '>', '|', ' ', '\t', '\n', '\r':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), "_")
}

// PathWithin 判断 p 是否位于 dir 目录内部（不含 dir 本身）。
func PathWithin(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil || rel == "." || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// SamePath 比较两个路径，Windows 下忽略大小写。
func SamePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// IsFile 判断路径存在且不是目录。
func IsFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// IsDir 判断路径存在且是目录。
func IsDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// SplitLines 按行拆分文本，兼容 CRLF 与 LF。
func SplitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Split(s, "\n")
}
