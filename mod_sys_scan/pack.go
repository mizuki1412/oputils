package mod_sys_scan

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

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
		res.Files, res.Dirs, res.Links, humanBytes(uint64(res.Bytes)), humanBytes(uint64(res.ArchiveSize)))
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
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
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
	host, _ := os.Hostname()
	host = sanitizeFileName(host)
	if host == "" {
		host = "localhost"
	}
	return fmt.Sprintf("sys-scan-%s-%s.tar.gz", host, time.Now().Format("20060102-150405"))
}

func sanitizeFileName(s string) string {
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

// PackPaths 将路径列表（文件或目录，目录递归）打包为 tar.gz
func PackPaths(paths []string, outPath string) (*PackResult, error) {
	if outPath == "" {
		outPath = defaultArchivePath()
	}
	outAbs, err := filepath.Abs(outPath)
	if err != nil {
		return nil, err
	}
	if dir := filepath.Dir(outAbs); dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, fmt.Errorf("创建归档目录失败: %w", err)
		}
	}
	res := &PackResult{Archive: outAbs}

	type packEntry struct {
		abs  string
		info os.FileInfo
	}
	var entries []packEntry
	seen := map[string]bool{}
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("路径无法解析，已跳过: %s (%v)", p, err))
			continue
		}
		key := abs
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		info, err := os.Lstat(abs)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("路径不存在或无法访问，已跳过: %s", p))
			continue
		}
		entries = append(entries, packEntry{abs: abs, info: info})
	}
	sort.Slice(entries, func(i, j int) bool {
		if len(entries[i].abs) != len(entries[j].abs) {
			return len(entries[i].abs) < len(entries[j].abs)
		}
		return entries[i].abs < entries[j].abs
	})
	var kept []packEntry
	var keptDirs []packEntry
	for _, e := range entries {
		covered := false
		for _, d := range keptDirs {
			if pathWithin(e.abs, d.abs) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		kept = append(kept, e)
		isDir := e.info.IsDir()
		if !isDir && e.info.Mode()&os.ModeSymlink != 0 {
			if st, err := os.Stat(e.abs); err == nil && st.IsDir() {
				isDir = true
			}
		}
		if isDir {
			keptDirs = append(keptDirs, e)
		}
	}
	if len(kept) == 0 {
		return nil, fmt.Errorf("没有可打包的有效路径")
	}
	for _, k := range kept {
		res.Included = append(res.Included, k.abs)
	}

	tmp := outAbs + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.Create(tmp)
	if err != nil {
		return nil, fmt.Errorf("创建归档文件失败: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()

	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	outKey, tmpKey := outAbs, tmp
	if runtime.GOOS == "windows" {
		outKey, tmpKey = strings.ToLower(outKey), strings.ToLower(tmpKey)
	}
	tmpInfo, _ := os.Lstat(tmp)
	var oldOutInfo os.FileInfo
	if st, err := os.Lstat(outAbs); err == nil {
		oldOutInfo = st
	}
	var walkErr error
	addPath := func(rootAbs string) bool {
		// 顶层资源是符号链接时跟随目标打包内容，避免备份出来只有链接没有实际文件
		walkRoot := rootAbs
		if li, err := os.Lstat(rootAbs); err == nil && li.Mode()&os.ModeSymlink != 0 {
			if resolved, err := filepath.EvalSymlinks(rootAbs); err == nil {
				walkRoot = resolved
			}
		}
		err := filepath.WalkDir(walkRoot, func(p string, d os.DirEntry, walkErrIn error) error {
			if walkErrIn != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("读取失败，已跳过: %s (%v)", p, walkErrIn))
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			key := p
			if runtime.GOOS == "windows" {
				key = strings.ToLower(key)
			}
			info, err := d.Info()
			if err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("读取文件信息失败，已跳过: %s (%v)", p, err))
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			isOutput := key == outKey || key == tmpKey ||
				(tmpInfo != nil && os.SameFile(info, tmpInfo)) ||
				(oldOutInfo != nil && os.SameFile(info, oldOutInfo))
			if isOutput {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			name := archiveNameFor(rootAbs, walkRoot, p)
			if name == "" {
				return nil
			}
			mode := info.Mode()
			switch {
			case mode&os.ModeSymlink != 0:
				target, err := os.Readlink(p)
				if err != nil {
					res.Warnings = append(res.Warnings, fmt.Sprintf("读取符号链接失败，已跳过: %s (%v)", p, err))
					return nil
				}
				hdr := &tar.Header{
					Name:     name,
					Typeflag: tar.TypeSymlink,
					Linkname: target,
					Mode:     0777,
					ModTime:  info.ModTime(),
				}
				if err := tw.WriteHeader(hdr); err != nil {
					walkErr = err
					return err
				}
				res.Links++
			case d.IsDir():
				hdr, err := tar.FileInfoHeader(info, "")
				if err != nil {
					res.Warnings = append(res.Warnings, fmt.Sprintf("生成归档头失败，已跳过: %s (%v)", p, err))
					return nil
				}
				hdr.Name = strings.TrimSuffix(name, "/") + "/"
				if err := tw.WriteHeader(hdr); err != nil {
					walkErr = err
					return err
				}
				res.Dirs++
			case mode.IsRegular():
				file, err := os.Open(p)
				if err != nil {
					res.Warnings = append(res.Warnings, fmt.Sprintf("打开文件失败，已跳过: %s (%v)", p, err))
					return nil
				}
				hdr, err := tar.FileInfoHeader(info, "")
				if err != nil {
					_ = file.Close()
					res.Warnings = append(res.Warnings, fmt.Sprintf("生成归档头失败，已跳过: %s (%v)", p, err))
					return nil
				}
				hdr.Name = name
				if err := tw.WriteHeader(hdr); err != nil {
					_ = file.Close()
					walkErr = err
					return err
				}
				n, err := io.Copy(tw, file)
				_ = file.Close()
				if err != nil {
					walkErr = fmt.Errorf("写入归档失败 %s: %w", p, err)
					return walkErr
				}
				res.Files++
				res.Bytes += n
			default:
				res.Warnings = append(res.Warnings, fmt.Sprintf("跳过特殊文件: %s", p))
			}
			return nil
		})
		if err != nil {
			if walkErr == nil {
				walkErr = err
			}
			return false
		}
		return true
	}
	for _, k := range kept {
		if !addPath(k.abs) {
			break
		}
	}
	if walkErr != nil {
		return nil, walkErr
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	cleanup = false
	_ = os.Remove(outAbs)
	if err := os.Rename(tmp, outAbs); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	if st, err := os.Stat(outAbs); err == nil {
		res.ArchiveSize = st.Size()
	}
	return res, nil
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
	p = filepath.ToSlash(filepath.Clean(p))
	p = strings.TrimLeft(p, "/")
	if len(p) >= 2 && p[1] == ':' &&
		((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) {
		p = p[:1] + p[2:]
	}
	return p
}
