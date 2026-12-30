//go:build windows

package mod_sys_scan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/windows"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func platformOSName(info *host.InfoStat) string {
	name := strings.TrimSpace(info.Platform)
	ver := strings.TrimSpace(info.PlatformVersion)
	if name == "" {
		name = "Windows"
	}
	if ver != "" && !strings.Contains(name, ver) {
		name = strings.TrimSpace(name + " " + ver)
	}
	return name
}

func platformLoadAvg() string {
	return ""
}

func isPrivileged() bool {
	var sid *windows.SID
	if err := windows.AllocateAndInitializeSid(&windows.SECURITY_NT_AUTHORITY, 2,
		windows.SECURITY_BUILTIN_DOMAIN_RID, windows.DOMAIN_ALIAS_RID_ADMINS,
		0, 0, 0, 0, 0, 0, &sid); err != nil {
		return false
	}
	defer windows.FreeSid(sid)
	member, err := windows.GetCurrentProcessToken().IsMember(sid)
	return err == nil && member
}

// decodeLocal 解码 windows 控制台命令输出（中文系统常见为 GBK）
func decodeLocal(b []byte) string {
	s := string(b)
	if utf8.ValidString(s) {
		return strings.TrimPrefix(s, "\ufeff")
	}
	if out, err := simplifiedchinese.GBK.NewDecoder().Bytes(b); err == nil {
		return strings.TrimPrefix(string(out), "\ufeff")
	}
	return s
}

func runPowerShell(script string) (string, error) {
	full := "[Console]::OutputEncoding=[Text.Encoding]::UTF8; $OutputEncoding=[Text.Encoding]::UTF8; $ProgressPreference='SilentlyContinue'; $ErrorActionPreference='SilentlyContinue'; " + script
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", full)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	out := strings.TrimSpace(strings.TrimPrefix(stdout.String(), "\ufeff"))
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if out != "" {
			return out, nil
		}
		return "", fmt.Errorf("%v: %s", err, msg)
	}
	return out, nil
}

var (
	procNameSnapOnce sync.Once
	procNameSnap     map[uint32]string
)

// snapshotProcNames 用 Toolhelp 快照建立 pid→进程名映射：快照不要求打开目标进程，
// 非管理员也能拿到受保护系统进程的名字（gopsutil v4 的 Name() 改为 OpenProcess 后拿不到）。
func snapshotProcNames() map[uint32]string {
	procNameSnapOnce.Do(func() {
		procNameSnap = map[uint32]string{}
		snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
		if err != nil {
			return
		}
		defer windows.CloseHandle(snap)
		var pe windows.ProcessEntry32
		pe.Size = uint32(unsafe.Sizeof(pe))
		if err := windows.Process32First(snap, &pe); err != nil {
			return
		}
		for {
			if name := windows.UTF16ToString(pe.ExeFile[:]); name != "" {
				procNameSnap[pe.ProcessID] = name
			}
			if err := windows.Process32Next(snap, &pe); err != nil {
				break
			}
		}
	})
	return procNameSnap
}

// shortcut: Windows 进程工作目录/命令行依赖读 PEB，非管理员访问其他权限进程可能失败，此时字段显示为 ?
func getProcDetail(pid int, fallbackName string) *ProcInstance {
	p := &ProcInstance{PID: pid, ProcName: cleanProcName(fallbackName), User: "?", UID: "", Exe: "?", Cwd: "?"}
	proc, err := process.NewProcess(int32(pid))
	if err != nil {
		return p
	}
	if name, err := proc.Name(); err == nil && name != "" {
		p.ProcName = name
	} else if name := snapshotProcNames()[uint32(pid)]; name != "" {
		p.ProcName = name
	}
	if ppid, err := proc.Ppid(); err == nil {
		p.PPID = int(ppid)
	}
	if exe, err := proc.Exe(); err == nil && exe != "" {
		p.Exe = exe
		if p.ProcName == "" || p.ProcName == "?" {
			p.ProcName = pathBase(exe)
		}
	}
	if cwd, err := proc.Cwd(); err == nil && cwd != "" {
		p.Cwd = cwd
	}
	if cmd, err := proc.Cmdline(); err == nil && strings.TrimSpace(cmd) != "" {
		p.Cmdline = strings.TrimSpace(cmd)
		p.Args = splitArgs(p.Cmdline)
		if len(p.Args) > 0 && (p.ProcName == "" || p.ProcName == "?") {
			p.ProcName = pathBase(p.Args[0])
		}
	}
	if u, err := proc.Username(); err == nil && u != "" {
		p.User = u
	}
	if p.Cmdline == "" {
		p.Cmdline = p.ProcName
	}
	if len(p.Args) == 0 && p.Cmdline != "" {
		p.Args = splitArgs(p.Cmdline)
	}
	return p
}

func collectPortsAndConnections() (map[int][]ListenPort, map[int][]RemoteConn, string) {
	out, err := exec.Command("netstat", "-ano").Output()
	if err != nil {
		return map[int][]ListenPort{}, map[int][]RemoteConn{}, "执行 netstat -ano 失败: " + err.Error()
	}
	listen, est := parseWindowsNetstat(decodeLocal(out))
	return listen, est, ""
}

// shortcut: Windows 计划任务依赖 PowerShell 的 ScheduledTasks 模块（Windows 8/Server 2012+），旧系统只提示跳过
func collectCronJobs(warnings *[]string) []CronJob {
	script := `if (-not (Get-Command Get-ScheduledTask -ErrorAction SilentlyContinue)) { Write-Output 'NO_CMDLET' } else { ` +
		`$tasks = Get-ScheduledTask | ForEach-Object { ` +
		`$a = ($_.Actions | ForEach-Object { (($_.Execute + ' ' + $_.Arguments).Trim()) }) -join ' ; '; ` +
		`$t = (($_.Triggers | ForEach-Object { $_.CimClass.CimClassName }) -join ','); ` +
		`[pscustomobject]@{Name=$_.TaskName; Path=$_.TaskPath; State=$_.State.ToString(); User=$_.Principal.UserId; Actions=$a; Triggers=$t} }; ` +
		`if ($tasks -eq $null) { Write-Output '[]' } else { ConvertTo-Json -InputObject @($tasks) -Depth 3 -Compress } }`
	out, err := runPowerShell(script)
	if err != nil {
		addWarning(warnings, "查询 Windows 计划任务失败: "+err.Error())
		return nil
	}
	if strings.Contains(out, "NO_CMDLET") {
		addWarning(warnings, "当前系统不支持 Get-ScheduledTask，未扫描计划任务")
		return nil
	}
	type winTask struct {
		Name     string `json:"Name"`
		Path     string `json:"Path"`
		State    string `json:"State"`
		User     string `json:"User"`
		Actions  string `json:"Actions"`
		Triggers string `json:"Triggers"`
	}
	var tasks []winTask
	if err := json.Unmarshal([]byte(out), &tasks); err != nil {
		addWarning(warnings, "解析 Windows 计划任务结果失败: "+err.Error())
		return nil
	}
	jobs := make([]CronJob, 0, len(tasks))
	for _, t := range tasks {
		if strings.TrimSpace(t.Name) == "" {
			continue
		}
		category := CategoryBusiness
		if strings.HasPrefix(strings.ToLower(t.Path), `\microsoft\`) {
			category = CategorySystem
		}
		jobs = append(jobs, CronJob{
			Name:     t.Name,
			Source:   t.Path,
			Kind:     "Windows 计划任务",
			Schedule: friendlyTriggers(t.Triggers),
			Command:  strings.TrimSpace(t.Actions),
			User:     t.User,
			State:    t.State,
			Category: category,
		})
	}
	return jobs
}

var triggerNames = map[string]string{
	"Boot":               "开机",
	"Logon":              "用户登录",
	"Daily":              "每天",
	"Weekly":             "每周",
	"Monthly":            "每月",
	"MonthlyDOW":         "每月按周",
	"Time":               "定时",
	"Repetition":         "重复",
	"SessionStateChange": "会话状态变化",
	"Idle":               "空闲",
	"Event":              "事件",
	"Registration":       "注册",
}

func friendlyTriggers(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		key := strings.TrimSuffix(strings.TrimPrefix(p, "MSFT_Task"), "Trigger")
		if name, ok := triggerNames[key]; ok {
			out = append(out, name)
		} else {
			out = append(out, p)
		}
	}
	return strings.Join(out, "、")
}

var regLineRe = regexp.MustCompile(`^\s+(.*?)\s{4,}(REG_[A-Z_]+)(?:\s{4,}(.*))?$`)

type regEntry struct {
	Name  string
	Type  string
	Value string
}

func parseRegQuery(out string) []regEntry {
	var res []regEntry
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "HKEY_") {
			continue
		}
		m := regLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		res = append(res, regEntry{Name: strings.TrimSpace(m[1]), Type: m[2], Value: strings.TrimSpace(m[3])})
	}
	return res
}

var winEnvRe = regexp.MustCompile(`%([A-Za-z0-9_()]+)%`)

func expandWinEnv(s string) string {
	return winEnvRe.ReplaceAllStringFunc(s, func(m string) string {
		name := m[1 : len(m)-1]
		if v := os.Getenv(name); v != "" {
			return v
		}
		return m
	})
}

func isSystemStartupCommand(cmd string) bool {
	s := strings.ToLower(strings.TrimSpace(cmd))
	if strings.Contains(s, `\windows\`) || strings.Contains(s, "%windir%") || strings.Contains(s, "%systemroot%") {
		return true
	}
	return false
}

type winService struct {
	Name        string `json:"Name"`
	DisplayName string `json:"DisplayName"`
	State       string `json:"State"`
	PathName    string `json:"PathName"`
	StartName   string `json:"StartName"`
}

func queryWindowsAutoServices(warnings *[]string) []winService {
	script := `$svcs = $null; ` +
		`if (Get-Command Get-CimInstance -ErrorAction SilentlyContinue) { ` +
		`$svcs = Get-CimInstance -ClassName Win32_Service -Filter "StartMode='Auto'" | Select-Object Name,DisplayName,State,PathName,StartName } ` +
		`else { $svcs = Get-WmiObject -Class Win32_Service -Filter "StartMode='Auto'" | Select-Object Name,DisplayName,State,PathName,StartName }; ` +
		`if ($svcs -eq $null) { Write-Output '[]' } else { ConvertTo-Json -InputObject @($svcs) -Depth 2 -Compress }`
	out, err := runPowerShell(script)
	if err != nil {
		addWarning(warnings, "查询 Windows 自动服务失败: "+err.Error())
		return nil
	}
	var svcs []winService
	if err := json.Unmarshal([]byte(out), &svcs); err != nil {
		addWarning(warnings, "解析 Windows 服务结果失败: "+err.Error())
		return nil
	}
	return svcs
}

func collectStartupItems(warnings *[]string) []StartupItem {
	var items []StartupItem

	type runKeySpec struct {
		key, user, kind string
	}
	runKeys := []runKeySpec{
		{`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Run`, "所有用户", "注册表 Run"},
		{`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\RunOnce`, "所有用户", "注册表 RunOnce"},
		{`HKLM\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Run`, "所有用户(32位)", "注册表 Run"},
		{`HKLM\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\RunOnce`, "所有用户(32位)", "注册表 RunOnce"},
		{`HKCU\SOFTWARE\Microsoft\Windows\CurrentVersion\Run`, "当前用户", "注册表 Run"},
		{`HKCU\SOFTWARE\Microsoft\Windows\CurrentVersion\RunOnce`, "当前用户", "注册表 RunOnce"},
	}
	for _, spec := range runKeys {
		out, err := exec.Command("reg", "query", spec.key).Output()
		if err != nil {
			continue
		}
		for _, e := range parseRegQuery(decodeLocal(out)) {
			if e.Name == "" {
				continue
			}
			cmd := expandWinEnv(e.Value)
			cat := CategoryBusiness
			if isSystemStartupCommand(cmd) {
				cat = CategorySystem
			}
			items = append(items, StartupItem{
				Name:     e.Name,
				Kind:     spec.kind,
				Location: spec.key,
				User:     spec.user,
				Command:  cmd,
				Category: cat,
			})
		}
	}

	type startupFolder struct {
		dir, user string
	}
	var folders []startupFolder
	if base := os.Getenv("ProgramData"); base != "" {
		folders = append(folders, startupFolder{
			dir:  filepath.Join(base, `Microsoft\Windows\Start Menu\Programs\StartUp`),
			user: "所有用户",
		})
	}
	if base := os.Getenv("APPDATA"); base != "" {
		folders = append(folders, startupFolder{
			dir:  filepath.Join(base, `Microsoft\Windows\Start Menu\Programs\Startup`),
			user: "当前用户",
		})
	}
	for _, f := range folders {
		entries, err := os.ReadDir(f.dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if strings.EqualFold(name, "desktop.ini") {
				continue
			}
			displayName := strings.TrimSuffix(name, filepath.Ext(name))
			items = append(items, StartupItem{
				Name:     displayName,
				Kind:     "启动文件夹",
				Location: f.dir,
				User:     f.user,
				Command:  filepath.Join(f.dir, name),
				Category: CategoryBusiness,
			})
		}
	}

	for _, svc := range queryWindowsAutoServices(warnings) {
		if strings.TrimSpace(svc.Name) == "" {
			continue
		}
		pathName := expandWinEnv(svc.PathName)
		cat := CategoryBusiness
		if isSystemStartupCommand(pathName) {
			cat = CategorySystem
		}
		items = append(items, StartupItem{
			Name:        svc.Name,
			Kind:        "Windows 服务（自动）",
			Location:    "Win32_Service",
			User:        svc.StartName,
			Command:     pathName,
			State:       svc.State,
			Description: svc.DisplayName,
			Category:    cat,
		})
	}
	return items
}
