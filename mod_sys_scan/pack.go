package mod_sys_scan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"oputils/common/filepack"
	"oputils/common/fileutil"
	"oputils/common/format"
)

// PackResult 归档结果；实际实现下沉到 common/filepack，agent 的目录打包共用同一套逻辑。
type PackResult struct {
	Archive     string
	ArchiveSize int64
	Files       int
	Dirs        int
	Links       int
	Bytes       int64
	Included    []string
	Warnings    []string
}

// PackPaths 将路径列表（文件或目录，目录递归）打包为 tar.gz
func PackPaths(paths []string, outPath string) (*PackResult, error) {
	res, err := filepack.Pack(paths, outPath)
	if err != nil {
		return nil, err
	}
	cp := &PackResult{
		Archive:     res.Archive,
		ArchiveSize: res.ArchiveSize,
		Files:       res.Files,
		Dirs:        res.Dirs,
		Links:       res.Links,
		Bytes:       res.Bytes,
		Included:    res.Included,
		Warnings:    res.Warnings,
	}
	return cp, nil
}

// PackFromMarkdown 读取 sys-scan 生成的 Markdown 报告中的“打包资源清单”，打包为 tar.gz
func PackFromMarkdown(mdPath, outPath string) error {
	paths, err := parsePackPaths(mdPath)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return fmt.Errorf("报告中的“打包资源清单”为空: %s", mdPath)
	}
	res, err := PackPaths(paths, outPath)
	if err != nil {
		return err
	}
	fmt.Printf("打包完成: %s\n", res.Archive)
	fmt.Printf("包含文件 %d 个、目录 %d 个、符号链接 %d 个，原始大小 %s，归档大小 %s\n",
		res.Files, res.Dirs, res.Links, format.Bytes(uint64(res.Bytes)), format.Bytes(uint64(res.ArchiveSize)))
	for _, w := range res.Warnings {
		fmt.Printf("提示: %s\n", w)
	}
	return nil
}

func parsePackPaths(mdPath string) ([]string, error) {
	b, err := os.ReadFile(mdPath)
	if err != nil {
		return nil, fmt.Errorf("读取报告失败: %w", err)
	}
	lines := fileutil.SplitLines(string(b))
	in := false
	var paths []string
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if !in {
			if line == packSectionHeading {
				in = true
			}
			continue
		}
		if strings.HasPrefix(line, "## ") {
			break
		}
		if !strings.HasPrefix(line, "- ") {
			continue
		}
		rest := strings.TrimSpace(line[2:])
		if len(rest) >= 2 && rest[0] == '`' && rest[len(rest)-1] == '`' {
			p := rest[1 : len(rest)-1]
			if p != "" {
				paths = append(paths, p)
			}
		}
	}
	if !in {
		return nil, fmt.Errorf("报告中未找到“打包资源清单”章节: %s", mdPath)
	}
	return paths, nil
}

func defaultArchivePath() string {
	return filepack.DefaultArchivePath()
}

func archiveNameFor(rootAbs, walkRoot, p string) string {
	rel, err := filepath.Rel(walkRoot, p)
	if err != nil || rel == "." {
		return archiveName(rootAbs)
	}
	base := strings.TrimSuffix(archiveName(rootAbs), "/")
	return base + "/" + filepath.ToSlash(rel)
}

func archiveName(p string) string {
	return filepack.ArchiveName(p)
}
