package mod_agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"oputils/common/fileutil"
	"oputils/common/sysinfo"
)

// Action 终端内置的固定能力：参数有 schema、风险有级别、执行有超时与输出上限。
type Action struct {
	Name           string
	Version        int
	Risk           Risk
	Timeout        time.Duration
	MaxOutput      int
	Validate       func(raw json.RawMessage) (any, error)
	AuthorizeWrite func(rule *WriteRule, params any) error
	// PreRun 在指令校验通过后、异步派发前同步调用；用于建立传输会话这类前置状态。
	PreRun func(ctx context.Context, env *ActionEnv, params any) error
	// Release 在指令失败时调用，用于清理 PreRun 建立的前置状态。
	Release func(env *ActionEnv, params any)
	Run     func(ctx context.Context, env *ActionEnv, params any) (any, error)
}

// ActionEnv 动作执行上下文：状态目录、按需探测回调、scan.sys 注入处理器。
type ActionEnv struct {
	NodeID       string
	StateDir     string
	ScanSys      func(ctx context.Context) ([]byte, error)
	RunCheckByID func(ctx context.Context, checkID string) (ProbeResult, error)
	// FileAccess 文件访问范围；nil 表示不开放文件类动作。
	FileAccess *FileAccess
	// Transfer 文件传输通道；nil 表示未接入。
	Transfer *TransferManager
}

// ActionRegistry 动作注册表。
type ActionRegistry struct {
	actions map[string]*Action
	order   []string
}

// NewActionRegistry 创建空注册表。
func NewActionRegistry() *ActionRegistry {
	return &ActionRegistry{actions: map[string]*Action{}}
}

// Register 注册动作；重复名称报错。
func (r *ActionRegistry) Register(a *Action) error {
	if a == nil || strings.TrimSpace(a.Name) == "" {
		return errors.New("动作定义无效")
	}
	if _, ok := r.actions[a.Name]; ok {
		return fmt.Errorf("动作重复注册: %s", a.Name)
	}
	if a.Version <= 0 {
		a.Version = 1
	}
	if a.Timeout <= 0 {
		a.Timeout = 10 * time.Second
	}
	if a.MaxOutput <= 0 {
		a.MaxOutput = MaxOutputBytes
	}
	r.actions[a.Name] = a
	r.order = append(r.order, a.Name)
	return nil
}

// Get 按名称查找动作。
func (r *ActionRegistry) Get(name string) (*Action, bool) {
	a, ok := r.actions[name]
	return a, ok
}

// Capabilities 返回按名称排序的能力清单，enabled 体现本地策略是否允许。
func (r *ActionRegistry) Capabilities(p *Policy) []ActionCapability {
	names := append([]string(nil), r.order...)
	sort.Strings(names)
	out := make([]ActionCapability, 0, len(names))
	for _, n := range names {
		a := r.actions[n]
		enabled := true
		if p != nil {
			if a.Risk == RiskWrite {
				_, enabled = p.WriteRule(a.Name)
			} else if p.IsDenied(a.Name) {
				enabled = false
			}
		}
		out = append(out, ActionCapability{Name: a.Name, Version: a.Version, Risk: a.Risk, Enabled: enabled})
	}
	return out
}

// BuildRegistry 注册 MVP 动作清单：只读动作 + 默认关闭的写动作。
// env.FileAccess 非 nil 且已配置根目录时才注册文件类动作。
func BuildRegistry(env *ActionEnv) (*ActionRegistry, error) {
	r := NewActionRegistry()
	for _, register := range []func() error{
		func() error { return r.Register(newStatusGetAction()) },
		func() error { return r.Register(newProcessListAction()) },
		func() error { return r.Register(newProbeRunAction(env)) },
		func() error { return r.Register(newScanSysAction(env)) },
		func() error { return r.Register(newServiceRestartAction()) },
	} {
		if err := register(); err != nil {
			return nil, err
		}
	}
	if env != nil && env.FileAccess != nil && env.FileAccess.Enabled() {
		for _, register := range []func() error{
			func() error { return r.Register(newFileListAction(env.FileAccess)) },
			func() error { return r.Register(newFilePullAction(env.FileAccess, env.Transfer)) },
			func() error { return r.Register(newFilePushAction(env.FileAccess, env.Transfer)) },
		} {
			if err := register(); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}

func strictDecode(raw json.RawMessage, out any) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("参数包含多余内容")
	}
	return nil
}

// StatusGetResult status.get 返回的系统摘要。
type StatusGetResult struct {
	Hostname       string             `json:"hostname"`
	OSName         string             `json:"os_name"`
	KernelVersion  string             `json:"kernel_version"`
	UptimeSeconds  uint64             `json:"uptime_seconds"`
	CPUModel       string             `json:"cpu_model"`
	CPULogical     int                `json:"cpu_logical"`
	CPUPercent     float64            `json:"cpu_percent"`
	MemTotal       uint64             `json:"mem_total"`
	MemUsed        uint64             `json:"mem_used"`
	MemUsedPercent float64            `json:"mem_used_percent"`
	SwapTotal      uint64             `json:"swap_total"`
	SwapUsed       uint64             `json:"swap_used"`
	LoadAvg        string             `json:"load_avg"`
	Disks          []DiskStatusResult `json:"disks"`
	Warnings       []string           `json:"warnings,omitempty"`
}

// DiskStatusResult 单个磁盘分区的使用情况。
type DiskStatusResult struct {
	Mount       string  `json:"mount"`
	FSType      string  `json:"fstype,omitempty"`
	UsedPercent float64 `json:"used_percent"`
	Total       uint64  `json:"total"`
}

func newStatusGetAction() *Action {
	return &Action{
		Name:    "status.get",
		Version: 1,
		Risk:    RiskRead,
		Timeout: 15 * time.Second,
		Validate: func(raw json.RawMessage) (any, error) {
			var p struct{}
			if err := strictDecode(raw, &p); err != nil {
				return nil, err
			}
			return p, nil
		},
		Run: func(ctx context.Context, env *ActionEnv, params any) (any, error) {
			si, warnings := sysinfo.Collect()
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			res := StatusGetResult{
				Hostname:       si.Hostname,
				OSName:         si.OSName,
				KernelVersion:  si.KernelVersion,
				UptimeSeconds:  si.UptimeSeconds,
				CPUModel:       si.CPUModel,
				CPULogical:     si.CPULogical,
				CPUPercent:     si.CPUPercent,
				MemTotal:       si.MemTotal,
				MemUsed:        si.MemUsed,
				MemUsedPercent: si.MemPercent,
				SwapTotal:      si.SwapTotal,
				SwapUsed:       si.SwapUsed,
				LoadAvg:        si.LoadAvg,
				Warnings:       warnings,
			}
			for _, d := range si.Disks {
				res.Disks = append(res.Disks, DiskStatusResult{
					Mount: d.Mount, FSType: d.FSType, UsedPercent: d.UsedPercent, Total: d.Total,
				})
			}
			return res, nil
		},
	}
}

// ProcessListParams process.list 参数。
type ProcessListParams struct {
	Filter string `json:"filter,omitempty"`
}

// ProcessListResult process.list 返回。
type ProcessListResult struct {
	Total     int                   `json:"total"`
	Processes []sysinfo.ProcessInfo `json:"processes"`
}

func newProcessListAction() *Action {
	return &Action{
		Name:    "process.list",
		Version: 1,
		Risk:    RiskRead,
		Timeout: 15 * time.Second,
		Validate: func(raw json.RawMessage) (any, error) {
			var p ProcessListParams
			if err := strictDecode(raw, &p); err != nil {
				return nil, err
			}
			p.Filter = strings.TrimSpace(p.Filter)
			if len(p.Filter) > 128 {
				return nil, errors.New("filter 长度不能超过 128")
			}
			return p, nil
		},
		Run: func(ctx context.Context, env *ActionEnv, params any) (any, error) {
			p := params.(ProcessListParams)
			list, total, err := sysinfo.ProcessList(p.Filter, 100)
			if err != nil {
				return nil, fmt.Errorf("读取进程列表失败: %w", err)
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return ProcessListResult{Total: total, Processes: list}, nil
		},
	}
}

// ProbeRunParams probe.run 参数：只能运行巡检计划里已定义的 check_id。
type ProbeRunParams struct {
	CheckID string `json:"check_id"`
}

func newProbeRunAction(env *ActionEnv) *Action {
	return &Action{
		Name:    "probe.run",
		Version: 1,
		Risk:    RiskRead,
		Timeout: 20 * time.Second,
		Validate: func(raw json.RawMessage) (any, error) {
			var p ProbeRunParams
			if err := strictDecode(raw, &p); err != nil {
				return nil, err
			}
			p.CheckID = strings.TrimSpace(p.CheckID)
			if !checkIDRe.MatchString(p.CheckID) {
				return nil, errors.New("check_id 不合法")
			}
			return p, nil
		},
		Run: func(ctx context.Context, e *ActionEnv, params any) (any, error) {
			p := params.(ProbeRunParams)
			if env.RunCheckByID == nil {
				return nil, errors.New("当前进程未注册巡检执行器")
			}
			return env.RunCheckByID(ctx, p.CheckID)
		},
	}
}

// ScanSysResult scan.sys 返回的报告元数据（大产物不进长连接）。
type ScanSysResult struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Path   string `json:"path"`
}

func newScanSysAction(env *ActionEnv) *Action {
	return &Action{
		Name:      "scan.sys",
		Version:   1,
		Risk:      RiskRead,
		Timeout:   120 * time.Second,
		MaxOutput: 64 << 10,
		Validate: func(raw json.RawMessage) (any, error) {
			var p struct{}
			if err := strictDecode(raw, &p); err != nil {
				return nil, err
			}
			return p, nil
		},
		Run: func(ctx context.Context, e *ActionEnv, params any) (any, error) {
			if env.ScanSys == nil {
				return nil, errors.New("当前进程未注册 scan.sys 处理器")
			}
			report, err := env.ScanSys(ctx)
			if err != nil {
				return nil, err
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			// shortcut: scan.sys 只生成报告落盘并返回元数据，待中心提供 HTTPS artifact 接口后再上传
			artifacts := filepath.Join(env.StateDir, "artifacts")
			if err := os.MkdirAll(artifacts, 0o755); err != nil {
				return nil, fmt.Errorf("创建 artifacts 目录失败: %w", err)
			}
			node := fileutil.SafeBaseName(env.NodeID)
			if node == "" {
				node = "node"
			}
			name := fmt.Sprintf("sys-scan-%s-%d.md", node, time.Now().Unix())
			path := filepath.Join(artifacts, name)
			if err := os.WriteFile(path, report, 0o644); err != nil {
				return nil, fmt.Errorf("写入报告失败: %w", err)
			}
			sum := sha256.Sum256(report)
			abs, err := filepath.Abs(path)
			if err != nil {
				abs = path
			}
			return ScanSysResult{Name: name, Size: int64(len(report)), SHA256: hex.EncodeToString(sum[:]), Path: abs}, nil
		},
	}
}

// ServiceRestartParams service.restart 参数。
type ServiceRestartParams struct {
	Service string `json:"service"`
}

// ServiceRestartResult service.restart 返回。
type ServiceRestartResult struct {
	Service string `json:"service"`
	State   string `json:"state"`
}

var serviceNameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]{0,127}$`)

func newServiceRestartAction() *Action {
	return &Action{
		Name:    "service.restart",
		Version: 1,
		Risk:    RiskWrite,
		Timeout: 30 * time.Second,
		Validate: func(raw json.RawMessage) (any, error) {
			var p ServiceRestartParams
			if err := strictDecode(raw, &p); err != nil {
				return nil, err
			}
			p.Service = strings.TrimSpace(p.Service)
			if !serviceNameRe.MatchString(p.Service) {
				return nil, errors.New("service 名称不合法")
			}
			return p, nil
		},
		AuthorizeWrite: func(rule *WriteRule, params any) error {
			p := params.(ServiceRestartParams)
			if !containsString(rule.Services, p.Service) {
				return fmt.Errorf("服务 %s 不在本地 allowed_writes 白名单中", p.Service)
			}
			return nil
		},
		Run: func(ctx context.Context, env *ActionEnv, params any) (any, error) {
			p := params.(ServiceRestartParams)
			if runtime.GOOS != "linux" {
				return nil, errors.New("service.restart 仅支持 Linux systemd")
			}
			if out, err := exec.CommandContext(ctx, "systemctl", "restart", p.Service).CombinedOutput(); err != nil {
				return nil, fmt.Errorf("重启失败: %v: %s", err, strings.TrimSpace(string(out)))
			}
			state := "unknown"
			if out, err := exec.CommandContext(ctx, "systemctl", "is-active", p.Service).Output(); err == nil {
				state = strings.TrimSpace(string(out))
			} else {
				state = strings.TrimSpace(string(out))
				if state == "" {
					state = "unknown"
				}
			}
			return ServiceRestartResult{Service: p.Service, State: state}, nil
		},
	}
}
