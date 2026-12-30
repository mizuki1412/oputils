package sysinfo

import (
	"strings"

	"github.com/shirou/gopsutil/v4/process"
)

// ProcessInfo 进程摘要（供 process.list 动作与巡检使用）。
type ProcessInfo struct {
	PID      int32  `json:"pid"`
	Name     string `json:"name"`
	Username string `json:"username,omitempty"`
	Cmdline  string `json:"cmdline,omitempty"`
}

// ProcessList 返回匹配 filter（忽略大小写匹配进程名或命令行）的进程摘要与匹配总数。
// filter 为空时匹配全部进程；limit <= 0 时默认最多返回 50 条。
func ProcessList(filter string, limit int) ([]ProcessInfo, int, error) {
	procs, err := process.Processes()
	if err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		limit = 50
	}
	needle := strings.ToLower(strings.TrimSpace(filter))
	out := make([]ProcessInfo, 0, limit)
	total := 0
	for _, p := range procs {
		// 普通用户在 Windows 上可能取不到受保护进程名，取不到时按空名处理，不丢弃条目
		name, _ := p.Name()
		cmd, _ := p.Cmdline()
		if needle != "" &&
			!strings.Contains(strings.ToLower(name), needle) &&
			!strings.Contains(strings.ToLower(cmd), needle) {
			continue
		}
		total++
		if len(out) >= limit {
			continue
		}
		if len(cmd) > 512 {
			cmd = cmd[:512]
		}
		info := ProcessInfo{PID: p.Pid, Name: name, Cmdline: cmd}
		if u, err := p.Username(); err == nil {
			info.Username = u
		}
		out = append(out, info)
	}
	return out, total, nil
}
