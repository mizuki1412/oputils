package mod_sys_scan

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

const packSectionHeading = "## 打包资源清单"

func RenderReport(r *Report) string {
	var b strings.Builder
	b.WriteString("# sys-scan 系统扫描报告\n\n")
	fmt.Fprintf(&b, "- 生成时间：%s\n", r.GeneratedAt.Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "- 主机名：%s\n", mdText(orDash(r.Hostname)))
	fmt.Fprintf(&b, "- 运行环境：%s/%s\n", r.GOOS, r.GOARCH)
	perm := "（管理员/root）"
	if !r.Privileged {
		perm = "（普通用户，部分信息可能不完整）"
	}
	fmt.Fprintf(&b, "- 执行用户：%s%s\n", mdText(orDash(r.RunUser)), perm)
	if len(r.DockerContainers) > 0 {
		fmt.Fprintf(&b, "- 扫描结果：业务程序 %d 个，Docker 容器 %d 个，系统监听服务 %d 个，定时任务 %d 项，开机启动项 %d 项\n",
			len(r.Business), len(r.DockerContainers), len(r.SystemProcs), len(r.CronJobs), len(r.Startups))
	} else {
		fmt.Fprintf(&b, "- 扫描结果：业务程序 %d 个，系统监听服务 %d 个，定时任务 %d 项，开机启动项 %d 项\n",
			len(r.Business), len(r.SystemProcs), len(r.CronJobs), len(r.Startups))
	}
	if len(r.Warnings) > 0 {
		b.WriteString("\n**扫描提示：**\n\n")
		for _, w := range r.Warnings {
			fmt.Fprintf(&b, "- %s\n", mdText(w))
		}
	}

	b.WriteString("\n## 一、系统基本信息\n\n")
	renderSystemInfo(&b, r.System)

	b.WriteString("\n## 二、业务程序（监听服务）\n\n")
	if len(r.Business) == 0 && len(r.DockerContainers) == 0 {
		b.WriteString("（未发现业务监听程序）\n")
	}
	for i, svc := range r.Business {
		renderService(&b, i+1, svc)
	}
	if len(r.DockerContainers) > 0 {
		b.WriteString("\n### Docker 容器（docker inspect）\n\n")
		b.WriteString("> 容器配置由 `docker inspect` 还原；镜像本身不在打包清单内，迁移时按镜像名重新拉取或 `docker save`；bind 挂载中的日志/数据目录默认不打包。\n\n")
		for i, c := range r.DockerContainers {
			renderDockerContainer(&b, i+1, c)
		}
	}

	b.WriteString("\n### 系统监听服务（其他进程）\n\n")
	renderSystemProcs(&b, r.SystemProcs)

	b.WriteString("\n## 三、定时任务\n\n")
	renderCronJobs(&b, r.CronJobs)

	b.WriteString("\n## 四、开机启动项\n\n")
	renderStartups(&b, r.Startups)

	b.WriteString("\n" + packSectionHeading + "\n\n")
	if len(r.PackPaths) == 0 {
		b.WriteString("（无可打包资源路径）\n")
	} else {
		for _, p := range r.PackPaths {
			fmt.Fprintf(&b, "- `%s`\n", p)
		}
	}
	b.WriteString("\n说明：以上为可打包资源路径（日志、数据目录等默认不打包）。执行 `oputils sys-scan --pack` 可在扫描后直接打包；已有报告时可执行 `oputils sys-scan --pack-from <报告.md>` 重新打包。归档内路径保留绝对路径结构（Linux 去掉开头的 `/`，Windows 盘符去掉 `:`）。\n")
	return b.String()
}

func renderSystemInfo(b *strings.Builder, s SystemInfo) {
	b.WriteString("| 项目 | 值 |\n| --- | --- |\n")
	row := func(k, v string) {
		fmt.Fprintf(b, "| %s | %s |\n", k, mdTableEscape(v))
	}
	row("操作系统", orDash(s.OSName))
	row("内核版本", orDash(s.KernelVersion))
	row("主机名", orDash(s.Hostname))
	row("CPU 型号", orDash(s.CPUModel))
	core := fmt.Sprintf("%d 物理核 / %d 逻辑线程", s.CPUPhysical, s.CPULogical)
	if s.CPUPhysical == 0 {
		core = fmt.Sprintf("%d 逻辑线程", s.CPULogical)
	}
	row("CPU 核心", core)
	row("CPU 当前使用率", formatPercent(s.CPUPercent))
	row("内存", fmt.Sprintf("已用 %s / 总计 %s（%s），可用 %s",
		humanBytes(s.MemUsed), humanBytes(s.MemTotal), formatPercent(s.MemPercent), humanBytes(s.MemAvailable)))
	if s.SwapTotal > 0 {
		row("Swap", fmt.Sprintf("已用 %s / 总计 %s", humanBytes(s.SwapUsed), humanBytes(s.SwapTotal)))
	} else {
		row("Swap", "未启用")
	}
	row("系统运行时间", formatUptime(s.UptimeSeconds))
	if s.LoadAvg != "" {
		row("系统负载", s.LoadAvg)
	}

	b.WriteString("\n### 磁盘/存储\n\n")
	if len(s.Disks) == 0 {
		b.WriteString("（未读取到磁盘分区信息）\n")
		return
	}
	b.WriteString("| 挂载点 | 设备 | 文件系统 | 总大小 | 已用 | 可用 | 使用率 |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	for _, d := range s.Disks {
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s |\n",
			mdTableEscape(d.Mount), mdTableEscape(orDash(d.Device)), mdTableEscape(orDash(d.FSType)),
			humanBytes(d.Total), humanBytes(d.Used), humanBytes(d.Free), formatPercent(d.UsedPercent))
	}
}

func renderService(b *strings.Builder, idx int, svc *Service) {
	fmt.Fprintf(b, "### %d. %s\n\n", idx, mdText(svc.Name))
	fmt.Fprintf(b, "- 类别：%s\n", svc.Category)
	if svc.Kind != "" {
		fmt.Fprintf(b, "- 识别类型：%s\n", svc.Kind)
	}
	fmt.Fprintf(b, "- 进程数：%d\n\n", len(svc.Procs))

	for _, p := range svc.Procs {
		fmt.Fprintf(b, "#### 进程 %d\n\n", p.PID)
		fmt.Fprintf(b, "- PID / PPID：%d / %d\n", p.PID, p.PPID)
		user := p.User
		if user == "" {
			user = "?"
		}
		if p.UID != "" && p.UID != "?" {
			fmt.Fprintf(b, "- UID / 用户：%s / %s\n", p.UID, user)
		} else {
			fmt.Fprintf(b, "- UID / 用户：- / %s\n", user)
		}
		fmt.Fprintf(b, "- 可执行文件：%s\n", mdCode(nz(p.Exe)))
		fmt.Fprintf(b, "- 工作目录：%s\n", mdCode(nz(p.Cwd)))
		if len(p.Ports) > 0 {
			ports := make([]string, 0, len(p.Ports))
			for _, pt := range p.Ports {
				ports = append(ports, mdCode(pt.Proto+" "+pt.Addr))
			}
			fmt.Fprintf(b, "- 监听端口：%s\n", strings.Join(ports, "、"))
		} else {
			b.WriteString("- 监听端口：-\n")
		}
		fmt.Fprintf(b, "- 启动命令：%s\n\n", mdCode(nz(p.Cmdline)))
	}

	remotes := aggregateServiceRemotes(svc)
	if len(remotes) > 0 {
		b.WriteString("#### 存活 TCP 连接（扫描时刻）\n\n")
		for i, r := range remotes {
			if i >= 50 {
				fmt.Fprintf(b, "- ... 另有 %d 条连接未列出\n", len(remotes)-50)
				break
			}
			svcName := guessPortService(r.Port)
			if svcName == "" {
				svcName = "未知服务"
			}
			fmt.Fprintf(b, "- %s → %s（%s）\n", mdCode(r.Proto), mdCode(r.Addr), svcName)
		}
		b.WriteString("\n")
	}

	b.WriteString("#### 资源路径\n\n")
	renderResourceList(b, svc.Resources)

	an := svc.Analysis
	if an == nil || (len(an.Notes) == 0 && len(an.JarConfigs) == 0 && len(an.Endpoints) == 0) {
		b.WriteString("\n")
		return
	}
	b.WriteString("#### 程序分析\n\n")
	for _, n := range an.Notes {
		fmt.Fprintf(b, "- %s\n", mdText(n))
	}
	if len(an.JarConfigs) > 0 {
		b.WriteString("\n**JAR 内解析的配置文件：**\n\n")
		limit := len(an.JarConfigs)
		if limit > 60 {
			limit = 60
		}
		for _, jc := range an.JarConfigs[:limit] {
			fmt.Fprintf(b, "- %s\n", mdCode(jc))
		}
		if len(an.JarConfigs) > limit {
			fmt.Fprintf(b, "- ... 另有 %d 个未列出\n", len(an.JarConfigs)-limit)
		}
	}
	if len(an.Endpoints) > 0 {
		b.WriteString("\n**关联端点（配置解析 + 存活连接印证）：**\n\n")
		renderEndpointTable(b, an.Endpoints, true)
		b.WriteString("\n")
	}
	b.WriteString("\n")
}

func renderResourceList(b *strings.Builder, list []Resource) {
	if len(list) == 0 {
		b.WriteString("（未发现关联资源路径）\n\n")
		return
	}
	for _, r := range list {
		packTag := "[不打包]"
		if r.Pack {
			packTag = "[打包]"
		}
		kind := r.Kind
		if kind == "" {
			kind = "其他"
		}
		if r.IsDir {
			kind += "，目录"
		}
		line := fmt.Sprintf("- %s [%s] %s", packTag, kind, mdCode(r.Path))
		if r.Note != "" {
			line += " — " + mdText(r.Note)
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n")
}

func renderEndpointTable(b *strings.Builder, eps []Endpoint, withVerified bool) {
	if withVerified {
		b.WriteString("| 类型 | 服务 | 目标地址 | 说明 | 配置来源 | 存活连接印证 |\n| --- | --- | --- | --- | --- | --- |\n")
	} else {
		b.WriteString("| 类型 | 服务 | 目标地址 | 说明 | 配置来源 |\n| --- | --- | --- | --- | --- |\n")
	}
	for _, ep := range eps {
		target := ep.Host
		if ep.Port != "" {
			target = joinHostPort(ep.Host, ep.Port)
		}
		sources := strings.Join(ep.Sources, "<br>")
		if withVerified {
			verified := ep.Verified
			if verified == "" {
				verified = "-"
			}
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s |\n",
				mdTableEscape(ep.Kind), mdTableEscape(ep.Name), mdCellCode(target),
				mdCellCode(ep.Detail), mdTableEscape(sources), mdTableEscape(verified))
		} else {
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s |\n",
				mdTableEscape(ep.Kind), mdTableEscape(ep.Name), mdCellCode(target),
				mdCellCode(ep.Detail), mdTableEscape(sources))
		}
	}
}

func renderDockerContainer(b *strings.Builder, idx int, c *DockerContainer) {
	fmt.Fprintf(b, "#### 容器 %d. %s\n\n", idx, mdText(orDash(c.Name)))
	fmt.Fprintf(b, "- 容器 ID：%s\n", mdCode(shortContainerID(c.ID)))
	fmt.Fprintf(b, "- 镜像：%s\n", mdCode(orDash(c.Image)))
	fmt.Fprintf(b, "- 状态：%s\n", mdText(orDash(c.Status)))
	if c.Created != "" {
		fmt.Fprintf(b, "- 创建时间：%s\n", mdText(c.Created))
	}
	fmt.Fprintf(b, "- 重启策略：%s\n", mdText(orDash(c.RestartPolicy)))
	nm := orDash(c.NetworkMode)
	if c.Privileged {
		nm += "（特权模式）"
	}
	fmt.Fprintf(b, "- 网络模式：%s\n", mdText(nm))
	if len(c.Networks) > 0 {
		parts := make([]string, 0, len(c.Networks))
		for _, n := range c.Networks {
			s := n.Name
			if n.IP != "" {
				s += ": " + n.IP
			}
			if n.Gateway != "" {
				s += "（网关 " + n.Gateway + "）"
			}
			parts = append(parts, s)
		}
		fmt.Fprintf(b, "- 容器网络：%s\n", mdText(strings.Join(parts, "；")))
	}
	fmt.Fprintf(b, "- 工作目录：%s\n", mdCode(orDash(c.WorkingDir)))
	fmt.Fprintf(b, "- 运行用户：%s\n", mdText(orDash(c.User)))
	if c.Entrypoint != "" {
		fmt.Fprintf(b, "- Entrypoint：%s\n", mdCode(c.Entrypoint))
	}
	if c.Cmd != "" {
		fmt.Fprintf(b, "- Cmd：%s\n", mdCode(c.Cmd))
	}
	fmt.Fprintf(b, "- 启动命令：%s\n", mdCode(orDash(c.Command)))
	if c.ComposeProject != "" || c.ComposeService != "" {
		var parts []string
		if c.ComposeProject != "" {
			parts = append(parts, "项目: "+c.ComposeProject)
		}
		if c.ComposeService != "" {
			parts = append(parts, "服务: "+c.ComposeService)
		}
		fmt.Fprintf(b, "- Compose：%s\n", mdText(strings.Join(parts, "；")))
	}
	if len(c.ComposeFiles) > 0 {
		parts := make([]string, 0, len(c.ComposeFiles))
		for _, f := range c.ComposeFiles {
			parts = append(parts, mdCode(f))
		}
		fmt.Fprintf(b, "- Compose 配置文件：%s\n", strings.Join(parts, "、"))
	}
	if c.ComposeWorkingDir != "" {
		fmt.Fprintf(b, "- Compose 工作目录：%s\n", mdCode(c.ComposeWorkingDir))
	}
	b.WriteString("\n")

	if len(c.Ports) > 0 {
		b.WriteString("**端口映射（inspect）：**\n\n")
		b.WriteString("| 容器端口 | 协议 | 宿主机地址 | 宿主机端口 |\n| --- | --- | --- | --- |\n")
		for _, p := range c.Ports {
			fmt.Fprintf(b, "| %s | %s | %s | %s |\n",
				mdTableEscape(orDash(p.ContainerPort)), mdTableEscape(orDash(p.Proto)),
				mdTableEscape(orDash(p.HostIP)), mdTableEscape(orDash(p.HostPort)))
		}
		b.WriteString("\n")
	}
	if len(c.Mounts) > 0 {
		b.WriteString("**挂载与数据卷（inspect）：**\n\n")
		b.WriteString("| 类型 | 卷名 | 宿主机路径 | 容器内路径 | 权限 |\n| --- | --- | --- | --- | --- |\n")
		for _, m := range c.Mounts {
			mode := "rw"
			if !m.RW {
				mode = "ro"
			}
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s |\n",
				mdTableEscape(orDash(m.Type)), mdTableEscape(orDash(m.Name)),
				mdCellCode(orDash(m.Source)), mdCellCode(orDash(m.Destination)), mode)
		}
		b.WriteString("\n")
	}
	if len(c.Env) > 0 {
		b.WriteString("**环境变量（inspect，敏感值已脱敏）：**\n\n")
		b.WriteString("| 变量 | 值 |\n| --- | --- |\n")
		limit := len(c.Env)
		if limit > 100 {
			limit = 100
		}
		for _, e := range c.Env[:limit] {
			fmt.Fprintf(b, "| %s | %s |\n", mdTableEscape(e.Key), mdTableEscape(truncateRunes(orDash(e.Value), 300)))
		}
		if len(c.Env) > limit {
			fmt.Fprintf(b, "\n- ... 另有 %d 个环境变量未列出\n", len(c.Env)-limit)
		}
		b.WriteString("\n")
	}
	if len(c.Labels) > 0 {
		b.WriteString("**Labels（inspect）：**\n\n")
		limit := len(c.Labels)
		if limit > 40 {
			limit = 40
		}
		for _, l := range c.Labels[:limit] {
			fmt.Fprintf(b, "- %s: %s\n", mdCode(l.Key), mdText(orDash(truncateRunes(l.Value, 200))))
		}
		if len(c.Labels) > limit {
			fmt.Fprintf(b, "- ... 另有 %d 个未列出\n", len(c.Labels)-limit)
		}
		b.WriteString("\n")
	}

	b.WriteString("**资源路径：**\n\n")
	renderResourceList(b, c.Resources)

	an := c.Analysis
	if an != nil && (len(an.Notes) > 0 || len(an.Endpoints) > 0) {
		b.WriteString("**容器配置分析：**\n\n")
		for _, n := range an.Notes {
			fmt.Fprintf(b, "- %s\n", mdText(n))
		}
		if len(an.Endpoints) > 0 {
			b.WriteString("\n**关联端点（来自容器环境变量）：**\n\n")
			renderEndpointTable(b, an.Endpoints, false)
			b.WriteString("\n")
		}
	}
	b.WriteString("\n")
}

func aggregateServiceRemotes(svc *Service) []RemoteConn {
	seen := map[string]bool{}
	var list []RemoteConn
	for _, p := range svc.Procs {
		for _, r := range p.Remotes {
			if !strings.HasPrefix(r.Proto, "tcp") {
				continue
			}
			key := r.Proto + "|" + r.Addr
			if seen[key] {
				continue
			}
			seen[key] = true
			list = append(list, r)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Addr != list[j].Addr {
			return list[i].Addr < list[j].Addr
		}
		return list[i].Proto < list[j].Proto
	})
	return list
}

func renderSystemProcs(b *strings.Builder, list []*Service) {
	if len(list) == 0 {
		b.WriteString("（未发现系统监听服务）\n")
		return
	}
	b.WriteString("| PID | 程序 | UID/用户 | 监听端口 | 可执行文件 | 启动命令 |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, svc := range list {
		for _, p := range svc.Procs {
			user := p.User
			if user == "" {
				user = "?"
			}
			if p.UID != "" && p.UID != "?" {
				user = p.UID + "/" + user
			}
			var ports []string
			for _, pt := range p.Ports {
				ports = append(ports, pt.Proto+" "+pt.Addr)
			}
			fmt.Fprintf(b, "| %d | %s | %s | %s | %s | %s |\n",
				p.PID, mdTableEscape(svc.Name), mdTableEscape(user),
				mdTableEscape(strings.Join(ports, "<br>")), mdCellCode(p.Exe),
				mdTableEscape(truncateRunes(p.Cmdline, 300)))
		}
	}
	b.WriteString("\n")
}

func renderCronJobs(b *strings.Builder, jobs []CronJob) {
	if len(jobs) == 0 {
		b.WriteString("（未发现定时任务）\n")
		return
	}
	var biz, sys []CronJob
	for _, j := range jobs {
		if j.Category == CategorySystem {
			sys = append(sys, j)
		} else {
			biz = append(biz, j)
		}
	}
	sortCronJobs(biz)
	sortCronJobs(sys)
	writeTable := func(title string, list []CronJob) {
		if len(list) == 0 {
			return
		}
		fmt.Fprintf(b, "### %s\n\n", title)
		b.WriteString("| 类型 | 来源 | 名称 | 用户 | 计划/触发 | 命令 | 状态/说明 |\n| --- | --- | --- | --- | --- | --- | --- |\n")
		for _, j := range list {
			note := j.State
			if j.Description != "" {
				if note != "" {
					note += "；"
				}
				note += j.Description
			}
			if note == "" {
				note = "-"
			}
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s |\n",
				mdTableEscape(nz(j.Kind)), mdCellCode(j.Source), mdTableEscape(orDash(j.Name)),
				mdTableEscape(orDash(j.User)), mdTableEscape(orDash(j.Schedule)),
				mdTableEscape(orDash(truncateRunes(j.Command, 400))), mdTableEscape(note))
		}
		b.WriteString("\n")
	}
	writeTable("业务/自定义定时任务", biz)
	writeTable("系统内置定时任务", sys)
}

func sortCronJobs(list []CronJob) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Schedule < b.Schedule
	})
}

func renderStartups(b *strings.Builder, items []StartupItem) {
	if len(items) == 0 {
		b.WriteString("（未发现开机启动项）\n")
		return
	}
	var biz, sys []StartupItem
	for _, it := range items {
		if it.Category == CategorySystem {
			sys = append(sys, it)
		} else {
			biz = append(biz, it)
		}
	}
	sortStartups(biz)
	sortStartups(sys)
	writeTable := func(title string, list []StartupItem) {
		if len(list) == 0 {
			return
		}
		fmt.Fprintf(b, "### %s\n\n", title)
		b.WriteString("| 名称 | 类型 | 位置 | 用户 | 状态 | 命令/路径 | 说明 |\n| --- | --- | --- | --- | --- | --- | --- |\n")
		for _, it := range list {
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s |\n",
				mdTableEscape(orDash(it.Name)), mdTableEscape(orDash(it.Kind)),
				mdTableEscape(orDash(truncateRunes(it.Location, 300))), mdTableEscape(orDash(it.User)),
				mdTableEscape(orDash(it.State)), mdTableEscape(orDash(truncateRunes(it.Command, 500))),
				mdTableEscape(orDash(it.Description)))
		}
		b.WriteString("\n")
	}
	writeTable("业务/第三方启动项", biz)
	writeTable("系统内置启动项", sys)
}

func sortStartups(list []StartupItem) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Location < b.Location
	})
}

func collectPackPaths(rep *Report) []string {
	var raw []string
	for _, svc := range rep.Business {
		for _, r := range svc.Resources {
			if r.Pack && r.Path != "" {
				raw = append(raw, r.Path)
			}
		}
	}
	for _, c := range rep.DockerContainers {
		for _, r := range c.Resources {
			if r.Pack && r.Path != "" {
				raw = append(raw, r.Path)
			}
		}
	}
	return pruneResourcePaths(raw)
}

func pruneResourcePaths(paths []string) []string {
	type item struct {
		path  string
		isDir bool
	}
	seen := map[string]bool{}
	var items []item
	for _, raw := range paths {
		raw = strings.TrimSpace(raw)
		if raw == "" || raw == "?" {
			continue
		}
		p := filepath.Clean(raw)
		if p == "." || p == string(filepath.Separator) {
			continue
		}
		key := p
		if runtime.GOOS == "windows" {
			key = strings.ToLower(p)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		isDir := false
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			isDir = true
		}
		items = append(items, item{path: p, isDir: isDir})
	}
	sort.Slice(items, func(i, j int) bool {
		if len(items[i].path) != len(items[j].path) {
			return len(items[i].path) < len(items[j].path)
		}
		return items[i].path < items[j].path
	})
	var kept []string
	var keptDirs []string
	for _, it := range items {
		covered := false
		for _, d := range keptDirs {
			if pathWithin(it.path, d) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		kept = append(kept, it.path)
		if it.isDir {
			keptDirs = append(keptDirs, it.path)
		}
	}
	sort.Strings(kept)
	return kept
}

func pathWithin(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil || rel == "." || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func humanBytes(n uint64) string {
	switch {
	case n >= 1<<40:
		return fmt.Sprintf("%.2f TB", float64(n)/float64(1<<40))
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(n)/float64(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func formatPercent(f float64) string {
	return fmt.Sprintf("%.2f%%", f)
}

func formatUptime(sec uint64) string {
	if sec == 0 {
		return "-"
	}
	days := sec / 86400
	sec %= 86400
	hours := sec / 3600
	sec %= 3600
	mins := sec / 60
	sec %= 60
	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%d 天", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%d 小时", hours))
	}
	if mins > 0 {
		parts = append(parts, fmt.Sprintf("%d 分钟", mins))
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%d 秒", sec))
	}
	return strings.Join(parts, " ")
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func nz(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func mdText(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func mdTableEscape(s string) string {
	s = mdText(s)
	s = strings.ReplaceAll(s, "|", "\\|")
	if s == "" {
		return "-"
	}
	return s
}

func mdCode(s string) string {
	s = mdText(s)
	if s == "" {
		return "-"
	}
	if strings.Contains(s, "`") {
		return "`` " + s + " ``"
	}
	return "`" + s + "`"
}

func mdCellCode(s string) string {
	s = mdText(s)
	if s == "" {
		return "-"
	}
	s = strings.ReplaceAll(s, "|", "\\|")
	return mdCode(s)
}
