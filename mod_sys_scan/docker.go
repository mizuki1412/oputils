package mod_sys_scan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"oputils/common/fileutil"
)

type dockerInspectJSON struct {
	ID      string `json:"Id"`
	Name    string `json:"Name"`
	Created string `json:"Created"`
	Path    string `json:"Path"`
	Args    []string
	State   struct {
		Status    string `json:"Status"`
		Running   bool   `json:"Running"`
		Pid       int    `json:"Pid"`
		StartedAt string `json:"StartedAt"`
	} `json:"State"`
	Image  string `json:"Image"`
	Config struct {
		Hostname   string            `json:"Hostname"`
		User       string            `json:"User"`
		Env        []string          `json:"Env"`
		Cmd        []string          `json:"Cmd"`
		Entrypoint []string          `json:"Entrypoint"`
		WorkingDir string            `json:"WorkingDir"`
		Image      string            `json:"Image"`
		Labels     map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		RestartPolicy struct {
			Name              string `json:"Name"`
			MaximumRetryCount int    `json:"MaximumRetryCount"`
		} `json:"RestartPolicy"`
		NetworkMode string `json:"NetworkMode"`
		Privileged  bool   `json:"Privileged"`
	} `json:"HostConfig"`
	Mounts []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
	NetworkSettings struct {
		Ports map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"Ports"`
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
			Gateway   string `json:"Gateway"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

// parseDockerInspectOutput 解析 `docker inspect <ids>` 的 JSON 输出
func parseDockerInspectOutput(data []byte) ([]*DockerContainer, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, nil
	}
	var raws []dockerInspectJSON
	if err := json.Unmarshal(data, &raws); err != nil {
		return nil, err
	}
	var res []*DockerContainer
	for i := range raws {
		if c := buildDockerContainer(&raws[i]); c != nil {
			res = append(res, c)
		}
	}
	sort.SliceStable(res, func(i, j int) bool {
		return strings.ToLower(res[i].Name) < strings.ToLower(res[j].Name)
	})
	return res, nil
}

func buildDockerContainer(in *dockerInspectJSON) *DockerContainer {
	if in == nil || (in.ID == "" && in.Name == "") {
		return nil
	}
	c := &DockerContainer{
		ID:            strings.TrimSpace(in.ID),
		Name:          strings.TrimPrefix(strings.TrimSpace(in.Name), "/"),
		Image:         strings.TrimSpace(in.Config.Image),
		Status:        strings.TrimSpace(in.State.Status),
		NetworkMode:   strings.TrimSpace(in.HostConfig.NetworkMode),
		Privileged:    in.HostConfig.Privileged,
		User:          strings.TrimSpace(in.Config.User),
		WorkingDir:    strings.TrimSpace(in.Config.WorkingDir),
		Entrypoint:    joinShellArgs(in.Config.Entrypoint),
		Cmd:           joinShellArgs(in.Config.Cmd),
		RestartPolicy: strings.TrimSpace(in.HostConfig.RestartPolicy.Name),
	}
	if c.Image == "" {
		c.Image = shortDockerImage(in.Image)
	}
	if c.Name == "" {
		c.Name = shortContainerID(c.ID)
	}
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(in.Created)); err == nil {
		c.Created = t.Local().Format("2006-01-02 15:04:05")
	} else {
		c.Created = strings.TrimSpace(in.Created)
	}
	if c.RestartPolicy == "" {
		c.RestartPolicy = "no"
	}
	if c.RestartPolicy == "on-failure" && in.HostConfig.RestartPolicy.MaximumRetryCount > 0 {
		c.RestartPolicy = fmt.Sprintf("on-failure:%d", in.HostConfig.RestartPolicy.MaximumRetryCount)
	}
	if strings.TrimSpace(in.Path) != "" {
		c.Command = joinShellArgs(append([]string{in.Path}, in.Args...))
	} else if c.Entrypoint != "" || c.Cmd != "" {
		parts := append(append([]string{}, in.Config.Entrypoint...), in.Config.Cmd...)
		c.Command = joinShellArgs(parts)
	}

	// 端口映射
	portKeys := make([]string, 0, len(in.NetworkSettings.Ports))
	for k := range in.NetworkSettings.Ports {
		portKeys = append(portKeys, k)
	}
	sort.Slice(portKeys, func(i, j int) bool {
		pi, pj := containerPortNum(portKeys[i]), containerPortNum(portKeys[j])
		if pi != pj {
			return pi < pj
		}
		return portKeys[i] < portKeys[j]
	})
	for _, key := range portKeys {
		cport, proto := splitContainerPortKey(key)
		bindings := in.NetworkSettings.Ports[key]
		if len(bindings) == 0 {
			c.Ports = append(c.Ports, DockerPortMapping{ContainerPort: cport, Proto: proto})
			continue
		}
		for _, b := range bindings {
			c.Ports = append(c.Ports, DockerPortMapping{
				ContainerPort: cport,
				Proto:         proto,
				HostIP:        strings.TrimSpace(b.HostIP),
				HostPort:      strings.TrimSpace(b.HostPort),
			})
		}
	}

	// 容器网络
	netNames := make([]string, 0, len(in.NetworkSettings.Networks))
	for name := range in.NetworkSettings.Networks {
		netNames = append(netNames, name)
	}
	sort.Strings(netNames)
	for _, name := range netNames {
		n := in.NetworkSettings.Networks[name]
		c.Networks = append(c.Networks, DockerNetwork{
			Name:    name,
			IP:      strings.TrimSpace(n.IPAddress),
			Gateway: strings.TrimSpace(n.Gateway),
		})
	}

	// 环境变量：同名后者覆盖，展示时脱敏，原始值保留供端点提取
	envMap := map[string]string{}
	for _, e := range in.Config.Env {
		key, val, ok := strings.Cut(e, "=")
		if !ok || strings.TrimSpace(key) == "" {
			continue
		}
		envMap[strings.TrimSpace(key)] = val
	}
	envKeys := make([]string, 0, len(envMap))
	for k := range envMap {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	for _, k := range envKeys {
		raw := envMap[k]
		c.rawEnv = append(c.rawEnv, k+"="+raw)
		c.Env = append(c.Env, DockerEnv{
			Key:       k,
			Value:     maskEnvValue(k, raw),
			Sensitive: isSensitiveEnvKey(k),
		})
	}

	// Labels：compose 关键信息单独字段，其余过滤掉镜像元数据噪声
	for _, k := range sortedMapKeys(in.Config.Labels) {
		v := strings.TrimSpace(in.Config.Labels[k])
		switch k {
		case "com.docker.compose.project":
			c.ComposeProject = v
		case "com.docker.compose.service":
			c.ComposeService = v
		case "com.docker.compose.project.working_dir":
			c.ComposeWorkingDir = v
		case "com.docker.compose.project.config_files":
			for _, f := range strings.Split(v, ",") {
				if f = strings.TrimSpace(f); f != "" {
					c.ComposeFiles = append(c.ComposeFiles, f)
				}
			}
		default:
			if strings.HasPrefix(k, "com.docker.compose.") ||
				strings.HasPrefix(k, "org.opencontainers.image.") ||
				strings.HasPrefix(k, "org.label-schema.") {
				continue
			}
			c.Labels = append(c.Labels, DockerKV{Key: k, Value: v})
		}
	}

	// 挂载
	for _, m := range in.Mounts {
		c.Mounts = append(c.Mounts, DockerMount{
			Type:        strings.TrimSpace(m.Type),
			Name:        strings.TrimSpace(m.Name),
			Source:      strings.TrimSpace(m.Source),
			Destination: strings.TrimSpace(m.Destination),
			RW:          m.RW,
		})
	}
	sort.SliceStable(c.Mounts, func(i, j int) bool {
		if c.Mounts[i].Destination != c.Mounts[j].Destination {
			return c.Mounts[i].Destination < c.Mounts[j].Destination
		}
		return c.Mounts[i].Source < c.Mounts[j].Source
	})
	return c
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func joinShellArgs(parts []string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		if strings.ContainsAny(p, " \t\"'") {
			out = append(out, strconv.Quote(p))
		} else {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

func splitContainerPortKey(key string) (port, proto string) {
	if i := strings.LastIndex(key, "/"); i > 0 {
		return key[:i], strings.ToLower(key[i+1:])
	}
	return key, ""
}

func containerPortNum(key string) int {
	p, _ := splitContainerPortKey(key)
	n, _ := strconv.Atoi(p)
	return n
}

func shortContainerID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func shortDockerImage(img string) string {
	img = strings.TrimSpace(img)
	if strings.HasPrefix(img, "sha256:") && len(img) > 19 {
		return img[:19]
	}
	return img
}

func isSensitiveEnvKey(key string) bool {
	if isSensitiveKey(key) {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(key))
	for _, t := range []string{"pass", "pwd", "secret", "token", "key", "credential", "auth", "private", "cert"} {
		if strings.Contains(low, t) {
			return true
		}
	}
	return false
}

func maskEnvValue(key, val string) string {
	if isSensitiveEnvKey(key) || strings.Contains(val, "PRIVATE KEY") {
		return "***"
	}
	return sanitizeNoteValue(val)
}

func normalizeEnvKey(key string) string {
	k := strings.ToLower(strings.TrimSpace(key))
	k = strings.ReplaceAll(k, "_", ".")
	for strings.Contains(k, "..") {
		k = strings.ReplaceAll(k, "..", ".")
	}
	return strings.Trim(k, ".")
}

// analyzeDockerContainer 从容器环境变量提取外部依赖端点，并整理 compose 配置、挂载路径等打包资源
func analyzeDockerContainer(c *DockerContainer) {
	an := &Analysis{Kind: "docker"}
	c.Analysis = an

	// 1. 环境变量按 properties 格式解析端点（KEY 转小写点分后复用配置解析逻辑）
	if len(c.rawEnv) > 0 {
		var sb strings.Builder
		for _, line := range c.rawEnv {
			key, val, ok := strings.Cut(line, "=")
			if !ok || strings.TrimSpace(key) == "" || strings.TrimSpace(val) == "" {
				continue
			}
			normKey := normalizeEnvKey(key)
			if normKey == "" {
				continue
			}
			val = strings.ReplaceAll(strings.ReplaceAll(val, "\r", " "), "\n", " ")
			sb.WriteString(normKey)
			sb.WriteString("=")
			sb.WriteString(val)
			sb.WriteString("\n")
		}
		findings := extractConfig(sb.String(), "docker:"+c.Name+" env", "container.properties")
		for _, ep := range findings.Endpoints {
			an.addEndpoint(ep)
		}
	}

	// 2. compose 配置与服务文件
	for _, raw := range c.ComposeFiles {
		path := strings.TrimSpace(raw)
		if path == "" {
			continue
		}
		if !filepath.IsAbs(path) && c.ComposeWorkingDir != "" {
			path = filepath.Join(c.ComposeWorkingDir, path)
		}
		note := "com.docker.compose.project.config_files"
		if fileutil.IsFile(path) {
			c.addResource(Resource{Path: path, Kind: "Docker Compose 配置", Pack: true, Note: note})
		} else {
			c.addResource(Resource{Path: path, Kind: "Docker Compose 配置", Pack: false, Note: note + "；路径不存在或无法访问"})
		}
	}
	if c.ComposeWorkingDir != "" {
		envFile := filepath.Join(c.ComposeWorkingDir, ".env")
		if fileutil.IsFile(envFile) {
			c.addResource(Resource{Path: envFile, Kind: "Docker 环境文件", Pack: true, Note: "Compose 项目 .env"})
		}
		if fileutil.IsDir(c.ComposeWorkingDir) {
			c.addResource(Resource{Path: c.ComposeWorkingDir, Kind: "Compose 工作目录", Pack: false, IsDir: true, Note: "compose 项目目录，按需备份"})
		}
	}

	// 3. bind 挂载与命名卷
	for _, m := range c.Mounts {
		switch strings.ToLower(m.Type) {
		case "bind":
			addDockerBindResource(c, m)
		case "volume":
			src := strings.TrimSpace(m.Source)
			if src == "" {
				continue
			}
			note := fmt.Sprintf("卷名 %s；容器内: %s", orDash(m.Name), orDash(m.Destination))
			if !m.RW {
				note += "；只读"
			}
			exists := fileutil.IsDir(src) || fileutil.IsFile(src)
			if !exists {
				note += "；路径不存在或无法访问"
			}
			c.addResource(Resource{
				Path:  src,
				Kind:  "Docker 数据卷",
				Note:  note,
				Pack:  false,
				IsDir: fileutil.IsDir(src),
			})
		}
	}

	an.Notes = append(an.Notes, fmt.Sprintf("配置来源: docker inspect %s（%s）", shortContainerID(c.ID), orDash(c.Image)))
	sortResources(c.Resources)
	sortEndpoints(an.Endpoints)
}

func isContainerRuntimeBindPath(p string) bool {
	s := strings.ToLower(filepath.ToSlash(filepath.Clean(p)))
	switch s {
	case "/etc/localtime", "/etc/timezone", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf", "/etc/mtab",
		"/var/run/docker.sock", "/run/docker.sock":
		return true
	}
	for _, pre := range []string{"/dev/", "/proc/", "/sys/"} {
		if strings.HasPrefix(s, pre) {
			return true
		}
	}
	return false
}

func addDockerBindResource(c *DockerContainer, m DockerMount) {
	src := strings.TrimSpace(m.Source)
	if src == "" || isContainerRuntimeBindPath(src) {
		return
	}
	note := "容器内: " + orDash(m.Destination)
	if !m.RW {
		note += "；只读"
	}
	info, err := os.Stat(src)
	if err != nil {
		c.addResource(Resource{Path: src, Kind: "Docker 挂载", Note: note + "；宿主机路径不存在或无法访问", Pack: false})
		return
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		c.addResource(Resource{Path: src, Kind: "Docker 挂载", Note: note + "；特殊文件（socket/设备等），不打包", Pack: false})
		return
	}
	lowSrc := strings.ToLower(filepath.ToSlash(src))
	lowDest := strings.ToLower(filepath.ToSlash(m.Destination))
	kind := "Docker 挂载"
	pack := true
	isDir := info.IsDir()
	switch {
	case isLikelyLogPath(lowSrc, lowDest):
		kind = "日志"
		pack = false
		note += "；日志目录/文件"
	case isLikelyDataPath(lowSrc, lowDest):
		kind = "数据目录"
		pack = false
		note += "；数据目录，按需备份"
	case isDir && !dockerBindLooksPackableDir(lowSrc, lowDest):
		// 目录只对识别为配置/静态资源/应用代码的挂载默认打包，避免把 FTP 根目录、用户数据等超大目录打进归档
		kind = "Docker 挂载目录"
		pack = false
		note += "；目录默认不打包（确认需要备份时可在报告中保留该行后用 --pack-from 打包）"
	case isDir:
		note += "；配置/静态资源/应用目录"
	default:
		note += "；挂载文件"
	}
	c.addResource(Resource{Path: src, Kind: kind, Note: note, Pack: pack, IsDir: isDir})
}

// dockerBindLooksPackableDir 判断 bind 挂载目录是否像配置、静态资源或应用代码目录
func dockerBindLooksPackableDir(src, dest string) bool {
	if strings.HasPrefix(dest, "/etc/") || dest == "/etc" {
		return true
	}
	if strings.Contains(src, "/var/www/") || strings.Contains(dest, "/var/www/") {
		return true
	}
	segNames := []string{"conf", "config", "conf.d", "nginx", "html", "static", "www", "web", "app"}
	for _, p := range []string{src, dest} {
		if hasPathSegment(p, segNames...) {
			return true
		}
		base := pathBase(p)
		for _, kw := range []string{"conf", "config", "nginx", "html", "static", "web", "app"} {
			if strings.Contains(base, kw) {
				return true
			}
		}
	}
	return false
}

func hasPathSegment(p string, names ...string) bool {
	for _, seg := range strings.Split(p, "/") {
		for _, name := range names {
			if seg == name {
				return true
			}
		}
	}
	return false
}

func isLikelyLogPath(src, dest string) bool {
	if strings.HasSuffix(src, ".log") || strings.HasSuffix(dest, ".log") {
		return true
	}
	return hasPathSegment(src, "log", "logs") || hasPathSegment(dest, "log", "logs")
}

func isLikelyDataPath(src, dest string) bool {
	dataNames := []string{
		"data", "db", "database", "mysql", "postgres", "postgresql", "pgdata", "redis",
		"mongo", "mongodb", "minio", "storage", "uploads", "upload", "cache", "elasticsearch",
	}
	if hasPathSegment(src, dataNames...) || hasPathSegment(dest, dataNames...) {
		return true
	}
	return strings.Contains(src, "/var/lib/") || strings.Contains(dest, "/var/lib/")
}
