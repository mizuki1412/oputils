package mod_sys_scan

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type kvPair struct {
	Key   string
	Value string
}

type configPath struct {
	Path   string
	Key    string
	Source string
}

type configFindings struct {
	Endpoints []Endpoint
	Paths     []configPath
}

var (
	jdbcRe      = regexp.MustCompile(`(?i)\bjdbc:[a-z0-9+_.-]+:[^\s"'<>]+`)
	urlSchemeRe = regexp.MustCompile(`\b([a-zA-Z][a-zA-Z0-9+.-]{1,15})://([^\s"'<>]+)`)
	winDriveRe  = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	hostnameRe  = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?(\.[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?)*$`)
	segmentESRe = regexp.MustCompile(`(^|[._-])es([._-]|$)`)
	segmentDMRe = regexp.MustCompile(`(^|[._-])dm([._-]|$)`)
	segmentZKRe = regexp.MustCompile(`(^|[._-])zk([._-]|$)`)
	segmentDBRe = regexp.MustCompile(`(^|[._-])db([._-]|$)`)
)

var jdbcDefaultPorts = map[string]string{
	"mysql": "3306", "mariadb": "3306", "postgresql": "5432", "oracle": "1521",
	"sqlserver": "1433", "mssql": "1433", "dm": "5236", "kingbase8": "54321",
	"kingbase": "54321", "clickhouse": "8123", "hive2": "10000", "db2": "50000",
	"informix": "9088", "sap": "30015", "oscar": "2003", "gbase": "5258",
	"highgo": "5866", "phoenix": "8765",
}

type schemeInfo struct {
	Kind        string
	Name        string
	DefaultPort string
}

var endpointSchemes = map[string]schemeInfo{
	"http":        {"第三方对接", "HTTP", "80"},
	"https":       {"第三方对接", "HTTPS", "443"},
	"ws":          {"第三方对接", "WebSocket", "80"},
	"wss":         {"第三方对接", "WebSocket", "443"},
	"redis":       {"中间件", "redis", "6379"},
	"rediss":      {"中间件", "redis", "6379"},
	"mongodb":     {"数据库", "mongodb", "27017"},
	"mongodb+srv": {"数据库", "mongodb", ""},
	"amqp":        {"中间件", "rabbitmq", "5672"},
	"amqps":       {"中间件", "rabbitmq", "5671"},
	"kafka":       {"中间件", "kafka", "9092"},
	"tcp":         {"第三方对接", "TCP", ""},
	"ldap":        {"第三方对接", "LDAP", "389"},
	"ldaps":       {"第三方对接", "LDAP", "636"},
	"ftp":         {"第三方对接", "FTP", "21"},
	"sftp":        {"第三方对接", "SFTP", "22"},
	"smtp":        {"第三方对接", "SMTP", "25"},
	"smtps":       {"第三方对接", "SMTP", "465"},
	"mqtt":        {"第三方对接", "MQTT", "1883"},
	"mqtts":       {"第三方对接", "MQTT", "8883"},
	"nats":        {"第三方对接", "NATS", "4222"},
	"zookeeper":   {"中间件", "zookeeper", "2181"},
	"nacos":       {"中间件", "nacos", "8848"},
}

func extractConfig(content, source, fileName string) configFindings {
	content = strings.TrimPrefix(content, "\ufeff")
	ext := extOf(fileName)
	if ext == ".xml" {
		return configFindings{Endpoints: extractRawEndpoints(content, source)}
	}
	var kvs []kvPair
	switch ext {
	case ".yml", ".yaml":
		kvs = parseYAML(content)
	case ".json":
		kvs = parseJSONConfig(content)
	default:
		kvs = parseKVConfig(content, ext)
	}
	return findingsFromKV(kvs, source)
}

func extractRawEndpoints(content, source string) []Endpoint {
	var res []Endpoint
	cleaned := content
	if strings.Contains(strings.ToLower(content), "jdbc:") {
		for _, m := range jdbcRe.FindAllString(content, -1) {
			res = append(res, parseJDBCURL(m, "", source)...)
		}
		// 去掉 jdbc url 后再扫普通 URL，避免把 jdbc:mysql:// 里的 mysql:// 当成普通 URL
		cleaned = jdbcRe.ReplaceAllString(content, " ")
	}
	for _, m := range urlSchemeRe.FindAllStringSubmatch(cleaned, -1) {
		if ep := parseURLMatch(m[1], m[2], "", source); ep != nil {
			res = append(res, *ep)
		}
	}
	return res
}

func sourceWithKey(source, key string) string {
	if key == "" {
		return source
	}
	return source + " [" + key + "]"
}

func findingsFromKV(kvs []kvPair, source string) configFindings {
	var out configFindings
	lowerMap := map[string]string{}
	for _, kv := range kvs {
		lowerMap[strings.ToLower(kv.Key)] = kv.Value
	}
	for _, kv := range kvs {
		key := strings.TrimSpace(kv.Key)
		val := strings.TrimSpace(kv.Value)
		if val == "" {
			continue
		}
		src := sourceWithKey(source, key)
		lowerKey := strings.ToLower(key)

		hasJDBC := strings.Contains(strings.ToLower(val), "jdbc:")
		if hasJDBC {
			for _, m := range jdbcRe.FindAllString(val, -1) {
				out.Endpoints = append(out.Endpoints, parseJDBCURL(m, key, source)...)
			}
		}
		if !hasJDBC {
			for _, m := range urlSchemeRe.FindAllStringSubmatch(val, -1) {
				if ep := parseURLMatch(m[1], m[2], key, source); ep != nil {
					out.Endpoints = append(out.Endpoints, *ep)
				}
			}
		}

		if !strings.Contains(val, "://") && keyHintsNetwork(lowerKey) {
			if pairs := parseHostPortList(val); len(pairs) > 0 {
				kind, name := classifyKeyEndpoint(lowerKey)
				for _, p := range pairs {
					out.Endpoints = append(out.Endpoints, Endpoint{
						Kind:    kind,
						Name:    name,
						Host:    strings.ToLower(p.host),
						Port:    p.port,
						Detail:  "配置项: " + key,
						Sources: []string{src},
					})
				}
			}
		}

		if isHostKey(lowerKey) && validHost(val) {
			base := ""
			if lowerKey == "host" {
				base = ""
			} else if strings.HasSuffix(lowerKey, ".host") {
				base = strings.TrimSuffix(lowerKey, ".host")
			} else if strings.HasSuffix(lowerKey, ".hostname") {
				base = strings.TrimSuffix(lowerKey, ".hostname")
			}
			portKey := "port"
			if base != "" {
				portKey = base + ".port"
			}
			port := ""
			if pv, ok := lowerMap[portKey]; ok && isAllDigits(strings.TrimSpace(pv)) {
				port = strings.TrimSpace(pv)
			}
			if port == "" {
				port = defaultPortForKey(lowerKey)
			}
			if port != "" {
				kind, name := classifyKeyEndpoint(lowerKey)
				out.Endpoints = append(out.Endpoints, Endpoint{
					Kind:    kind,
					Name:    name,
					Host:    strings.ToLower(val),
					Port:    port,
					Detail:  "配置项: " + key,
					Sources: []string{src},
				})
			}
		}

		if ps := extractPathsFromKV(key, val, source); len(ps) > 0 {
			out.Paths = append(out.Paths, ps...)
		}
	}
	return out
}

func isHostKey(lowerKey string) bool {
	return lowerKey == "host" || lowerKey == "hostname" ||
		strings.HasSuffix(lowerKey, ".host") || strings.HasSuffix(lowerKey, ".hostname")
}

func keyHintsNetwork(lowerKey string) bool {
	for _, t := range []string{
		"host", "hostname", "addr", "address", "url", "uri", "endpoint", "servers", "server",
		"broker", "bootstrap", "nodes", "connect", "dsn", "jdbc", "redis", "mongo", "mysql",
		"postgres", "pgsql", "oracle", "sqlserver", "mssql", "kafka", "zookeeper", "rabbit",
		"amqp", "nacos", "eureka", "etcd", "memcached", "elasticsearch", "clickhouse",
		"kingbase", "datasource", "database",
	} {
		if strings.Contains(lowerKey, t) {
			return true
		}
	}
	if segmentZKRe.MatchString(lowerKey) || segmentDBRe.MatchString(lowerKey) {
		return true
	}
	return false
}

func classifyKeyEndpoint(lowerKey string) (kind, name string) {
	switch {
	case strings.Contains(lowerKey, "mysql") || strings.Contains(lowerKey, "mariadb"):
		return "数据库", "mysql"
	case strings.Contains(lowerKey, "postgres") || strings.Contains(lowerKey, "pgsql"):
		return "数据库", "postgresql"
	case strings.Contains(lowerKey, "oracle"):
		return "数据库", "oracle"
	case strings.Contains(lowerKey, "sqlserver") || strings.Contains(lowerKey, "mssql"):
		return "数据库", "sqlserver"
	case strings.Contains(lowerKey, "clickhouse"):
		return "数据库", "clickhouse"
	case strings.Contains(lowerKey, "kingbase"):
		return "数据库", "kingbase"
	case segmentDMRe.MatchString(lowerKey):
		return "数据库", "dm"
	case strings.Contains(lowerKey, "mongo"):
		return "数据库", "mongodb"
	case strings.Contains(lowerKey, "redis"):
		return "中间件", "redis"
	case strings.Contains(lowerKey, "kafka") || strings.Contains(lowerKey, "bootstrap"):
		return "中间件", "kafka"
	case strings.Contains(lowerKey, "zookeeper") || segmentZKRe.MatchString(lowerKey):
		return "中间件", "zookeeper"
	case strings.Contains(lowerKey, "rabbit") || strings.Contains(lowerKey, "amqp"):
		return "中间件", "rabbitmq"
	case strings.Contains(lowerKey, "elasticsearch") || segmentESRe.MatchString(lowerKey):
		return "中间件", "elasticsearch"
	case strings.Contains(lowerKey, "nacos"):
		return "中间件", "nacos"
	case strings.Contains(lowerKey, "eureka"):
		return "中间件", "eureka"
	case strings.Contains(lowerKey, "etcd"):
		return "中间件", "etcd"
	case strings.Contains(lowerKey, "memcached"):
		return "中间件", "memcached"
	case strings.Contains(lowerKey, "datasource") || strings.Contains(lowerKey, "jdbc"):
		return "数据库", "database"
	}
	return "第三方对接", "TCP"
}

func defaultPortForKey(lowerKey string) string {
	_, name := classifyKeyEndpoint(lowerKey)
	switch name {
	case "mysql", "mariadb":
		return "3306"
	case "postgresql":
		return "5432"
	case "oracle":
		return "1521"
	case "sqlserver":
		return "1433"
	case "clickhouse":
		return "8123"
	case "kingbase":
		return "54321"
	case "dm":
		return "5236"
	case "mongodb":
		return "27017"
	case "redis":
		return "6379"
	case "kafka":
		return "9092"
	case "zookeeper":
		return "2181"
	case "rabbitmq":
		return "5672"
	case "elasticsearch":
		return "9200"
	case "nacos":
		return "8848"
	case "eureka":
		return "8761"
	case "etcd":
		return "2379"
	case "memcached":
		return "11211"
	}
	return ""
}

type hostPortPair struct {
	host string
	port string
}

// parseHostPortList 解析 "host:port,host:port" 形式的值，要求每一项都带合法端口
func parseHostPortList(val string) []hostPortPair {
	val = strings.TrimSpace(val)
	if val == "" || strings.ContainsAny(val, " \t\n") {
		return nil
	}
	parts := strings.Split(val, ",")
	if len(parts) == 0 || len(parts) > 20 {
		return nil
	}
	var res []hostPortPair
	for _, part := range parts {
		p := strings.TrimSpace(part)
		if i := strings.Index(p, "/"); i > 0 { // zookeeper chroot 等后缀
			p = p[:i]
		}
		host, port, ok := parseHostPortStrict(p)
		if !ok {
			return nil
		}
		res = append(res, hostPortPair{host: host, port: port})
	}
	return res
}

func parseHostPortStrict(s string) (string, string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", "", false
	}
	var host, port string
	if strings.HasPrefix(s, "[") {
		end := strings.Index(s, "]")
		if end < 0 {
			return "", "", false
		}
		host = s[1:end]
		rest := s[end+1:]
		if !strings.HasPrefix(rest, ":") {
			return "", "", false
		}
		port = rest[1:]
	} else {
		i := strings.LastIndex(s, ":")
		if i <= 0 {
			return "", "", false
		}
		host, port = s[:i], s[i+1:]
		if strings.Contains(host, ":") {
			return "", "", false
		}
	}
	if !isValidPort(port) || !validHost(host) {
		return "", "", false
	}
	return host, port, true
}

func parseHostPortWithDefault(s, defaultPort string) (string, string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", "", false
	}
	if strings.HasPrefix(s, "[") {
		end := strings.Index(s, "]")
		if end < 0 {
			return "", "", false
		}
		host := s[1:end]
		rest := s[end+1:]
		port := defaultPort
		if strings.HasPrefix(rest, ":") {
			port = rest[1:]
		}
		if !validHost(host) || (port != "" && !isValidPort(port)) {
			return "", "", false
		}
		return host, port, true
	}
	if i := strings.LastIndex(s, ":"); i > 0 && strings.Count(s, ":") == 1 {
		host, port := s[:i], s[i+1:]
		if !validHost(host) || !isValidPort(port) {
			return "", "", false
		}
		return host, port, true
	}
	if !validHost(s) {
		return "", "", false
	}
	return s, defaultPort, true
}

func isValidPort(p string) bool {
	if !isAllDigits(p) {
		return false
	}
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

func validHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" || len(host) > 253 {
		return false
	}
	if strings.ContainsAny(host, " \t\r\n$%{}*;,\"'/\\") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsUnspecified()
	}
	if strings.Trim(host, "0123456789.") == "" {
		// 全数字和点但不是合法 IP
		return false
	}
	return hostnameRe.MatchString(host)
}

func isNoiseHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return true
	}
	for _, bad := range []string{
		"w3.org", "xmlsoap.org", "xml.org", "java.sun.com", "maven.apache.org",
		"springframework.org", "mybatis.org", "hibernate.org",
	} {
		if h == bad || strings.HasSuffix(h, "."+bad) {
			return true
		}
	}
	return false
}

func trimURLTail(s string) string {
	s = strings.TrimRight(s, ".,;)]}>\"'")
	s = strings.TrimRight(s, "，。；：）】》")
	return s
}

func parseURLMatch(rawScheme, rest, key, source string) *Endpoint {
	scheme := strings.ToLower(rawScheme)
	info, ok := endpointSchemes[scheme]
	if !ok {
		return nil
	}
	rest = trimURLTail(rest)
	if rest == "" {
		return nil
	}
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		rest = rest[:i]
	}
	authority := rest
	pathPart := ""
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		authority = rest[:i]
		pathPart = rest[i:]
	}
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		authority = authority[at+1:]
	}
	if authority == "" {
		return nil
	}
	host, port := "", info.DefaultPort
	if strings.HasPrefix(authority, "[") {
		if end := strings.Index(authority, "]"); end > 0 {
			host = authority[1:end]
			remain := authority[end+1:]
			if strings.HasPrefix(remain, ":") {
				port = remain[1:]
			}
		} else {
			return nil
		}
	} else if strings.Count(authority, ":") == 1 {
		i := strings.LastIndex(authority, ":")
		host, port = authority[:i], authority[i+1:]
	} else if strings.Count(authority, ":") > 1 {
		// 不带方括号的 IPv6
		host = authority
	} else {
		host = authority
	}
	if host == "" || (port != "" && !isValidPort(port)) || !validHost(host) || isNoiseHost(host) {
		return nil
	}
	if i := strings.IndexByte(pathPart, '?'); i >= 0 {
		pathPart = pathPart[:i]
	}
	detail := truncateRunes(strings.TrimSpace(pathPart), 120)
	return &Endpoint{
		Kind:    info.Kind,
		Name:    info.Name,
		Host:    strings.ToLower(host),
		Port:    port,
		Detail:  detail,
		Sources: []string{sourceWithKey(source, key)},
	}
}

func parseJDBCURL(raw, key, source string) []Endpoint {
	raw = trimURLTail(strings.TrimSpace(raw))
	low := strings.ToLower(raw)
	if !strings.HasPrefix(low, "jdbc:") {
		return nil
	}
	rest := raw[5:]
	idx := strings.Index(rest, ":")
	if idx <= 0 {
		return nil
	}
	scheme := strings.ToLower(rest[:idx])
	body := rest[idx+1:]
	if scheme == "sqlite" || scheme == "h2" || scheme == "derby" || strings.HasPrefix(scheme, "sqlite") {
		return nil
	}
	defaultPort := jdbcDefaultPorts[scheme]
	if scheme == "oracle" {
		b := body
		if strings.HasPrefix(strings.ToLower(b), "thin:") {
			b = b[5:]
		}
		if strings.HasPrefix(b, "@") {
			b = b[1:]
		}
		if b != "" && !strings.HasPrefix(b, "//") {
			// jdbc:oracle:thin:@host:1521:sid
			parts := strings.SplitN(b, ":", 3)
			if len(parts) >= 2 {
				host := parts[0]
				port := parts[1]
				detail := ""
				if len(parts) == 3 {
					detail = parts[2]
				}
				if validHost(host) && isValidPort(port) {
					return []Endpoint{{
						Kind: "数据库", Name: "oracle", Host: strings.ToLower(host), Port: port,
						Detail: truncateRunes(detail, 80), Sources: []string{sourceWithKey(source, key)},
					}}
				}
			}
			return nil
		}
		body = b
	}
	if !strings.HasPrefix(body, "//") {
		// 允许 mysql:loadbalance:// 这类子协议
		if i := strings.Index(body, "://"); i > 0 && i <= 24 {
			switch strings.ToLower(body[:i]) {
			case "loadbalance", "replication", "failover", "roundrobin", "aurora":
				body = body[i:]
			default:
				return nil
			}
		} else {
			return nil
		}
	}
	body = strings.TrimPrefix(body, "//")
	hostPart := body
	remainder := ""
	if i := strings.IndexAny(body, "/;?"); i >= 0 {
		hostPart = body[:i]
		remainder = body[i:]
	}
	dbName := ""
	if strings.HasPrefix(remainder, "/") {
		p := remainder[1:]
		if i := strings.IndexAny(p, "?;"); i >= 0 {
			p = p[:i]
		}
		dbName = p
	}
	if dbName == "" && remainder != "" {
		lowRem := strings.ToLower(remainder)
		for _, marker := range []string{"databasename=", "database="} {
			if i := strings.Index(lowRem, marker); i >= 0 {
				v := remainder[i+len(marker):]
				if j := strings.IndexAny(v, ";&"); j >= 0 {
					v = v[:j]
				}
				dbName = v
				break
			}
		}
	}
	dbName = truncateRunes(strings.TrimSpace(dbName), 80)
	var res []Endpoint
	for _, seg := range strings.Split(hostPart, ",") {
		host, port, ok := parseHostPortWithDefault(seg, defaultPort)
		if !ok || isNoiseHost(host) {
			continue
		}
		res = append(res, Endpoint{
			Kind: "数据库", Name: scheme, Host: strings.ToLower(host), Port: port,
			Detail: dbName, Sources: []string{sourceWithKey(source, key)},
		})
	}
	return res
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

func stripInlineHashComment(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' && i+1 < len(s) {
				i++
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '#' && i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i])
		}
	}
	return strings.TrimSpace(s)
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if s[0] == '"' && s[len(s)-1] == '"' {
			body := s[1 : len(s)-1]
			body = strings.ReplaceAll(body, `\"`, `"`)
			body = strings.ReplaceAll(body, `\\`, `\`)
			return body
		}
		if s[0] == '\'' && s[len(s)-1] == '\'' {
			return strings.ReplaceAll(s[1:len(s)-1], `''`, `'`)
		}
	}
	return s
}

func splitYamlKV(s string) (key, val string, ok bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == ':' && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t') {
			return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
		}
	}
	return "", "", false
}

func joinDot(parent, key string) string {
	if parent == "" {
		return key
	}
	if key == "" {
		return parent
	}
	return parent + "." + key
}

func parseYAML(content string) []kvPair {
	type lvl struct {
		indent int
		key    string
	}
	var kvs []kvPair
	var stack []lvl
	keysOf := func() string {
		parts := make([]string, 0, len(stack))
		for _, s := range stack {
			parts = append(parts, s.key)
		}
		return strings.Join(parts, ".")
	}
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimRight(strings.TrimSuffix(raw, "\r"), " \t")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed == "---" || trimmed == "..." {
			stack = nil
			continue
		}
		indent := 0
		for indent < len(line) && line[indent] == ' ' {
			indent++
		}
		if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
			item := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
			for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
				stack = stack[:len(stack)-1]
			}
			parent := keysOf()
			if item == "" {
				continue
			}
			if k, v, ok := splitYamlKV(item); ok {
				k = unquote(k)
				v = unquote(stripInlineHashComment(v))
				full := joinDot(parent, k)
				if v != "" {
					kvs = append(kvs, kvPair{Key: full, Value: v})
				} else {
					stack = append(stack, lvl{indent: indent + 2, key: k})
				}
			} else {
				v := unquote(stripInlineHashComment(item))
				if v != "" && parent != "" {
					kvs = append(kvs, kvPair{Key: parent, Value: v})
				}
			}
			continue
		}
		k, v, ok := splitYamlKV(trimmed)
		if !ok {
			continue
		}
		k = unquote(k)
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		full := joinDot(keysOf(), k)
		v = unquote(stripInlineHashComment(v))
		if v == "" {
			stack = append(stack, lvl{indent: indent, key: k})
			continue
		}
		kvs = append(kvs, kvPair{Key: full, Value: v})
	}
	return kvs
}

func endsWithOddBackslash(s string) bool {
	n := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

func parseKVConfig(content, ext string) []kvPair {
	rawLines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var logical []string
	for i := 0; i < len(rawLines); i++ {
		line := strings.TrimSuffix(rawLines[i], "\r")
		for endsWithOddBackslash(line) && i+1 < len(rawLines) {
			i++
			line = strings.TrimSuffix(line, "\\") + strings.TrimLeft(rawLines[i], " \t")
		}
		logical = append(logical, line)
	}
	var kvs []kvPair
	section := ""
	allowSpace := ext == ".conf" || ext == ".cnf" || ext == ".cfg"
	for _, raw := range logical {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		key, val, ok := splitKVLine(line, allowSpace)
		if !ok {
			continue
		}
		key = unquote(strings.TrimSpace(key))
		val = unquote(stripInlineHashComment(strings.TrimSpace(val)))
		if key == "" {
			continue
		}
		full := key
		if section != "" {
			full = section + "." + key
		}
		kvs = append(kvs, kvPair{Key: full, Value: val})
	}
	return kvs
}

func splitKVLine(line string, allowSpace bool) (key, val string, ok bool) {
	if allowSpace {
		// 支持 "key = value"、"key: value"、"key value" 三种形式，避免把 value 中的 : / = 当分隔符
		i := 0
		for i < len(line) && line[i] != '=' && line[i] != ':' && line[i] != ' ' && line[i] != '\t' {
			i++
		}
		if i == 0 {
			return "", "", false
		}
		key := line[:i]
		rest := line[i:]
		if len(rest) > 0 && (rest[0] == '=' || rest[0] == ':') {
			rest = rest[1:]
		} else {
			rest = strings.TrimLeft(rest, " \t")
			if strings.HasPrefix(rest, "=") || strings.HasPrefix(rest, ":") {
				rest = rest[1:]
			}
		}
		val := strings.TrimSpace(rest)
		if val == "" {
			return "", "", false
		}
		return key, val, true
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '\\' {
			i++
			continue
		}
		if c == '=' || c == ':' {
			return line[:i], strings.TrimSpace(line[i+1:]), true
		}
	}
	return "", "", false
}

func parseJSONConfig(content string) []kvPair {
	dec := json.NewDecoder(strings.NewReader(content))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil
	}
	var out []kvPair
	flattenJSON("", v, &out)
	return out
}

func flattenJSON(prefix string, v any, out *[]kvPair) {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			flattenJSON(joinDot(prefix, k), t[k], out)
		}
	case []any:
		for i, item := range t {
			flattenJSON(fmt.Sprintf("%s[%d]", prefix, i), item, out)
		}
	case string:
		if prefix != "" {
			*out = append(*out, kvPair{Key: prefix, Value: t})
		}
	case json.Number:
		if prefix != "" {
			*out = append(*out, kvPair{Key: prefix, Value: t.String()})
		}
	case bool:
		if prefix != "" {
			*out = append(*out, kvPair{Key: prefix, Value: strconv.FormatBool(t)})
		}
	}
}

func extractPathsFromKV(key, val, source string) []configPath {
	v := strings.TrimSpace(val)
	if v == "" || strings.ContainsAny(v, "\n\r") || len(v) > 512 {
		return nil
	}
	lowVal := strings.ToLower(v)
	if strings.HasPrefix(lowVal, "jdbc:sqlite:") {
		p := strings.TrimSpace(v[len("jdbc:sqlite:"):])
		if p != "" && p != ":memory:" {
			return []configPath{{Path: p, Key: key, Source: source}}
		}
		return nil
	}
	// 处理可选的 file:/optional: 前缀
	for {
		low := strings.ToLower(v)
		switch {
		case strings.HasPrefix(low, "optional:"):
			v = strings.TrimSpace(v[len("optional:"):])
			continue
		case strings.HasPrefix(low, "file://"):
			v = v[len("file://"):]
			continue
		case strings.HasPrefix(low, "file:"):
			v = v[len("file:"):]
			continue
		}
		break
	}
	if v == "" || strings.ContainsAny(v, "$%{}*?<>|") {
		return nil
	}
	isAbs := (strings.HasPrefix(v, "/") && !strings.HasPrefix(v, "//")) || winDriveRe.MatchString(v)
	if !isAbs || len(v) < 2 {
		return nil
	}
	clean := filepath.Clean(v)
	_, statErr := os.Stat(clean)
	exists := statErr == nil
	lowerKey := strings.ToLower(key)
	keyHint := false
	for _, t := range []string{"path", "dir", "location", "file", "log", "home", "root", "folder", "temp", "tmp", "upload", "storage", "basedir", "workdir", "document"} {
		if strings.Contains(lowerKey, t) {
			keyHint = true
			break
		}
	}
	if !exists {
		if !keyHint {
			return nil
		}
		// 未存在的路径需更像文件/目录路径，避免 /api 这类路由被当作本地路径
		if strings.Count(v, "/") < 2 && !winDriveRe.MatchString(v) && extOf(v) == "" {
			return nil
		}
	}
	return []configPath{{Path: clean, Key: key, Source: source}}
}
