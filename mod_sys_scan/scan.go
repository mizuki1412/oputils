package mod_sys_scan

import (
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"oputils/common/platform"
	"oputils/common/sysinfo"
)

// Scan 汇总系统信息、监听服务、定时任务与开机启动项，并分析业务程序资源
func Scan() *Report {
	rep := &Report{
		GeneratedAt: time.Now(),
		GOOS:        runtime.GOOS,
		GOARCH:      runtime.GOARCH,
	}
	rep.Hostname, _ = os.Hostname()
	rep.RunUser = platform.CurrentUserName()
	rep.Privileged = platform.IsPrivileged()
	if !rep.Privileged {
		addWarning(&rep.Warnings, "当前以普通用户权限运行，其他用户的进程端口、工作目录、可执行文件与配置文件可能无法读取，建议使用 root/管理员权限执行")
	}

	systemInfo, systemWarnings := sysinfo.Collect()
	rep.System = systemInfo
	for _, w := range systemWarnings {
		addWarning(&rep.Warnings, w)
	}
	if rep.Hostname == "" {
		rep.Hostname = rep.System.Hostname
	}

	listen, established, warn := collectPortsAndConnections()
	if warn != "" {
		addWarning(&rep.Warnings, warn)
	}
	rep.Business, rep.SystemProcs = buildServices(listen, established, &rep.Warnings)
	for _, svc := range rep.Business {
		analyzeService(svc)
	}

	// Docker 仅 Linux 采集：用 docker inspect 还原容器配置，宿主机上的 docker-proxy 不再重复作为系统监听服务
	rep.DockerContainers = collectDockerContainers(&rep.Warnings)
	for _, c := range rep.DockerContainers {
		analyzeDockerContainer(c)
	}
	if len(rep.DockerContainers) > 0 {
		rep.SystemProcs = filterDockerProxyServices(rep.SystemProcs)
	}

	rep.CronJobs = collectCronJobs(&rep.Warnings)
	rep.Startups = collectStartupItems(&rep.Warnings)
	rep.PackPaths = collectPackPaths(rep)
	return rep
}

func filterDockerProxyServices(list []*Service) []*Service {
	res := make([]*Service, 0, len(list))
	for _, svc := range list {
		name := strings.ToLower(svc.Name)
		if name == "docker-proxy" || strings.HasPrefix(name, "docker-proxy (") {
			continue
		}
		res = append(res, svc)
	}
	return res
}

func buildServices(listen map[int][]ListenPort, established map[int][]RemoteConn, warnings *[]string) ([]*Service, []*Service) {
	pids := make([]int, 0, len(listen))
	for pid := range listen {
		pids = append(pids, pid)
	}
	sort.Ints(pids)

	groups := map[string]*Service{}
	for _, pid := range pids {
		detail := getProcDetail(pid, "")
		if detail == nil {
			addWarning(warnings, fmt.Sprintf("读取进程信息失败: pid %d", pid))
			continue
		}
		detail.Ports = dedupeListenPorts(listen[pid])
		detail.Remotes = dedupeRemotes(established[pid])

		kind := detectKind(detail)
		category := CategoryBusiness
		if kind == "" && isSystemProgram(detail.ProcName, detail.Exe) {
			category = CategorySystem
		}
		key, display := groupKeyFor(detail, kind)
		key = category + "|" + kind + "|" + key
		svc := groups[key]
		if svc == nil {
			svc = &Service{Name: display, Kind: kind, Category: category}
			groups[key] = svc
		}
		svc.Procs = append(svc.Procs, *detail)
	}

	var business, system []*Service
	for _, svc := range groups {
		sort.Slice(svc.Procs, func(i, j int) bool { return svc.Procs[i].PID < svc.Procs[j].PID })
		if svc.Category == CategorySystem {
			system = append(system, svc)
		} else {
			business = append(business, svc)
		}
	}
	disambiguateNames(business)
	disambiguateNames(system)
	sortServices(business)
	sortServices(system)
	return business, system
}

func disambiguateNames(list []*Service) {
	count := map[string]int{}
	for _, s := range list {
		count[s.Name]++
	}
	for _, s := range list {
		if count[s.Name] > 1 && len(s.Procs) > 0 {
			s.Name = fmt.Sprintf("%s (pid %d)", s.Name, s.Procs[0].PID)
		}
	}
}

func sortServices(list []*Service) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name)
		if la != lb {
			return la < lb
		}
		pa, pb := 0, 0
		if len(a.Procs) > 0 {
			pa = a.Procs[0].PID
		}
		if len(b.Procs) > 0 {
			pb = b.Procs[0].PID
		}
		return pa < pb
	})
}

func dedupeListenPorts(in []ListenPort) []ListenPort {
	seen := map[string]bool{}
	var res []ListenPort
	for _, p := range in {
		key := p.Proto + "|" + p.Addr
		if seen[key] {
			continue
		}
		seen[key] = true
		res = append(res, p)
	}
	sort.Slice(res, func(i, j int) bool {
		if res[i].Proto != res[j].Proto {
			return res[i].Proto < res[j].Proto
		}
		return res[i].Addr < res[j].Addr
	})
	return res
}

func dedupeRemotes(in []RemoteConn) []RemoteConn {
	seen := map[string]bool{}
	var res []RemoteConn
	for _, r := range in {
		key := r.Proto + "|" + r.Addr
		if seen[key] {
			continue
		}
		seen[key] = true
		res = append(res, r)
	}
	sort.Slice(res, func(i, j int) bool {
		if res[i].Proto != res[j].Proto {
			return res[i].Proto < res[j].Proto
		}
		return res[i].Addr < res[j].Addr
	})
	return res
}
