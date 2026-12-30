package mod_sys_scan

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

type ngxToken struct {
	text  string
	delim byte // ';' '{' '}'；0 表示普通词
}

func tokenizeNginx(content string) []ngxToken {
	var toks []ngxToken
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			toks = append(toks, ngxToken{text: cur.String()})
			cur.Reset()
		}
	}
	var quote byte
	for i := 0; i < len(content); i++ {
		c := content[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(content) {
				if content[i+1] == quote {
					cur.WriteByte(quote)
					i++
					continue
				}
				cur.WriteByte(c)
				continue
			}
			if c == quote {
				quote = 0
				continue
			}
			cur.WriteByte(c)
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '#':
			for i+1 < len(content) && content[i+1] != '\n' {
				i++
			}
			flush()
		case ';', '{', '}':
			flush()
			toks = append(toks, ngxToken{delim: c})
		case ' ', '\t', '\r', '\n':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return toks
}

type nginxProxyTarget struct {
	directive string
	value     string
	context   string
	file      string
}

type nginxParser struct {
	svc          *Service
	prefix       string
	exeDir       string
	cwd          string
	confPath     string
	currentFile  string
	visited      map[string]bool
	files        []string
	upstreams    map[string][]string
	proxyTargets []nginxProxyTarget
	notes        []string
	noteSeen     map[string]bool
}

func (p *nginxParser) addNote(s string) {
	if s == "" {
		return
	}
	if p.noteSeen[s] {
		return
	}
	p.noteSeen[s] = true
	p.notes = append(p.notes, s)
}

func nginxOptionValue(p *ProcInstance, flag string) string {
	for i := 1; i < len(p.Args); i++ {
		a := p.Args[i]
		if a == flag && i+1 < len(p.Args) {
			return strings.TrimSpace(p.Args[i+1])
		}
		if strings.HasPrefix(a, flag) && len(a) > len(flag) {
			rest := a[len(flag):]
			if strings.HasPrefix(rest, "=") {
				rest = rest[1:]
			}
			if rest != "" && !strings.HasPrefix(rest, "-") {
				return strings.TrimSpace(rest)
			}
		}
	}
	// nginx 会改写进程标题（如 "nginx: master process /usr/sbin/nginx -c /x.conf"），从完整命令中兜底匹配
	re := regexp.MustCompile(`(?:^|\s)` + regexp.QuoteMeta(flag) + `(?:\s+|=)?([^\s;]+)`)
	if m := re.FindStringSubmatch(p.Cmdline); len(m) == 2 {
		return strings.TrimSpace(strings.Trim(m[1], `"'`))
	}
	return ""
}

func nginxConfigArgHint(p *ProcInstance) string {
	return nginxOptionValue(p, "-c") + "|" + nginxOptionValue(p, "-p")
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func findNginxConfig(p *ProcInstance) (confPath, prefix, exeDir string) {
	if p.Exe != "" && p.Exe != "?" {
		exeDir = filepath.Dir(p.Exe)
	}
	if pArg := nginxOptionValue(p, "-p"); pArg != "" {
		if v := resolveAgainstCwd(pArg, p.Cwd); v != "" {
			prefix = v
		} else if v := resolveAgainstCwd(pArg, exeDir); v != "" {
			prefix = v
		}
	}
	if prefix == "" && exeDir != "" && strings.EqualFold(pathBase(exeDir), "sbin") {
		prefix = filepath.Dir(exeDir)
	}
	if cArg := nginxOptionValue(p, "-c"); cArg != "" {
		for _, base := range []string{p.Cwd, prefix, exeDir} {
			if base == "" || base == "?" {
				continue
			}
			cand := cArg
			if !filepath.IsAbs(cand) {
				cand = filepath.Join(base, cand)
			}
			if fileExists(cand) {
				confPath = filepath.Clean(cand)
				break
			}
		}
		if confPath == "" {
			if v := resolveAgainstCwd(cArg, p.Cwd); v != "" {
				confPath = v
			} else {
				confPath = cArg
			}
		}
	}
	if confPath == "" || !fileExists(confPath) {
		var cands []string
		if prefix != "" {
			cands = append(cands, filepath.Join(prefix, "conf", "nginx.conf"))
		}
		if exeDir != "" {
			cands = append(cands, filepath.Join(exeDir, "..", "conf", "nginx.conf"), filepath.Join(exeDir, "conf", "nginx.conf"))
		}
		cands = append(cands,
			"/etc/nginx/nginx.conf",
			"/usr/local/nginx/conf/nginx.conf",
			"/usr/local/openresty/nginx/conf/nginx.conf",
			"/etc/openresty/nginx.conf",
			"/usr/local/etc/nginx/nginx.conf",
		)
		found := ""
		for _, c := range cands {
			c = filepath.Clean(c)
			if fileExists(c) {
				found = c
				break
			}
		}
		if found != "" || confPath == "" {
			confPath = found
		}
	}
	if prefix == "" && confPath != "" {
		confDir := filepath.Dir(confPath)
		if strings.EqualFold(pathBase(confDir), "conf") {
			prefix = filepath.Dir(confDir)
		} else {
			prefix = confDir
		}
	}
	return confPath, prefix, exeDir
}

// shortcut: nginx 配置用自实现 tokenizer 展开 include 并解析常见指令，不执行 nginx -T；遇到复杂变量/动态模块配置可能有遗漏，需要全量官方展开时改用 nginx -T
func analyzeNginx(svc *Service, p *ProcInstance) {
	an := svc.Analysis
	confPath, prefix, exeDir := findNginxConfig(p)
	if confPath == "" {
		an.Notes = append(an.Notes, "未找到 nginx 配置文件（-c 参数及常见默认路径均不可用）")
		return
	}
	np := &nginxParser{
		svc:       svc,
		prefix:    prefix,
		exeDir:    exeDir,
		cwd:       p.Cwd,
		confPath:  confPath,
		visited:   map[string]bool{},
		upstreams: map[string][]string{},
		noteSeen:  map[string]bool{},
	}
	np.parseFile(confPath, 0)

	hasHTML := false
	for _, r := range svc.Resources {
		if r.Kind == "HTML/静态资源" {
			hasHTML = true
			break
		}
	}
	if !hasHTML {
		for _, cand := range nginxDefaultHTMLDirs(prefix, exeDir, p.Cwd) {
			if st, err := os.Stat(cand); err == nil && st.IsDir() {
				svc.addResource(Resource{Path: cand, Kind: "HTML/静态资源", Note: "默认静态目录", Pack: true, IsDir: true})
				break
			}
		}
	}

	for _, t := range np.proxyTargets {
		addNginxProxyEndpoint(an, np, t)
	}
	for _, n := range np.notes {
		an.Notes = append(an.Notes, n)
	}
	if len(np.files) > 0 {
		an.Notes = append(an.Notes, fmt.Sprintf("解析 nginx 配置文件 %d 个", len(np.files)))
	}
}

func nginxDefaultHTMLDirs(prefix, exeDir, cwd string) []string {
	var cands []string
	if prefix != "" && prefix != "?" {
		cands = append(cands, filepath.Join(prefix, "html"))
	}
	if exeDir != "" && exeDir != "?" {
		cands = append(cands, filepath.Join(exeDir, "..", "html"))
	}
	if cwd != "" && cwd != "?" {
		cands = append(cands, filepath.Join(cwd, "html"))
	}
	cands = append(cands,
		"/usr/share/nginx/html",
		"/usr/local/nginx/html",
		"/usr/share/openresty/html",
		"/var/www/html",
	)
	seen := map[string]bool{}
	var res []string
	for _, c := range cands {
		c = filepath.Clean(c)
		if seen[c] {
			continue
		}
		seen[c] = true
		res = append(res, c)
	}
	return res
}

func (p *nginxParser) parseFile(path string, depth int) {
	if depth > 16 || len(p.files) > 300 {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	key := abs
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	if p.visited[key] {
		return
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		if depth == 0 {
			p.addNote("读取 nginx 配置文件失败: " + path + " (" + err.Error() + ")")
		}
		return
	}
	p.visited[key] = true
	p.files = append(p.files, abs)
	p.svc.addResource(Resource{Path: abs, Kind: "配置文件", Pack: true})

	prevFile := p.currentFile
	p.currentFile = abs
	defer func() { p.currentFile = prevFile }()

	toks := tokenizeNginx(string(b))
	idx := 0
	p.parseTokens(toks, &idx, filepath.Dir(abs), nil, depth, false)
}

func (p *nginxParser) parseTokens(toks []ngxToken, idx *int, confDir string, ctx []string, depth int, inBlock bool) {
	var words []string
	for *idx < len(toks) {
		tok := toks[*idx]
		*idx = *idx + 1
		if tok.delim == 0 {
			words = append(words, tok.text)
			continue
		}
		switch tok.delim {
		case ';':
			if len(words) > 0 {
				p.handleDirective(words, confDir, ctx, depth)
			}
			words = nil
		case '{':
			if len(words) > 0 {
				block := words[0]
				if len(words) > 1 {
					block = words[0] + " " + strings.Join(words[1:], " ")
				}
				newCtx := append(append([]string{}, ctx...), block)
				p.parseTokens(toks, idx, confDir, newCtx, depth, true)
			} else {
				p.parseTokens(toks, idx, confDir, ctx, depth, true)
			}
			words = nil
		case '}':
			if len(words) > 0 {
				p.handleDirective(words, confDir, ctx, depth)
				words = nil
			}
			return
		}
	}
	if len(words) > 0 {
		p.handleDirective(words, confDir, ctx, depth)
	}
}

func (p *nginxParser) contextString(ctx []string) string {
	return strings.Join(ctx, " > ")
}

func (p *nginxParser) handleDirective(words []string, confDir string, ctx []string, depth int) {
	name := strings.ToLower(words[0])
	args := words[1:]
	context := p.contextString(ctx)

	switch name {
	case "include":
		if len(args) == 0 {
			return
		}
		files := p.resolveInclude(args[0], confDir, context)
		if len(files) == 0 {
			p.addNote("nginx include 未匹配到文件: " + args[0] + "（" + p.currentFile + "）")
			return
		}
		for _, f := range files {
			p.parseFile(f, depth+1)
		}
	case "root", "alias":
		if len(args) == 0 {
			return
		}
		raw := args[0]
		if strings.ContainsAny(raw, "$*") || strings.HasPrefix(raw, "~") || strings.ContainsAny(raw, "()^") {
			return
		}
		resolved := p.resolvePath(raw, confDir)
		if resolved == "" {
			return
		}
		note := "指令: " + name
		if context != "" {
			note += "（" + context + "）"
		}
		addNginxPathResource(p.svc, resolved, "HTML/静态资源", true, note)
	case "ssl_certificate", "ssl_certificate_key", "ssl_trusted_certificate", "ssl_client_certificate", "ssl_dhparam":
		if len(args) == 0 {
			return
		}
		p.addFileResource(args[0], confDir, "证书/密钥", true, name)
	case "access_log", "error_log":
		if len(args) == 0 {
			return
		}
		v := args[0]
		lv := strings.ToLower(v)
		if v == "" || lv == "off" || lv == "stderr" || strings.HasPrefix(lv, "syslog:") {
			return
		}
		p.addFileResource(v, confDir, "日志", false, name)
	case "proxy_pass", "fastcgi_pass", "uwsgi_pass", "grpc_pass", "scgi_pass", "memcached_pass":
		if len(args) == 0 {
			return
		}
		p.proxyTargets = append(p.proxyTargets, nginxProxyTarget{
			directive: name,
			value:     args[0],
			context:   context,
			file:      p.currentFile,
		})
	case "server":
		if len(ctx) == 0 || len(args) == 0 {
			return
		}
		last := ctx[len(ctx)-1]
		if !strings.HasPrefix(last, "upstream ") {
			return
		}
		up := strings.TrimSpace(strings.TrimPrefix(last, "upstream "))
		if up == "" {
			return
		}
		p.upstreams[up] = append(p.upstreams[up], strings.Join(args, " "))
	}
}

func (p *nginxParser) addFileResource(raw, confDir, kind string, packable bool, directive string) {
	resolved := p.resolvePath(raw, confDir)
	if resolved == "" {
		return
	}
	note := "指令: " + directive
	if p.currentFile != "" {
		note += "（" + filepath.Base(p.currentFile) + "）"
	}
	addNginxPathResource(p.svc, resolved, kind, packable, note)
}

func addNginxPathResource(svc *Service, path, kind string, packable bool, note string) {
	path = strings.TrimSpace(path)
	if path == "" || path == "?" {
		return
	}
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	exists := err == nil
	isDir := exists && info.IsDir()
	pack := packable && exists
	if !exists {
		if note != "" {
			note += "；"
		}
		note += "路径不存在或无法访问"
	}
	svc.addResource(Resource{Path: path, Kind: kind, Note: note, Pack: pack, IsDir: isDir})
}

func (p *nginxParser) resolveInclude(pattern, confDir, context string) []string {
	pat := filepath.FromSlash(pattern)
	_ = context
	var bases []string
	if filepath.IsAbs(pat) {
		bases = []string{""}
	} else {
		bases = []string{confDir, p.prefix, p.cwd, p.exeDir}
	}
	for _, base := range bases {
		if base == "?" {
			continue
		}
		full := pat
		if base != "" {
			full = filepath.Join(base, pat)
		}
		matches, err := filepath.Glob(full)
		if err != nil {
			continue
		}
		if len(matches) == 0 {
			if st, err := os.Stat(full); err == nil && !st.IsDir() {
				matches = []string{full}
			}
		}
		var files []string
		for _, m := range matches {
			if st, err := os.Stat(m); err == nil && !st.IsDir() {
				files = append(files, m)
			}
		}
		if len(files) > 0 {
			sort.Strings(files)
			return files
		}
	}
	return nil
}

func (p *nginxParser) resolvePath(raw, confDir string) string {
	raw = strings.TrimSpace(unquote(raw))
	if raw == "" || strings.Contains(raw, "$") {
		return ""
	}
	pth := filepath.FromSlash(raw)
	if filepath.IsAbs(pth) {
		return filepath.Clean(pth)
	}
	var bases []string
	bases = append(bases, confDir, p.prefix, p.cwd, p.exeDir)
	bases = append(bases, "/usr/share/nginx", "/usr/local/nginx", "/usr/local/openresty/nginx", "/var/www")
	seen := map[string]bool{}
	first := ""
	for _, base := range bases {
		if base == "" || base == "?" {
			continue
		}
		cand := filepath.Clean(filepath.Join(base, pth))
		if seen[cand] {
			continue
		}
		seen[cand] = true
		if first == "" {
			first = cand
		}
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return first
}

func addNginxProxyEndpoint(an *Analysis, np *nginxParser, t nginxProxyTarget) {
	val := strings.TrimSpace(t.value)
	if val == "" {
		return
	}
	if strings.Contains(val, "$") {
		an.Notes = append(an.Notes, "反向代理目标含变量，未解析: "+t.directive+" "+sanitizeNoteValue(val)+"（"+t.context+"）")
		return
	}
	scheme := ""
	rest := val
	if i := strings.Index(val, "://"); i > 0 {
		scheme = strings.ToLower(val[:i])
		rest = val[i+3:]
	}
	if strings.HasPrefix(strings.ToLower(rest), "unix:") {
		sock := strings.TrimPrefix(rest, "unix:")
		if i := strings.IndexAny(sock, " /"); i > 0 {
			sock = sock[:i]
		}
		an.Notes = append(an.Notes, "反向代理使用 unix socket: "+sock+"（"+t.directive+"）")
		return
	}
	authority := rest
	path := ""
	if i := strings.IndexAny(rest, "/"); i >= 0 {
		authority = rest[:i]
		path = rest[i:]
	}
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		authority = authority[at+1:]
	}
	authority = trimURLTail(authority)
	if authority == "" {
		return
	}
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	detailPath := truncateRunes(strings.TrimSpace(path), 120)
	source := t.file + " [" + t.context + "]"

	if servers, ok := np.upstreams[authority]; ok {
		for _, srv := range servers {
			hostport := firstField(srv)
			defaultPort := ""
			switch scheme {
			case "http", "grpc":
				defaultPort = "80"
			case "https":
				defaultPort = "443"
			}
			host, port, ok2 := parseHostPortWithDefault(hostport, defaultPort)
			if !ok2 {
				continue
			}
			detail := "upstream " + authority
			if detailPath != "" {
				detail += " " + detailPath
			}
			an.addEndpoint(Endpoint{
				Kind: "反向代理", Name: t.directive, Host: strings.ToLower(host), Port: port,
				Detail: detail, Sources: []string{source},
			})
		}
		return
	}

	defaultPort := ""
	switch scheme {
	case "http", "grpc":
		defaultPort = "80"
	case "https":
		defaultPort = "443"
	}
	host, port, ok := parseHostPortWithDefault(authority, defaultPort)
	if !ok || (scheme == "" && port == "") {
		an.Notes = append(an.Notes, "未能解析反向代理目标: "+t.directive+" "+sanitizeNoteValue(val)+"（"+t.context+"）")
		return
	}
	an.addEndpoint(Endpoint{
		Kind: "反向代理", Name: t.directive, Host: strings.ToLower(host), Port: port,
		Detail: detailPath, Sources: []string{source},
	})
}

func firstField(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}
