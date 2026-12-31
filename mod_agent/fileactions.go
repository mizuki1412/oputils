package mod_agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"oputils/common/filepack"
	"oputils/common/fileutil"
)

// 文件类动作名。
const (
	// ActionFileList 列目录（只读）。
	ActionFileList = "file.list"
	// ActionFilePull 中心拉取终端上的文件或目录（只读，方向为终端→中心）。
	ActionFilePull = "file.pull"
	// ActionFilePush 中心推送文件到终端（写，默认关闭）。
	ActionFilePush = "file.push"
)

// 文件传输类型。
const (
	// TransferKindFile 单文件。
	TransferKindFile = "file"
	// TransferKindDir 目录打包传输。
	TransferKindDir = "dir"
)

// 文件传输相关的限制。
const (
	// MaxListEntries 单次目录清单最大条目数。
	MaxListEntries = 5000
	// MaxListDepth 目录清单递归深度上限。
	MaxListDepth = 8
	// DefaultFileTimeout 文件传输动作默认超时。
	DefaultFileTimeout = 5 * time.Minute
	// MaxFileSize 单文件传输大小上限（默认 2GB）。
	MaxFileSize int64 = 2 << 30
)

// FileAccess 终端本地文件访问范围：所有文件动作的路径必须落在这些根目录内。
// 为空表示完全禁止文件类动作。
type FileAccess struct {
	// Roots 允许访问的根目录（绝对路径）。
	Roots []string
}

// NewFileAccess 构造文件访问范围；roots 会被规整为绝对路径。
func NewFileAccess(roots []string) *FileAccess {
	out := &FileAccess{}
	seen := map[string]bool{}
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		abs, err := filepath.Abs(r)
		if err != nil {
			continue
		}
		abs = filepath.Clean(abs)
		// 展开软链与 Windows 短路径，保证与后续解析出的路径形式一致
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = filepath.Clean(resolved)
		}
		key := abs
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out.Roots = append(out.Roots, abs)
	}
	return out
}

// Enabled 是否开放了文件访问。
func (f *FileAccess) Enabled() bool {
	return f != nil && len(f.Roots) > 0
}

// RootDir 返回第一个允许的根目录；没有配置时返回空串。
func (f *FileAccess) RootDir() string {
	if !f.Enabled() {
		return ""
	}
	return f.Roots[0]
}

// Resolve 把用户给的路径解析为绝对路径，并校验其落在允许的根目录内。
// 相对路径以 base 为基准解析；base 为空时用当前工作目录。
func (f *FileAccess) Resolve(base, path string) (string, error) {
	if !f.Enabled() {
		return "", errors.New("终端未开放文件访问范围")
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("路径不能为空")
	}
	if strings.ContainsRune(path, 0) {
		return "", errors.New("路径包含非法字符")
	}
	abs := path
	if !filepath.IsAbs(abs) {
		if base == "" {
			wd, err := os.Getwd()
			if err != nil {
				return "", fmt.Errorf("获取工作目录失败: %w", err)
			}
			base = wd
		}
		abs = filepath.Join(base, path)
	}
	abs = filepath.Clean(abs)
	// 规范化路径形式：展开软链与 Windows 短路径，避免同一路径两种写法绕过范围校验
	abs = canonicalPath(abs)
	for _, root := range f.Roots {
		if fileutil.SamePath(abs, root) {
			return abs, nil
		}
		if fileutil.PathWithin(abs, root) {
			return abs, nil
		}
	}
	return "", fmt.Errorf("路径 %s 不在允许的访问范围内", path)
}

// canonicalPath 把路径规整为规范形式：能整体解析时直接解析软链；
// 路径尚不存在时解析其父目录再拼回文件名，保证与根目录的形式一致。
func canonicalPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	dir, base := filepath.Split(p)
	dir = filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Join(filepath.Clean(resolved), base)
	}
	return p
}

// FileListParams file.list 参数。
type FileListParams struct {
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}

// FileListResult file.list 返回。
type FileListResult struct {
	Path    string      `json:"path"`
	Entries []FileEntry `json:"entries"`
	Total   int         `json:"total"`
	Trunc   bool        `json:"truncated,omitempty"`
}

// FilePullParams file.pull 参数。
type FilePullParams struct {
	Path string `json:"path"`
	// Transfer 传输会话 ID；中心下发时带上，终端按此 ID 发数据帧。
	Transfer string `json:"transfer,omitempty"`
}

// FilePushParams file.push 参数。
type FilePushParams struct {
	Path string `json:"path"`
	// Name 落地文件名；为空时用目标路径的文件名。
	Name string `json:"name,omitempty"`
	// Transfer 传输会话 ID；中心下发时带上，终端按此 ID 接收数据帧。
	Transfer string `json:"transfer,omitempty"`
}

// FilePullResult file.pull 返回：只给元数据，文件内容走传输帧。
type FilePullResult struct {
	Transfer string `json:"transfer"`
	Kind     string `json:"kind"`
	Path     string `json:"path"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256,omitempty"`
}

// FilePushResult file.push 返回。
type FilePushResult struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func newFileListAction(access *FileAccess) *Action {
	return &Action{
		Name:    ActionFileList,
		Version: 1,
		Risk:    RiskRead,
		Timeout: 60 * time.Second,
		Validate: func(raw json.RawMessage) (any, error) {
			var p FileListParams
			if err := strictDecode(raw, &p); err != nil {
				return nil, err
			}
			p.Path = strings.TrimSpace(p.Path)
			if p.Path == "" {
				return nil, errors.New("path 不能为空")
			}
			if len(p.Path) > 4096 {
				return nil, errors.New("path 长度不能超过 4096")
			}
			return p, nil
		},
		Run: func(ctx context.Context, env *ActionEnv, params any) (any, error) {
			p := params.(FileListParams)
			abs, err := access.Resolve("", p.Path)
			if err != nil {
				return nil, err
			}
			st, err := os.Stat(abs)
			if err != nil {
				return nil, fmt.Errorf("读取路径失败: %w", err)
			}
			if !st.IsDir() {
				return nil, errors.New("path 必须指向目录")
			}
			entries, truncated, err := listDir(abs, p.Recursive, MaxListDepth)
			if err != nil {
				return nil, err
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return FileListResult{Path: abs, Entries: entries, Total: len(entries), Trunc: truncated}, nil
		},
	}
}

// listDir 列出目录内容；recursive 为真时递归，深度上限 depth。
func listDir(root string, recursive bool, depth int) ([]FileEntry, bool, error) {
	var entries []FileEntry
	truncated := false
	var walk func(dir string, level int) error
	walk = func(dir string, level int) error {
		if level > depth {
			return nil
		}
		items, err := os.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("读取目录失败 %s: %w", dir, err)
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Name() < items[j].Name() })
		for _, it := range items {
			if len(entries) >= MaxListEntries {
				truncated = true
				return nil
			}
			info, err := it.Info()
			if err != nil {
				continue
			}
			abs := filepath.Join(dir, it.Name())
			entries = append(entries, FileEntry{
				Path:     abs,
				Name:     it.Name(),
				Size:     info.Size(),
				Mode:     uint32(info.Mode().Perm()),
				Modified: info.ModTime().Unix(),
				IsDir:    it.IsDir(),
			})
			if recursive && it.IsDir() {
				if err := walk(abs, level+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root, 1); err != nil {
		return nil, truncated, err
	}
	return entries, truncated, nil
}

// newFilePullAction 构造 file.pull：校验路径与大小后交给传输层流式发送。
func newFilePullAction(access *FileAccess, transfer *TransferManager) *Action {
	return &Action{
		Name:    ActionFilePull,
		Version: 1,
		Risk:    RiskRead,
		Timeout: DefaultFileTimeout,
		Validate: func(raw json.RawMessage) (any, error) {
			var p FilePullParams
			if err := strictDecode(raw, &p); err != nil {
				return nil, err
			}
			p.Path = strings.TrimSpace(p.Path)
			p.Transfer = strings.TrimSpace(p.Transfer)
			if p.Path == "" {
				return nil, errors.New("path 不能为空")
			}
			if len(p.Path) > 4096 {
				return nil, errors.New("path 长度不能超过 4096")
			}
			if p.Transfer != "" {
				if _, err := ParseTransferID(p.Transfer); err != nil {
					return nil, fmt.Errorf("transfer 不合法: %w", err)
				}
			}
			return p, nil
		},
		Run: func(ctx context.Context, env *ActionEnv, params any) (any, error) {
			p := params.(FilePullParams)
			abs, err := access.Resolve("", p.Path)
			if err != nil {
				return nil, err
			}
			st, err := os.Stat(abs)
			if err != nil {
				return nil, fmt.Errorf("读取路径失败: %w", err)
			}
			if transfer == nil {
				return nil, errors.New("当前进程未注册文件传输通道")
			}
			if st.IsDir() {
				// 目录统一打成 tar.gz 传输，避免逐文件往返
				return transfer.PackDir(ctx, abs, p.Transfer)
			}
			if st.Size() > MaxFileSize {
				return nil, fmt.Errorf("文件超过大小上限 %d 字节", MaxFileSize)
			}
			return transfer.SendFile(ctx, abs, p.Transfer)
		},
	}
}

// newFilePushAction 构造 file.push：写动作，需本地白名单 + approval_id。
func newFilePushAction(access *FileAccess, transfer *TransferManager) *Action {
	return &Action{
		Name:    ActionFilePush,
		Version: 1,
		Risk:    RiskWrite,
		Timeout: DefaultFileTimeout,
		Validate: func(raw json.RawMessage) (any, error) {
			var p FilePushParams
			if err := strictDecode(raw, &p); err != nil {
				return nil, err
			}
			p.Path = strings.TrimSpace(p.Path)
			p.Name = strings.TrimSpace(p.Name)
			p.Transfer = strings.TrimSpace(p.Transfer)
			if p.Path == "" {
				return nil, errors.New("path 不能为空")
			}
			if len(p.Path) > 4096 {
				return nil, errors.New("path 长度不能超过 4096")
			}
			if p.Name != "" {
				// 只允许纯文件名，避免落地时出现目录穿越
				if p.Name != fileutil.SafeBaseName(p.Name) {
					return nil, errors.New("name 必须是纯文件名")
				}
				if len(p.Name) > 255 {
					return nil, errors.New("name 长度不能超过 255")
				}
			}
			if p.Transfer != "" {
				if _, err := ParseTransferID(p.Transfer); err != nil {
					return nil, fmt.Errorf("transfer 不合法: %w", err)
				}
			}
			return p, nil
		},
		AuthorizeWrite: func(rule *WriteRule, params any) error {
			p := params.(FilePushParams)
			if len(rule.Paths) == 0 {
				return errors.New("file.push 未配置 allowed_writes.paths 白名单")
			}
			abs, err := access.Resolve("", p.Path)
			if err != nil {
				return err
			}
			for _, allowed := range rule.Paths {
				allowed = strings.TrimSpace(allowed)
				if allowed == "" {
					continue
				}
				target := allowed
				if !filepath.IsAbs(target) {
					target = filepath.Join(access.RootDir(), target)
				}
				target = canonicalPath(filepath.Clean(target))
				if fileutil.SamePath(abs, target) || fileutil.PathWithin(abs, target) {
					return nil
				}
			}
			return fmt.Errorf("路径 %s 不在本地 allowed_writes 白名单中", p.Path)
		},
		PreRun: func(ctx context.Context, env *ActionEnv, params any) error {
			// 中心会在指令结果回来之前就开始发传输帧，必须先登记会话
			p := params.(FilePushParams)
			if transfer == nil {
				return errors.New("当前进程未注册文件传输通道")
			}
			abs, err := access.Resolve("", p.Path)
			if err != nil {
				return err
			}
			return transfer.RegisterPush(p.Transfer, abs)
		},
		Release: func(env *ActionEnv, params any) {
			// 指令失败时释放预登记的会话，避免残留等待者
			p := params.(FilePushParams)
			if transfer == nil {
				return
			}
			transfer.UnregisterPush(p.Transfer)
		},
		Run: func(ctx context.Context, env *ActionEnv, params any) (any, error) {
			p := params.(FilePushParams)
			if transfer == nil {
				return nil, errors.New("当前进程未注册文件传输通道")
			}
			return transfer.ReceiveFile(ctx, p)
		},
	}
}

// hashFile 计算文件 sha256（流式，不整文件读进内存）。
func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// archiveDirTo 把目录打成 tar.gz 写到临时文件，返回临时文件路径与摘要。
func archiveDirTo(dir string) (string, string, error) {
	tmp, err := os.CreateTemp("", "oputils-transfer-*.tar.gz")
	if err != nil {
		return "", "", fmt.Errorf("创建临时归档失败: %w", err)
	}
	path := tmp.Name()
	_ = tmp.Close()
	if _, err := filepack.Pack([]string{dir}, path); err != nil {
		_ = os.Remove(path)
		return "", "", err
	}
	sum, err := hashFile(path)
	if err != nil {
		_ = os.Remove(path)
		return "", "", fmt.Errorf("计算归档摘要失败: %w", err)
	}
	return path, sum, nil
}
