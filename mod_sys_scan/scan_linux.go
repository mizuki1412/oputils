//go:build linux

package mod_sys_scan

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
)

var systemdDirs = []string{
	"/etc/systemd/system",
	"/run/systemd/system",
	"/usr/lib/systemd/system",
	"/lib/systemd/system",
}

func platformOSName(info *host.InfoStat) string {
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				v := strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"'`)
				if v != "" {
					return v
				}
			}
		}
	}
	name := strings.TrimSpace(info.Platform)
	if v := strings.TrimSpace(info.PlatformVersion); v != "" {
		name = strings.TrimSpace(name + " " + v)
	}
	return name
}

func platformLoadAvg() string {
	avg, err := load.Avg()
	if err != nil || avg == nil {
		return ""
	}
	return fmt.Sprintf("%.2f %.2f %.2f", avg.Load1, avg.Load5, avg.Load15)
}

func isPrivileged() bool {
	return os.Geteuid() == 0
}

var userCache = map[string]string{}

func lookupUsername(uid string) string {
	if v, ok := userCache[uid]; ok {
		return v
	}
	name := uid
	if u, err := user.LookupId(uid); err == nil && u.Username != "" {
		name = u.Username
	}
	userCache[uid] = name
	return name
}

func getProcDetail(pid int, _ string) *ProcInstance {
	p := &ProcInstance{PID: pid, UID: "?", User: "?", Exe: "?", Cwd: "?"}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			switch {
			case strings.HasPrefix(line, "Name:"):
				p.ProcName = strings.TrimSpace(strings.TrimPrefix(line, "Name:"))
			case strings.HasPrefix(line, "PPid:"):
				p.PPID, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "PPid:")))
			case strings.HasPrefix(line, "Uid:"):
				fields := strings.Fields(strings.TrimPrefix(line, "Uid:"))
				if len(fields) > 0 {
					p.UID = fields[0]
					p.User = lookupUsername(fields[0])
				}
			}
		}
	}
	if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil && exe != "" {
		p.Exe = strings.TrimSuffix(exe, " (deleted)")
	}
	if cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid)); err == nil && cwd != "" {
		p.Cwd = cwd
	}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
		var args []string
		for _, part := range bytes.Split(b, []byte{0}) {
			if len(part) == 0 {
				continue
			}
			args = append(args, string(part))
		}
		if len(args) > 0 {
			p.Args = args
			p.Cmdline = strings.Join(args, " ")
		}
	}
	if p.Cmdline == "" {
		p.Cmdline = p.ProcName
	}
	if p.ProcName == "" {
		p.ProcName = pathBase(p.Exe)
	}
	return p
}

// shortcut: 依赖 netstat 或 /proc/net + /proc/<pid>/fd 映射，非 root 只能看到当前用户进程；如需完整扫描请用 root 运行，容器内还需考虑命名空间/cgroup
func collectPortsAndConnections() (map[int][]ListenPort, map[int][]RemoteConn, string) {
	var listen map[int][]ListenPort
	var est map[int][]RemoteConn
	warning := ""

	outL, errL := exec.Command("netstat", "-lntpu").Output()
	if errL == nil {
		listen = parseLinuxListenNetstat(string(outL))
	}
	outE, errE := exec.Command("netstat", "-tnp").Output()
	if errE == nil {
		est = parseLinuxEstablishedNetstat(string(outE))
	}
	if errL != nil || errE != nil || len(listen) == 0 {
		pListen, pEst := collectFromProcNet()
		if errL != nil || len(listen) == 0 {
			if len(pListen) > 0 || len(listen) == 0 {
				listen = pListen
			}
		}
		if len(est) == 0 && len(pEst) > 0 {
			est = pEst
		}
		if errL != nil || errE != nil {
			warning = "未找到或无法执行 netstat，已改用 /proc/net 解析监听端口与连接"
		}
	}
	if listen == nil {
		listen = map[int][]ListenPort{}
	}
	if est == nil {
		est = map[int][]RemoteConn{}
	}
	return listen, est, warning
}

func collectFromProcNet() (map[int][]ListenPort, map[int][]RemoteConn) {
	type fileSpec struct {
		path, proto string
		ipv6        bool
	}
	specs := []fileSpec{
		{"/proc/net/tcp", "tcp", false},
		{"/proc/net/tcp6", "tcp6", true},
		{"/proc/net/udp", "udp", false},
		{"/proc/net/udp6", "udp6", true},
	}
	listen := map[int][]ListenPort{}
	est := map[int][]RemoteConn{}
	var entries []procNetEntry
	wanted := map[string]bool{}
	for _, sp := range specs {
		b, err := os.ReadFile(sp.path)
		if err != nil {
			continue
		}
		for _, e := range parseProcNet(string(b), sp.proto, sp.ipv6) {
			if e.Inode == "" || e.Inode == "0" || e.LocalHost == "" {
				continue
			}
			entries = append(entries, e)
			wanted[e.Inode] = true
		}
	}
	if len(entries) == 0 {
		return listen, est
	}
	inodePID := mapSocketInodes(wanted)
	for _, e := range entries {
		pid := inodePID[e.Inode]
		if pid <= 0 {
			continue
		}
		switch {
		case strings.HasPrefix(e.Proto, "tcp") && e.State == "0A":
			listen[pid] = append(listen[pid], ListenPort{Proto: e.Proto, Addr: joinHostPort(e.LocalHost, e.LocalPort), Port: e.LocalPort})
		case strings.HasPrefix(e.Proto, "tcp") && e.State == "01" && e.RemoteHost != "" && e.RemotePort != "" && e.RemotePort != "0":
			est[pid] = append(est[pid], RemoteConn{
				Proto: e.Proto,
				Addr:  joinHostPort(e.RemoteHost, e.RemotePort),
				State: "ESTABLISHED",
				IP:    e.RemoteHost,
				Port:  e.RemotePort,
			})
		case strings.HasPrefix(e.Proto, "udp") && e.State == "07" && (e.RemotePort == "" || e.RemotePort == "0"):
			listen[pid] = append(listen[pid], ListenPort{Proto: e.Proto, Addr: joinHostPort(e.LocalHost, e.LocalPort), Port: e.LocalPort})
		}
	}
	return listen, est
}

func mapSocketInodes(wanted map[string]bool) map[string]int {
	res := map[string]int{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return res
	}
	for _, ent := range entries {
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 0 {
			continue
		}
		fdDir := fmt.Sprintf("/proc/%d/fd", pid)
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			if !strings.HasPrefix(link, "socket:[") || !strings.HasSuffix(link, "]") {
				continue
			}
			inode := link[len("socket:[") : len(link)-1]
			if !wanted[inode] {
				continue
			}
			if _, ok := res[inode]; !ok {
				res[inode] = pid
			}
		}
	}
	return res
}

func collectCronJobs(_ *[]string) []CronJob {
	var jobs []CronJob
	curUser := currentUserName()
	seenUsers := map[string]bool{}

	if _, err := exec.LookPath("crontab"); err == nil {
		if out, err := exec.Command("crontab", "-l").Output(); err == nil {
			jobs = append(jobs, parseCronContent(string(out), "crontab:"+curUser, curUser, false, CategoryBusiness)...)
			seenUsers[curUser] = true
		}
	}
	if b, err := os.ReadFile("/etc/crontab"); err == nil {
		jobs = append(jobs, parseCronContent(string(b), "/etc/crontab", "root", true, CategorySystem)...)
	}
	if files, _ := filepath.Glob("/etc/cron.d/*"); len(files) > 0 {
		sort.Strings(files)
		for _, f := range files {
			if strings.HasPrefix(filepath.Base(f), ".") {
				continue
			}
			info, err := os.Stat(f)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			jobs = append(jobs, parseCronContent(string(b), f, "root", true, CategorySystem)...)
		}
	}
	for _, dir := range []string{"/var/spool/cron/crontabs", "/var/spool/cron"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			if ent.IsDir() || strings.HasPrefix(name, ".") || seenUsers[name] {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			seenUsers[name] = true
			jobs = append(jobs, parseCronContent(string(b), "crontab:"+name, name, false, CategoryBusiness)...)
		}
	}
	if b, err := os.ReadFile("/etc/anacrontab"); err == nil {
		jobs = append(jobs, parseAnacronContent(string(b), "/etc/anacrontab", CategorySystem)...)
	}
	for _, pd := range []struct{ dir, sched string }{
		{"/etc/cron.hourly", "每小时"},
		{"/etc/cron.daily", "每天"},
		{"/etc/cron.weekly", "每周"},
		{"/etc/cron.monthly", "每月"},
	} {
		entries, err := os.ReadDir(pd.dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			if ent.IsDir() || strings.HasPrefix(name, ".") {
				continue
			}
			p := filepath.Join(pd.dir, name)
			jobs = append(jobs, CronJob{
				Name:        name,
				Source:      p,
				Kind:        "cron",
				Schedule:    pd.sched,
				Command:     p,
				User:        "root",
				Description: "run-parts 周期任务",
				Category:    CategorySystem,
			})
		}
	}
	jobs = append(jobs, collectSystemdTimers()...)
	return jobs
}

func enabledUnitSet() map[string]bool {
	set := map[string]bool{}
	for _, dir := range systemdDirs {
		matches, _ := filepath.Glob(filepath.Join(dir, "*.wants", "*"))
		for _, m := range matches {
			base := filepath.Base(m)
			if base == "" || strings.HasPrefix(base, "@") {
				continue
			}
			if strings.HasSuffix(base, ".service") || strings.HasSuffix(base, ".timer") || strings.HasSuffix(base, ".socket") || strings.HasSuffix(base, ".path") {
				set[base] = true
			}
		}
	}
	return set
}

func collectSystemdTimers() []CronJob {
	enabled := enabledUnitSet()
	seen := map[string]bool{}
	var jobs []CronJob
	for _, dir := range systemdDirs {
		matches, _ := filepath.Glob(filepath.Join(dir, "*.timer"))
		sort.Strings(matches)
		for _, timerPath := range matches {
			info, err := os.Stat(timerPath)
			if err != nil || info.IsDir() {
				continue
			}
			name := filepath.Base(timerPath)
			if seen[name] {
				continue
			}
			seen[name] = true
			b, err := os.ReadFile(timerPath)
			if err != nil {
				continue
			}
			tf := parseIni(string(b))
			unit := strings.TrimSpace(tf.first("Timer", "Unit"))
			if unit == "" {
				unit = strings.TrimSuffix(name, ".timer") + ".service"
			}
			cmd, user, desc := "", "root", tf.first("Unit", "Description")
			for _, d := range systemdDirs {
				p := filepath.Join(d, unit)
				if st, err := os.Stat(p); err == nil && !st.IsDir() {
					if sb, err := os.ReadFile(p); err == nil {
						sf := parseIni(string(sb))
						cmd = systemdExecStart(sf)
						if u := strings.TrimSpace(sf.first("Service", "User")); u != "" {
							user = u
						}
						if dd := sf.first("Unit", "Description"); dd != "" {
							desc = dd
						}
						break
					}
				}
			}
			schedule := systemdTimerSchedule(tf)
			if schedule == "" {
				schedule = "timer"
			}
			state := "未启用"
			if enabled[name] || enabled[unit] {
				state = "已启用"
			}
			category := CategorySystem
			if strings.HasPrefix(timerPath, "/etc/systemd/system/") && !isSystemName(strings.TrimSuffix(name, ".timer")) {
				category = CategoryBusiness
			}
			jobs = append(jobs, CronJob{
				Name:        name,
				Source:      timerPath,
				Kind:        "systemd timer",
				Schedule:    schedule,
				Command:     cmd,
				User:        user,
				State:       state,
				Description: desc,
				Category:    category,
			})
		}
	}
	return jobs
}

func findUnitContent(unit string) (string, string, bool) {
	for _, dir := range systemdDirs {
		p := filepath.Join(dir, unit)
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		if b, err := os.ReadFile(p); err == nil {
			return p, string(b), true
		}
	}
	return "", "", false
}

func systemctlEnabledServices() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "list-unit-files", "--type=service", "--state=enabled", "--no-pager", "--plain").Output()
	if err != nil {
		return nil
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == "enabled" && strings.HasSuffix(f[0], ".service") {
			names = append(names, f[0])
		}
	}
	return names
}

func collectStartupItems(_ *[]string) []StartupItem {
	var items []StartupItem
	enabled := enabledUnitSet()
	for _, n := range systemctlEnabledServices() {
		enabled[n] = true
	}
	units := make([]string, 0)
	for u := range enabled {
		if strings.HasSuffix(u, ".service") {
			units = append(units, u)
		}
	}
	sort.Strings(units)
	for _, unit := range units {
		unitPath, content, ok := findUnitContent(unit)
		cmd, user, desc := "", "root", ""
		if ok {
			f := parseIni(content)
			cmd = systemdExecStart(f)
			if u := strings.TrimSpace(f.first("Service", "User")); u != "" {
				user = u
			}
			desc = f.first("Unit", "Description")
			if wd := strings.TrimSpace(f.first("Service", "WorkingDirectory")); wd != "" {
				if desc != "" {
					desc += "；"
				}
				desc += "工作目录: " + wd
			}
		}
		cat := CategoryBusiness
		if isSystemName(unit) {
			cat = CategorySystem
		}
		items = append(items, StartupItem{
			Name:        unit,
			Kind:        "systemd 服务",
			Location:    unitPath,
			User:        user,
			Command:     cmd,
			Description: desc,
			Category:    cat,
		})
	}

	seenTargets := map[string]bool{}
	for _, pat := range []string{"/etc/rc*.d/S*", "/etc/rc.d/rc*.d/S*"} {
		matches, _ := filepath.Glob(pat)
		sort.Strings(matches)
		for _, m := range matches {
			info, err := os.Stat(m)
			if err != nil || info.IsDir() {
				continue
			}
			target, err := filepath.EvalSymlinks(m)
			if err != nil {
				target = m
			}
			if seenTargets[target] {
				continue
			}
			seenTargets[target] = true
			name := filepath.Base(target)
			cat := CategoryBusiness
			if isSystemName(name) {
				cat = CategorySystem
			}
			items = append(items, StartupItem{
				Name:     name,
				Kind:     "SysV 启动脚本",
				Location: m,
				User:     "root",
				Command:  target + " start",
				Category: cat,
			})
		}
	}

	for _, p := range []string{"/etc/rc.local", "/etc/rc.d/rc.local"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var lines []string
		for _, raw := range strings.Split(string(b), "\n") {
			line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "exit 0") {
				continue
			}
			lines = append(lines, line)
		}
		if len(lines) == 0 {
			continue
		}
		items = append(items, StartupItem{
			Name:        "rc.local",
			Kind:        "rc.local",
			Location:    p,
			User:        "root",
			Command:     strings.Join(lines, " ; "),
			Description: "开机执行脚本",
			Category:    CategoryBusiness,
		})
		break
	}
	return items
}
