package mod_sys_scan

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func (s *Service) addResource(r Resource) {
	addResourceTo(&s.Resources, r)
}

func (c *DockerContainer) addResource(r Resource) {
	addResourceTo(&c.Resources, r)
}

func addResourceTo(list *[]Resource, r Resource) {
	p := strings.TrimSpace(r.Path)
	if p == "" || p == "?" {
		return
	}
	r.Path = filepath.Clean(p)
	if r.Path == "." {
		return
	}
	for i := range *list {
		if samePath((*list)[i].Path, r.Path) {
			if r.Pack {
				(*list)[i].Pack = true
			}
			if r.IsDir {
				(*list)[i].IsDir = true
			}
			if (*list)[i].Kind == "" {
				(*list)[i].Kind = r.Kind
			}
			if (*list)[i].Note == "" {
				(*list)[i].Note = r.Note
			}
			return
		}
	}
	*list = append(*list, r)
}

func (a *Analysis) addEndpoint(ep Endpoint) {
	if ep.Host == "" && ep.Detail == "" {
		return
	}
	ep.Kind = strings.TrimSpace(ep.Kind)
	ep.Name = strings.TrimSpace(ep.Name)
	ep.Host = strings.ToLower(strings.TrimSpace(ep.Host))
	ep.Port = strings.TrimSpace(ep.Port)
	ep.Detail = strings.TrimSpace(ep.Detail)
	key := ep.Kind + "\x00" + ep.Name + "\x00" + ep.Host + "\x00" + ep.Port + "\x00" + ep.Detail
	for i := range a.Endpoints {
		old := &a.Endpoints[i]
		oldKey := old.Kind + "\x00" + old.Name + "\x00" + old.Host + "\x00" + old.Port + "\x00" + old.Detail
		if oldKey != key {
			continue
		}
		for _, src := range ep.Sources {
			if src == "" {
				continue
			}
			exists := false
			for _, osrc := range old.Sources {
				if osrc == src {
					exists = true
					break
				}
			}
			if !exists {
				old.Sources = append(old.Sources, src)
			}
		}
		return
	}
	// 去重 Sources
	seen := map[string]bool{}
	var srcs []string
	for _, src := range ep.Sources {
		if src == "" || seen[src] {
			continue
		}
		seen[src] = true
		srcs = append(srcs, src)
	}
	ep.Sources = srcs
	a.Endpoints = append(a.Endpoints, ep)
}

func analyzeService(svc *Service) {
	if len(svc.Procs) == 0 {
		return
	}
	p := &svc.Procs[0]
	svc.Analysis = &Analysis{Kind: svc.Kind}
	addExeResource(svc, p)

	switch svc.Kind {
	case KindNginx:
		analyzeNginx(svc, p)
	case KindJava, KindTomcat:
		analyzeJava(svc, p)
	case KindRedis:
		analyzeGeneric(svc, p)
		analyzeRedis(svc, p)
	case KindMySQL:
		analyzeGeneric(svc, p)
		analyzeMySQL(svc, p)
	case KindPostgres:
		analyzeGeneric(svc, p)
		analyzePostgres(svc, p)
	case KindMongo:
		analyzeGeneric(svc, p)
		analyzeMongo(svc, p)
	default:
		analyzeGeneric(svc, p)
	}

	var remotes []RemoteConn
	for _, pr := range svc.Procs {
		remotes = append(remotes, pr.Remotes...)
	}
	verifyEndpoints(svc.Analysis.Endpoints, remotes)
	sortResources(svc.Resources)
	sortEndpoints(svc.Analysis.Endpoints)
}

func addExeResource(svc *Service, p *ProcInstance) {
	if p.Exe == "" || p.Exe == "?" {
		return
	}
	exists := false
	if st, err := os.Stat(p.Exe); err == nil && !st.IsDir() {
		exists = true
	}
	note := ""
	if !exists {
		note = "路径不存在或无法访问"
	}
	// 可执行文件只列出不打包，避免把数百 MB 的程序二进制打进备份包
	svc.addResource(Resource{
		Path: p.Exe,
		Kind: "可执行文件",
		Note: note,
		Pack: false,
	})
}

func analyzeGeneric(svc *Service, p *ProcInstance) {
	an := svc.Analysis
	cfgFiles := discoverCmdlineResources(svc, p, an)
	cfgFiles = append(cfgFiles, discoverCwdConfigs(svc, p)...)
	seen := map[string]bool{}
	for _, f := range cfgFiles {
		key := f
		if runtime.GOOS == "windows" {
			key = strings.ToLower(f)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		scanConfigFile(svc, an, f)
	}
}

var configFlagNames = map[string]bool{
	"-c": true, "--config": true, "--conf": true, "-conf": true,
	"--config-file": true, "--conf-file": true, "--configfile": true,
	"--settings": true, "--defaults-file": true, "--defaults-extra-file": true,
}

func isConfigFlagName(name string) bool {
	low := strings.ToLower(name)
	if configFlagNames[low] {
		return true
	}
	if strings.Contains(low, "config") {
		return true
	}
	if strings.Contains(low, "conf") && (strings.HasSuffix(low, "-file") || low == "--conf" || low == "-conf" || low == "-c") {
		return true
	}
	return false
}

func resolveAgainstCwd(raw, cwd string) string {
	raw = strings.TrimSpace(unquote(raw))
	if raw == "" || raw == "?" || strings.HasPrefix(raw, "~") || strings.Contains(raw, "://") {
		return ""
	}
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw)
	}
	if cwd == "" || cwd == "?" {
		return ""
	}
	return filepath.Clean(filepath.Join(cwd, raw))
}

// discoverCmdlineResources 从启动参数中提取配置文件、目录、关联文件等资源
func discoverCmdlineResources(svc *Service, p *ProcInstance, an *Analysis) []string {
	_ = an
	var cfgFiles []string
	seenCfg := map[string]bool{}
	addCfg := func(path string) {
		if !seenCfg[path] {
			seenCfg[path] = true
			cfgFiles = append(cfgFiles, path)
		}
	}
	addConfigDir := func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		count := 0
		for _, ent := range entries {
			if ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
				continue
			}
			if !isConfigCandidateFile(ent.Name()) {
				continue
			}
			fp := filepath.Join(dir, ent.Name())
			svc.addResource(Resource{Path: fp, Kind: "配置文件", Pack: true})
			addCfg(fp)
			count++
			if count >= 50 {
				break
			}
		}
	}
	handle := func(raw string, hint bool) {
		resolved := resolveAgainstCwd(raw, p.Cwd)
		if resolved == "" {
			return
		}
		info, err := os.Stat(resolved)
		if err != nil {
			if hint && isConfigExt(extOf(resolved)) {
				svc.addResource(Resource{Path: resolved, Kind: "配置文件", Note: "路径不存在或无法访问", Pack: false})
			}
			return
		}
		if info.IsDir() {
			kind := "关联目录"
			if hint {
				kind = "配置目录"
			}
			svc.addResource(Resource{Path: resolved, Kind: kind, Pack: false, IsDir: true})
			if hint {
				addConfigDir(resolved)
			}
			return
		}
		ext := extOf(resolved)
		switch {
		case ext == ".jar":
			svc.addResource(Resource{Path: resolved, Kind: "JAR 包", Pack: !isSystemBinPath(resolved)})
		case hint || isConfigExt(ext):
			svc.addResource(Resource{Path: resolved, Kind: "配置文件", Pack: true})
			addCfg(resolved)
		default:
			svc.addResource(Resource{Path: resolved, Kind: "关联文件", Pack: false})
		}
	}

	args := p.Args
	for i := 1; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "" {
			continue
		}
		if strings.HasPrefix(a, "-") {
			name, val := a, ""
			if idx := strings.Index(a, "="); idx > 0 {
				name, val = a[:idx], a[idx+1:]
			}
			if val != "" {
				if isConfigFlagName(name) {
					handle(val, true)
				} else if isConfigExt(extOf(val)) && (strings.HasPrefix(val, "/") || winDriveRe.MatchString(val)) {
					handle(val, false)
				}
				continue
			}
			if isConfigFlagName(name) && i+1 < len(args) {
				i++
				handle(args[i], true)
			}
			continue
		}
		handle(a, false)
	}
	return cfgFiles
}

func isConfigCandidateFile(name string) bool {
	low := strings.ToLower(name)
	if strings.HasSuffix(low, ".lock") {
		return false
	}
	switch low {
	case "package.json", "package-lock.json", "composer.json", "composer.lock", "tsconfig.json":
		return false
	}
	return isConfigExt(extOf(low))
}

func discoverCwdConfigs(svc *Service, p *ProcInstance) []string {
	if isUnsafeCwd(p.Cwd) {
		return nil
	}
	var files []string
	seen := map[string]bool{}
	addDir := func(dir string, limit int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		count := 0
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if strings.HasPrefix(name, ".") || !isConfigCandidateFile(name) {
				continue
			}
			info, err := ent.Info()
			if err != nil || info.Size() > 5<<20 {
				continue
			}
			fp := filepath.Join(dir, name)
			key := fp
			if runtime.GOOS == "windows" {
				key = strings.ToLower(fp)
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			svc.addResource(Resource{Path: fp, Kind: "配置文件", Pack: true})
			files = append(files, fp)
			count++
			if count >= limit {
				break
			}
		}
	}
	addDir(p.Cwd, 30)
	for _, sub := range []string{"config", "conf"} {
		addDir(filepath.Join(p.Cwd, sub), 20)
	}
	return files
}

func scanConfigFile(svc *Service, an *Analysis, path string) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil || len(b) == 0 || bytes.IndexByte(b, 0) >= 0 {
		return
	}
	findings := extractConfig(string(b), path, path)
	for _, ep := range findings.Endpoints {
		an.addEndpoint(ep)
	}
	for _, cp := range findings.Paths {
		addLocalPathResource(svc, cp)
	}
}

func addLocalPathResource(svc *Service, cp configPath) {
	p := strings.TrimSpace(cp.Path)
	if p == "" {
		return
	}
	p = filepath.Clean(p)
	info, err := os.Stat(p)
	exists := err == nil
	isDir := exists && info.IsDir()
	note := ""
	if cp.Key != "" {
		note = "配置项: " + cp.Key
	} else if cp.Source != "" {
		note = "来源: " + cp.Source
	}
	if !exists {
		if note != "" {
			note += "；"
		}
		note += "路径不存在或无法访问"
	}
	svc.addResource(Resource{Path: p, Kind: "本地路径关联", Note: note, Pack: false, IsDir: isDir})
}

func verifyEndpoints(eps []Endpoint, remotes []RemoteConn) {
	if len(eps) == 0 {
		return
	}
	cache := map[string][]string{}
	resolve := func(host string) []string {
		if ips, ok := cache[host]; ok {
			return ips
		}
		var ips []string
		if ip := net.ParseIP(host); ip != nil {
			ips = []string{ip.String()}
		} else if strings.EqualFold(host, "localhost") {
			ips = []string{"127.0.0.1", "::1"}
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
			if addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host); err == nil {
				for _, a := range addrs {
					ips = append(ips, a.IP.String())
				}
			}
			cancel()
		}
		cache[host] = ips
		return ips
	}
	for i := range eps {
		ep := &eps[i]
		if ep.Host == "" || ep.Port == "" {
			ep.Verified = ""
			continue
		}
		hasPort := false
		for _, r := range remotes {
			if strings.HasPrefix(r.Proto, "tcp") && r.Port == ep.Port {
				hasPort = true
				break
			}
		}
		if !hasPort {
			ep.Verified = "未发现存活连接"
			continue
		}
		ips := resolve(ep.Host)
		hostIsIP := net.ParseIP(ep.Host) != nil
		exact, portMatch := false, false
		for _, r := range remotes {
			if !strings.HasPrefix(r.Proto, "tcp") || r.Port != ep.Port {
				continue
			}
			rip := normalizeIP(r.IP)
			for _, ip := range ips {
				if normalizeIP(ip) == rip {
					exact = true
					break
				}
			}
			if exact {
				break
			}
			if !hostIsIP {
				portMatch = true
			}
		}
		switch {
		case exact:
			ep.Verified = "已建立连接"
		case portMatch:
			ep.Verified = "端口匹配"
		default:
			ep.Verified = "未发现存活连接"
		}
	}
}

func normalizeIP(ip string) string {
	if p := net.ParseIP(strings.TrimSpace(ip)); p != nil {
		return p.String()
	}
	return strings.TrimSpace(ip)
}

func resourceKindOrder(kind string) int {
	switch kind {
	case "可执行文件":
		return 0
	case "配置文件":
		return 1
	case "Docker Compose 配置":
		return 1
	case "Docker 环境文件":
		return 2
	case "配置目录":
		return 2
	case "JAR 包":
		return 3
	case "HTML/静态资源":
		return 4
	case "Docker 挂载":
		return 4
	case "证书/密钥":
		return 5
	case "数据目录":
		return 6
	case "本地路径关联":
		return 7
	case "关联目录":
		return 8
	case "Docker 挂载目录":
		return 8
	case "关联文件":
		return 9
	case "Docker 数据卷":
		return 9
	case "日志":
		return 10
	case "Compose 工作目录":
		return 11
	default:
		return 20
	}
}

func sortResources(list []Resource) {
	sort.SliceStable(list, func(i, j int) bool {
		oi, oj := resourceKindOrder(list[i].Kind), resourceKindOrder(list[j].Kind)
		if oi != oj {
			return oi < oj
		}
		return list[i].Path < list[j].Path
	})
}

func endpointKindOrder(kind string) int {
	switch kind {
	case "数据库":
		return 0
	case "中间件":
		return 1
	case "反向代理":
		return 2
	case "第三方对接":
		return 3
	default:
		return 9
	}
}

func sortEndpoints(list []Endpoint) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		oa, ob := endpointKindOrder(a.Kind), endpointKindOrder(b.Kind)
		if oa != ob {
			return oa < ob
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Host != b.Host {
			return a.Host < b.Host
		}
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		return a.Detail < b.Detail
	})
}
