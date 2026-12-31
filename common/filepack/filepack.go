// Package filepack 提供 tar.gz 归档打包能力：把若干文件或目录（递归）打成 tar.gz。
// mod_sys_scan 的“打包资源清单”与 mod_agent 的目录下载共用这里的实现。
package filepack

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

	"oputils/common/fileutil"
)

// Result 归档结果。
type Result struct {
	Archive     string
	ArchiveSize int64
	Files       int
	Dirs        int
	Links       int
	Bytes       int64
	Included    []string
	Warnings    []string
}

// Pack 将路径列表（文件或目录，目录递归）打包为 tar.gz 归档文件；outPath 为空时用默认名。
func Pack(paths []string, outPath string) (*Result, error) {
	if outPath == "" {
		outPath = DefaultArchivePath()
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

	// 归档与被归档目录同处时必须排除自身，否则会把正在写的文件打进包里
	res, err := WriteTarGz(f, paths, outAbs, tmp)
	if err != nil {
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
	res.Archive = outAbs
	if st, err := os.Stat(outAbs); err == nil {
		res.ArchiveSize = st.Size()
	}
	return res, nil
}

// WriteTarGz 把路径列表（文件或目录，目录递归）打成 tar.gz 流式写入 w。
// excludes 是需要跳过的绝对路径（一般是归档自身），避免归档把自身打进去。
func WriteTarGz(w io.Writer, paths []string, excludes ...string) (*Result, error) {
	res := &Result{}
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
			if fileutil.PathWithin(e.abs, d.abs) {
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

	excludeKeys := make([]string, 0, len(excludes))
	var excludeInfos []os.FileInfo
	for _, e := range excludes {
		abs, err := filepath.Abs(e)
		if err != nil {
			continue
		}
		key := abs
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		excludeKeys = append(excludeKeys, key)
		if st, err := os.Lstat(abs); err == nil {
			excludeInfos = append(excludeInfos, st)
		}
	}

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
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
			isOutput := false
			for _, ex := range excludeKeys {
				if key == ex {
					isOutput = true
					break
				}
			}
			if !isOutput {
				for _, exi := range excludeInfos {
					if os.SameFile(info, exi) {
						isOutput = true
						break
					}
				}
			}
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
	return res, nil
}

// DefaultArchivePath 默认归档文件名：sys-scan-<主机>-<时间>.tar.gz。
func DefaultArchivePath() string {
	host, _ := os.Hostname()
	host = fileutil.SanitizeFileName(host)
	if host == "" {
		host = "localhost"
	}
	return fmt.Sprintf("sys-scan-%s-%s.tar.gz", host, time.Now().Format("20060102-150405"))
}

func archiveNameFor(rootAbs, walkRoot, p string) string {
	rel, err := filepath.Rel(walkRoot, p)
	if err != nil || rel == "." {
		return ArchiveName(rootAbs)
	}
	base := strings.TrimSuffix(ArchiveName(rootAbs), "/")
	return base + "/" + filepath.ToSlash(rel)
}

// ArchiveName 归档内的相对路径名：去掉盘符与前导分隔符，统一用 / 分隔。
func ArchiveName(p string) string {
	p = filepath.ToSlash(filepath.Clean(p))
	p = strings.TrimLeft(p, "/")
	if len(p) >= 2 && p[1] == ':' &&
		((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) {
		p = p[:1] + p[2:]
	}
	return p
}
