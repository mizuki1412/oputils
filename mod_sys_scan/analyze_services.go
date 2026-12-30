package mod_sys_scan

import (
	"os"
	"path/filepath"
	"strings"
)

func argFlagValues(args []string, flags ...string) []string {
	set := map[string]bool{}
	for _, f := range flags {
		set[f] = true
	}
	var res []string
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "" || !strings.HasPrefix(a, "-") {
			continue
		}
		name, val := a, ""
		if idx := strings.Index(a, "="); idx > 0 {
			name, val = a[:idx], a[idx+1:]
		}
		if !set[name] {
			continue
		}
		if val != "" {
			res = append(res, val)
			continue
		}
		if i+1 < len(args) {
			i++
			res = append(res, strings.TrimSpace(args[i]))
		}
	}
	return res
}

func resolveServicePath(raw string, p *ProcInstance, fallbackBase string) string {
	raw = strings.TrimSpace(unquote(raw))
	if raw == "" || strings.HasPrefix(raw, "-") || strings.Contains(raw, "://") {
		return ""
	}
	if resolved := resolveAgainstCwd(raw, p.Cwd); resolved != "" {
		return resolved
	}
	if fallbackBase != "" && fallbackBase != "?" {
		return filepath.Clean(filepath.Join(fallbackBase, raw))
	}
	return filepath.Clean(raw)
}

func addServicePathResource(svc *Service, p *ProcInstance, raw, kind string, packable bool, note, fallbackBase string) {
	resolved := resolveServicePath(raw, p, fallbackBase)
	if resolved == "" || resolved == "." {
		return
	}
	info, err := os.Stat(resolved)
	exists := err == nil
	isDir := exists && info.IsDir()
	pack := packable && exists
	if !exists {
		if note != "" {
			note += "；"
		}
		note += "路径不存在或无法访问"
	}
	svc.addResource(Resource{Path: resolved, Kind: kind, Note: note, Pack: pack, IsDir: isDir})
}

func analyzeRedis(svc *Service, p *ProcInstance) {
	var confFiles []string
	seen := map[string]bool{}
	addConf := func(f string) {
		if f == "" || seen[f] {
			return
		}
		seen[f] = true
		confFiles = append(confFiles, f)
	}
	for i := 0; i < len(p.Args); i++ {
		a := strings.TrimSpace(p.Args[i])
		if a == "" {
			continue
		}
		if a == "--config" || a == "-c" {
			if i+1 < len(p.Args) {
				i++
				if r := resolveServicePath(p.Args[i], p, ""); r != "" {
					addConf(r)
				}
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		if i == 0 {
			continue
		}
		ext := extOf(a)
		if ext == ".conf" || ext == ".cfg" {
			if r := resolveServicePath(a, p, ""); r != "" {
				addConf(r)
			}
		}
	}
	for _, v := range argFlagValues(p.Args, "--dir") {
		addServicePathResource(svc, p, v, "数据目录", false, "redis --dir", "")
	}
	for _, v := range argFlagValues(p.Args, "--logfile") {
		if v != "" && v != "/dev/null" && strings.ToLower(v) != "stdout" {
			addServicePathResource(svc, p, v, "日志", false, "redis --logfile", "")
		}
	}
	for _, v := range argFlagValues(p.Args, "--unixsocket") {
		addServicePathResource(svc, p, v, "本地路径关联", false, "redis --unixsocket", "")
	}

	var parseConf func(path string, depth int)
	parseConf = func(path string, depth int) {
		if depth > 5 {
			return
		}
		st, err := os.Stat(path)
		if err != nil || st.IsDir() {
			return
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return
		}
		svc.addResource(Resource{Path: path, Kind: "配置文件", Pack: true})
		confDir := filepath.Dir(path)
		for _, raw := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			key := strings.ToLower(fields[0])
			val := strings.TrimSpace(line[len(fields[0]):])
			val = unquote(stripInlineHashComment(val))
			if val == "" {
				continue
			}
			switch key {
			case "include":
				inc := resolveServicePath(val, p, confDir)
				if inc != "" && fileExists(inc) {
					addConf(inc)
					parseConf(inc, depth+1)
				}
			case "dir":
				addServicePathResource(svc, p, val, "数据目录", false, "redis.conf: dir", confDir)
			case "logfile":
				if val != "/dev/null" && strings.ToLower(val) != "stdout" {
					addServicePathResource(svc, p, val, "日志", false, "redis.conf: logfile", confDir)
				}
			case "unixsocket":
				addServicePathResource(svc, p, val, "本地路径关联", false, "redis.conf: unixsocket", confDir)
			case "tls-cert-file", "tls-key-file", "tls-ca-cert-file", "tls-client-cert-file", "tls-client-key-file":
				addServicePathResource(svc, p, val, "证书/密钥", true, "redis.conf: "+key, confDir)
			}
		}
	}
	for _, f := range confFiles {
		parseConf(f, 0)
	}
}

func analyzeMySQL(svc *Service, p *ProcInstance) {
	var confFiles []string
	seen := map[string]bool{}
	addConf := func(f string) {
		if f == "" || seen[f] {
			return
		}
		seen[f] = true
		confFiles = append(confFiles, f)
	}
	for _, v := range argFlagValues(p.Args, "--defaults-file", "--defaults-extra-file") {
		if r := resolveServicePath(v, p, ""); r != "" {
			addConf(r)
		}
	}
	for _, cand := range []string{
		"/etc/my.cnf",
		"/etc/mysql/my.cnf",
		"/etc/mysql/mysql.conf.d/mysqld.cnf",
		"/etc/mysql/mariadb.conf.d/50-server.cnf",
	} {
		if fileExists(cand) {
			addConf(cand)
		}
	}

	for _, f := range confFiles {
		st, err := os.Stat(f)
		if err != nil || st.IsDir() {
			svc.addResource(Resource{Path: f, Kind: "配置文件", Note: "路径不存在或无法访问", Pack: false})
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		svc.addResource(Resource{Path: f, Kind: "配置文件", Pack: true, Note: "mysqld 配置"})
		ini := parseIni(string(b))
		for _, item := range []struct {
			keys []string
			kind string
			pack bool
		}{
			{[]string{"datadir"}, "数据目录", false},
			{[]string{"log-error"}, "日志", false},
			{[]string{"socket", "pid-file"}, "本地路径关联", false},
			{[]string{"ssl-ca", "ssl-cert", "ssl-key"}, "证书/密钥", true},
		} {
			for _, k := range item.keys {
				if v := iniLookupAll(ini, k); v != "" {
					addServicePathResource(svc, p, v, item.kind, item.pack, f+": "+k, filepath.Dir(f))
				}
			}
		}
	}
	for _, v := range argFlagValues(p.Args, "--datadir") {
		addServicePathResource(svc, p, v, "数据目录", false, "mysqld --datadir", "")
	}
	for _, v := range argFlagValues(p.Args, "--log-error") {
		addServicePathResource(svc, p, v, "日志", false, "mysqld --log-error", "")
	}
	for _, v := range argFlagValues(p.Args, "--socket") {
		addServicePathResource(svc, p, v, "本地路径关联", false, "mysqld --socket", "")
	}
}

func iniLookupAll(f *iniFile, key string) string {
	lk := strings.ToLower(key)
	for _, kvs := range f.sections {
		for _, kv := range kvs {
			if strings.ToLower(kv[0]) == lk {
				return kv[1]
			}
		}
	}
	return ""
}

func analyzePostgres(svc *Service, p *ProcInstance) {
	var dataDir, configFile string
	args := p.Args
	for i := 1; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "" {
			continue
		}
		if a == "-D" && i+1 < len(args) {
			i++
			dataDir = strings.TrimSpace(args[i])
			continue
		}
		if strings.HasPrefix(a, "-D") && len(a) > 2 {
			dataDir = a[2:]
			continue
		}
		if strings.HasPrefix(a, "--config-file=") {
			configFile = strings.TrimPrefix(a, "--config-file=")
		}
		if a == "-c" && i+1 < len(args) {
			i++
			if strings.HasPrefix(strings.TrimSpace(args[i]), "config_file=") {
				configFile = strings.TrimPrefix(strings.TrimSpace(args[i]), "config_file=")
			}
		}
	}
	if dataDir != "" {
		addServicePathResource(svc, p, dataDir, "数据目录", false, "postgres -D 数据目录", "")
		resolved := resolveServicePath(dataDir, p, "")
		if resolved != "" && dirExists(resolved) {
			for _, name := range []string{"postgresql.conf", "pg_hba.conf", "pg_ident.conf"} {
				fp := filepath.Join(resolved, name)
				if fileExists(fp) {
					svc.addResource(Resource{Path: fp, Kind: "配置文件", Pack: true, Note: "postgres 配置"})
				}
			}
		}
	}
	if configFile != "" {
		addServicePathResource(svc, p, configFile, "配置文件", true, "postgres --config-file", "")
	}
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func analyzeMongo(svc *Service, p *ProcInstance) {
	for _, v := range argFlagValues(p.Args, "--dbpath") {
		addServicePathResource(svc, p, v, "数据目录", false, "mongod --dbpath", "")
	}
	for _, v := range argFlagValues(p.Args, "--logpath") {
		addServicePathResource(svc, p, v, "日志", false, "mongod --logpath", "")
	}
	for _, v := range argFlagValues(p.Args, "--keyFile", "--keyfile") {
		addServicePathResource(svc, p, v, "证书/密钥", true, "mongod --keyFile", "")
	}
	for _, v := range argFlagValues(p.Args, "--pidfilepath") {
		addServicePathResource(svc, p, v, "本地路径关联", false, "mongod --pidfilepath", "")
	}
}
