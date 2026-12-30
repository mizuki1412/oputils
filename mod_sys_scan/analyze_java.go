package mod_sys_scan

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"oputils/common/fileutil"
)

func javaMainInfo(args []string, cwd string) (jarPath, mainClass string) {
	// args[0] 是 java 可执行文件本身
	for i := 1; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "" {
			continue
		}
		if a == "-jar" && i+1 < len(args) {
			raw := strings.TrimSpace(args[i+1])
			jarPath = resolveAgainstCwd(raw, cwd)
			if jarPath == "" {
				jarPath = raw
			}
			return jarPath, ""
		}
		if strings.HasPrefix(a, "-jar=") {
			raw := strings.TrimSpace(a[len("-jar="):])
			jarPath = resolveAgainstCwd(raw, cwd)
			if jarPath == "" {
				jarPath = raw
			}
			return jarPath, ""
		}
		if a == "-cp" || a == "-classpath" || a == "--class-path" || a == "-p" || a == "--module-path" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		mainClass = a
		break
	}
	return
}

func tomcatBaseDir(args []string, cwd string) string {
	for _, a := range args {
		a = strings.TrimSpace(a)
		for _, key := range []string{"-Dcatalina.base=", "-Dcatalina.home="} {
			if strings.HasPrefix(a, key) {
				v := strings.TrimSpace(a[len(key):])
				if v == "" {
					continue
				}
				if r := resolveAgainstCwd(v, cwd); r != "" {
					return r
				}
				return filepath.Clean(v)
			}
		}
	}
	return ""
}

func analyzeJava(svc *Service, p *ProcInstance) {
	an := svc.Analysis
	jarPath, mainClass := javaMainInfo(p.Args, p.Cwd)

	seenCfg := map[string]bool{}
	var configFiles []string
	addCfg := func(fp string) {
		if fp == "" || seenCfg[fp] {
			return
		}
		seenCfg[fp] = true
		configFiles = append(configFiles, fp)
	}

	var configLocations []string
	var noteProps []string
	for _, raw := range p.Args {
		a := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(a, "-D"):
			kv := a[2:]
			key, val := kv, ""
			if idx := strings.Index(kv, "="); idx >= 0 {
				key, val = kv[:idx], kv[idx+1:]
			}
			if isConfigLocationKey(key) {
				configLocations = append(configLocations, val)
			}
			if isUsefulJvmProp(key) && !isSensitiveKey(key) {
				noteProps = append(noteProps, "-D"+key+"="+sanitizeNoteValue(truncateRunes(val, 120)))
			}
		case strings.HasPrefix(a, "--"):
			kv := a[2:]
			idx := strings.Index(kv, "=")
			if idx <= 0 {
				continue
			}
			key, val := kv[:idx], kv[idx+1:]
			if isConfigLocationKey(key) {
				configLocations = append(configLocations, val)
			}
			if isUsefulAppProp(key) && !isSensitiveKey(key) {
				noteProps = append(noteProps, "--"+key+"="+sanitizeNoteValue(truncateRunes(val, 120)))
			}
		}
	}

	for _, locs := range configLocations {
		for _, item := range strings.Split(locs, ",") {
			item = strings.TrimSpace(item)
			for strings.HasPrefix(strings.ToLower(item), "optional:") {
				item = item[len("optional:"):]
			}
			if strings.HasPrefix(strings.ToLower(item), "classpath:") {
				continue
			}
			if strings.HasPrefix(strings.ToLower(item), "file:") {
				item = item[len("file:"):]
			}
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			resolved := resolveAgainstCwd(item, p.Cwd)
			if resolved == "" {
				continue
			}
			info, err := os.Stat(resolved)
			if err != nil {
				if isConfigExt(extOf(resolved)) || strings.HasSuffix(item, "/") {
					svc.addResource(Resource{Path: resolved, Kind: "配置文件", Note: "配置位置不存在或无法访问", Pack: false})
				}
				continue
			}
			if info.IsDir() {
				svc.addResource(Resource{Path: resolved, Kind: "配置目录", Pack: true, IsDir: true})
				entries, err := os.ReadDir(resolved)
				if err == nil {
					count := 0
					for _, ent := range entries {
						if ent.IsDir() || strings.HasPrefix(ent.Name(), ".") || !isConfigCandidateFile(ent.Name()) {
							continue
						}
						fp := filepath.Join(resolved, ent.Name())
						svc.addResource(Resource{Path: fp, Kind: "配置文件", Pack: true})
						addCfg(fp)
						count++
						if count >= 50 {
							break
						}
					}
				}
			} else {
				svc.addResource(Resource{Path: resolved, Kind: "配置文件", Pack: true})
				addCfg(resolved)
			}
		}
	}

	for _, f := range discoverCwdConfigs(svc, p) {
		addCfg(f)
	}
	analyzeJavaClasspath(svc, p, jarPath)

	if base := tomcatBaseDir(p.Args, p.Cwd); base != "" {
		analyzeTomcat(svc, an, base)
	}
	if jarPath != "" {
		analyzeJar(svc, an, jarPath)
	}

	for _, f := range configFiles {
		scanConfigFile(svc, an, f)
	}

	if mainClass != "" {
		an.Notes = append(an.Notes, "主类: "+mainClass)
	}
	if len(noteProps) > 20 {
		noteProps = noteProps[:20]
	}
	if len(noteProps) > 0 {
		an.Notes = append(an.Notes, "JVM/启动参数: "+strings.Join(noteProps, "，"))
	}
}

func isConfigLocationKey(key string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	return lk == "spring.config.location" || lk == "spring.config.additional-location" ||
		lk == "config.location" || lk == "config.file"
}

func isUsefulJvmProp(key string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	for _, pre := range []string{"spring.", "server.", "logging.", "catalina.", "user.", "druid.", "mybatis."} {
		if strings.HasPrefix(lk, pre) {
			return true
		}
	}
	for _, suf := range []string{".path", ".file", ".dir", ".location", ".home", ".base"} {
		if strings.HasSuffix(lk, suf) {
			return true
		}
	}
	return lk == "java.io.tmpdir"
}

func isUsefulAppProp(key string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	for _, pre := range []string{"spring.", "server.", "logging.", "management.", "druid.", "mybatis."} {
		if strings.HasPrefix(lk, pre) {
			return true
		}
	}
	for _, suf := range []string{".path", ".file", ".dir", ".location", ".home", ".base", ".port"} {
		if strings.HasSuffix(lk, suf) {
			return true
		}
	}
	return false
}

func isSensitiveKey(key string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	for _, t := range []string{"password", "passwd", "pwd", "secret", "token", "accesskey", "access-key", "privatekey", "private-key", "credential", "api-key", "apikey", "auth"} {
		if strings.Contains(lk, t) {
			return true
		}
	}
	return false
}

var (
	urlUserInfoRe = regexp.MustCompile(`://[^/@\s]+@`)
	secretParamRe = regexp.MustCompile(`(?i)(password|passwd|pwd|secret|token|key|auth)=([^&\s;]+)`)
)

// sanitizeNoteValue 脱敏参数值中的 URL 凭据与敏感查询参数
func sanitizeNoteValue(v string) string {
	v = urlUserInfoRe.ReplaceAllString(v, "://***@")
	v = secretParamRe.ReplaceAllString(v, "$1=***")
	return v
}

func analyzeJavaClasspath(svc *Service, p *ProcInstance, mainJar string) {
	var cpValues []string
	for i := 0; i < len(p.Args); i++ {
		a := strings.TrimSpace(p.Args[i])
		if a == "-cp" || a == "-classpath" || a == "--class-path" {
			if i+1 < len(p.Args) {
				cpValues = append(cpValues, p.Args[i+1])
				i++
			}
		}
	}
	seen := map[string]bool{}
	count := 0
	for _, cp := range cpValues {
		for _, entry := range splitClasspath(cp) {
			entry = strings.TrimSpace(unquote(entry))
			if entry == "" || seen[entry] {
				continue
			}
			seen[entry] = true
			wildcard := strings.HasSuffix(entry, "/*") || strings.HasSuffix(entry, `\*`)
			if wildcard {
				entry = strings.TrimSuffix(strings.TrimSuffix(entry, "/*"), `\*`)
			}
			resolved := resolveAgainstCwd(entry, p.Cwd)
			if resolved == "" {
				continue
			}
			info, err := os.Stat(resolved)
			if err != nil {
				continue
			}
			if info.IsDir() {
				if isSystemBinPath(resolved) {
					continue
				}
				kind := "classpath 目录"
				if wildcard {
					kind = "JAR 目录"
				}
				svc.addResource(Resource{Path: resolved, Kind: kind, Pack: true, IsDir: true})
				count++
				if count >= 50 {
					return
				}
				continue
			}
			if extOf(resolved) == ".jar" && !isSystemBinPath(resolved) && resolved != mainJar {
				svc.addResource(Resource{Path: resolved, Kind: "JAR 包", Pack: true})
				count++
				if count >= 50 {
					return
				}
			}
		}
	}
}

func splitClasspath(cp string) []string {
	if filepath.ListSeparator == ';' {
		return strings.Split(cp, ";")
	}
	return strings.Split(cp, ":")
}

func analyzeTomcat(svc *Service, an *Analysis, base string) {
	if base == "" {
		return
	}
	info, err := os.Stat(base)
	if err != nil || !info.IsDir() {
		an.Notes = append(an.Notes, "catalina.base 路径不存在或无法访问: "+base)
		return
	}
	an.Notes = append(an.Notes, "catalina.base: "+base)
	confDir := filepath.Join(base, "conf")
	if st, err := os.Stat(confDir); err == nil && st.IsDir() {
		svc.addResource(Resource{Path: confDir, Kind: "配置目录", Pack: true, IsDir: true})
		for _, name := range []string{"server.xml", "context.xml", "web.xml", "tomcat-users.xml", "logging.properties", "catalina.properties"} {
			fp := filepath.Join(confDir, name)
			if fileutil.IsFile(fp) {
				svc.addResource(Resource{Path: fp, Kind: "配置文件", Pack: true})
				scanConfigFile(svc, an, fp)
			}
		}
		if files, _ := filepath.Glob(filepath.Join(confDir, "Catalina", "localhost", "*.xml")); len(files) > 0 {
			sort.Strings(files)
			for i, f := range files {
				if i >= 50 {
					break
				}
				svc.addResource(Resource{Path: f, Kind: "配置文件", Pack: true})
				if b, err := os.ReadFile(f); err == nil {
					for _, m := range docBaseRe.FindAllStringSubmatch(string(b), -1) {
						raw := strings.TrimSpace(m[1])
						if raw == "" || strings.Contains(raw, "$") {
							continue
						}
						if !filepath.IsAbs(raw) {
							raw = filepath.Join(base, raw)
						}
						st, err := os.Stat(raw)
						if err == nil {
							svc.addResource(Resource{Path: filepath.Clean(raw), Kind: "Web 应用目录", Pack: true, IsDir: st.IsDir()})
						}
					}
				}
			}
		}
	}
	if st, err := os.Stat(filepath.Join(base, "webapps")); err == nil && st.IsDir() {
		svc.addResource(Resource{Path: filepath.Join(base, "webapps"), Kind: "Web 应用目录", Pack: true, IsDir: true})
	}
	for _, name := range []string{"setenv.sh", "setenv.bat"} {
		fp := filepath.Join(base, "bin", name)
		if fileutil.IsFile(fp) {
			svc.addResource(Resource{Path: fp, Kind: "配置文件", Pack: true})
		}
	}
	if st, err := os.Stat(filepath.Join(base, "logs")); err == nil && st.IsDir() {
		svc.addResource(Resource{Path: filepath.Join(base, "logs"), Kind: "日志", Pack: false, IsDir: true})
	}
}

var docBaseRe = regexp.MustCompile(`(?i)docBase\s*=\s*["']([^"']+)["']`)

// shortcut: JAR 只筛选读取常见配置条目（BOOT-INF/classes、WEB-INF/classes 及少量 XML），不扫描嵌套依赖 jar；需要分析依赖库内配置时再扩展
func analyzeJar(svc *Service, an *Analysis, jarPath string) {
	st, err := os.Stat(jarPath)
	if err != nil || st.IsDir() {
		svc.addResource(Resource{Path: jarPath, Kind: "JAR 包", Note: "文件不存在或无法访问", Pack: false})
		an.Notes = append(an.Notes, "JAR 文件不存在或无法访问: "+jarPath)
		return
	}
	svc.addResource(Resource{Path: jarPath, Kind: "JAR 包", Pack: true})

	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		an.Notes = append(an.Notes, "无法按 zip 解析 JAR: "+jarPath+" ("+err.Error()+")")
		return
	}
	defer zr.Close()

	hasBoot := false
	for _, f := range zr.File {
		low := strings.ToLower(f.Name)
		if strings.HasPrefix(low, "boot-inf/classes/") || strings.HasPrefix(low, "web-inf/classes/") {
			hasBoot = true
			break
		}
	}

	for _, f := range zr.File {
		if strings.EqualFold(f.Name, "META-INF/MANIFEST.MF") {
			if data := readZipFile(f, 128<<10); len(data) > 0 {
				mf := parseManifest(string(data))
				var parts []string
				for _, k := range []string{"Start-Class", "Main-Class", "Implementation-Version", "Spring-Boot-Version"} {
					if v := strings.TrimSpace(mf[k]); v != "" {
						parts = append(parts, k+"="+v)
					}
				}
				if len(parts) > 0 {
					an.Notes = append(an.Notes, "JAR Manifest: "+strings.Join(parts, "，"))
				}
			}
			break
		}
	}

	var cands []*zip.File
	for _, f := range zr.File {
		if isJarConfigEntry(f.Name, hasBoot) {
			cands = append(cands, f)
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].Name < cands[j].Name })

	const (
		maxEntries = 60
		maxEach    = 512 << 10
		maxTotal   = 4 << 20
	)
	totalRead := 0
	analyzed := 0
	for _, f := range cands {
		if analyzed >= maxEntries || totalRead >= maxTotal {
			break
		}
		if f.UncompressedSize64 > 2<<20 {
			continue
		}
		data := readZipFile(f, maxEach)
		if len(data) == 0 || bytes.IndexByte(data, 0) >= 0 {
			continue
		}
		totalRead += len(data)
		analyzed++
		src := jarPath + "!/" + f.Name
		an.JarConfigs = append(an.JarConfigs, src)
		findings := extractConfig(string(data), src, f.Name)
		for _, ep := range findings.Endpoints {
			an.addEndpoint(ep)
		}
		for _, cp := range findings.Paths {
			addLocalPathResource(svc, cp)
		}
	}
	if analyzed == 0 {
		an.Notes = append(an.Notes, "JAR 内未发现可读取的配置文件条目")
	}
}

func isJarConfigEntry(name string, hasBoot bool) bool {
	low := strings.ToLower(name)
	if strings.HasSuffix(low, "/") || strings.HasPrefix(low, "meta-inf/") {
		return false
	}
	underClasses := strings.HasPrefix(low, "boot-inf/classes/") || strings.HasPrefix(low, "web-inf/classes/")
	if hasBoot && !underClasses {
		return false
	}
	if !hasBoot && strings.Count(low, "/") > 4 {
		return false
	}
	base := strings.ToLower(pathBase(low))
	ext := extOf(low)
	switch ext {
	case ".yml", ".yaml", ".properties":
		return true
	case ".xml":
		for _, kw := range []string{"applicationcontext", "spring", "datasource", "druid", "logback", "log4j2", "logback-spring", "server"} {
			if strings.Contains(base, kw) {
				return true
			}
		}
		return false
	case ".conf", ".ini", ".toml":
		return underClasses || !hasBoot
	}
	return false
}

func readZipFile(f *zip.File, limit int64) []byte {
	rc, err := f.Open()
	if err != nil {
		return nil
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, limit))
	if err != nil {
		return nil
	}
	return b
}

func parseManifest(content string) map[string]string {
	res := map[string]string{}
	var lines []string
	for _, raw := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(raw, " ") && len(lines) > 0 {
			lines[len(lines)-1] += strings.TrimSpace(raw)
			continue
		}
		lines = append(lines, raw)
	}
	for _, l := range lines {
		i := strings.Index(l, ":")
		if i <= 0 {
			continue
		}
		key := strings.TrimSpace(l[:i])
		val := strings.TrimSpace(l[i+1:])
		if _, exists := res[key]; !exists {
			res[key] = val
		}
	}
	return res
}
