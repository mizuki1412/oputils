package mod_sys_scan

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"oputils/common/fileutil"
)

func TestDockerInspectParseAnalyzeAndPack(t *testing.T) {
	dir := t.TempDir()
	bindApp := filepath.Join(dir, "app")
	logDir := filepath.Join(dir, "logs")
	dataDir := filepath.Join(dir, "data")
	ftpDir := filepath.Join(dir, "ftp")
	volumeSrc := filepath.Join(dir, "volume_data")
	composeFile := filepath.Join(dir, "docker-compose.yml")
	envFile := filepath.Join(dir, ".env")
	writeTestFile(t, filepath.Join(bindApp, "app.yml"), "server:\n  port: 8080\n")
	writeTestFile(t, filepath.Join(logDir, "app.log"), "log")
	writeTestFile(t, filepath.Join(dataDir, "db.bin"), "data")
	writeTestFile(t, filepath.Join(ftpDir, "file.bin"), "ftp")
	writeTestFile(t, filepath.Join(volumeSrc, "pg.bin"), "pg")
	writeTestFile(t, composeFile, "services:\n  web:\n    image: nginx:1.25\n")
	writeTestFile(t, envFile, "TAG=1.25\n")

	payload := []map[string]any{
		{
			"Id":      "abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890",
			"Name":    "/web",
			"Created": "2026-01-02T03:04:05.000000000Z",
			"Path":    "nginx",
			"Args":    []string{"-g", "daemon off;"},
			"State": map[string]any{
				"Status": "running", "Running": true, "Pid": 1234,
			},
			"Config": map[string]any{
				"Image":      "nginx:1.25",
				"User":       "",
				"WorkingDir": "/etc/nginx",
				"Entrypoint": []string{"/docker-entrypoint.sh"},
				"Cmd":        []string{"nginx", "-g", "daemon off;"},
				"Env": []string{
					"SPRING_DATASOURCE_URL=jdbc:mysql://10.0.0.5:3306/appdb?useSSL=false",
					"SPRING_REDIS_HOST=10.0.0.6",
					"SPRING_REDIS_PORT=6379",
					"API_URL=https://api.example.com:8443/hook?token=abc",
					"POSTGRES_PASSWORD=supersecret",
					"FTP_PASS=ftpsecret",
					"LANG=C.UTF-8",
				},
				"Labels": map[string]string{
					"com.docker.compose.project":              "demo",
					"com.docker.compose.service":              "web",
					"com.docker.compose.project.working_dir":  dir,
					"com.docker.compose.project.config_files": composeFile,
					"traefik.enable":                          "true",
					"org.opencontainers.image.title":          "should-filter",
				},
			},
			"HostConfig": map[string]any{
				"RestartPolicy": map[string]any{"Name": "always", "MaximumRetryCount": 0},
				"NetworkMode":   "bridge",
				"Privileged":    false,
			},
			"Mounts": []map[string]any{
				{"Type": "bind", "Source": bindApp, "Destination": "/app", "RW": true},
				{"Type": "bind", "Source": logDir, "Destination": "/var/log/app", "RW": true},
				{"Type": "bind", "Source": dataDir, "Destination": "/data", "RW": true},
				{"Type": "bind", "Source": ftpDir, "Destination": "/home/vsftpd/ycj", "RW": true},
				{"Type": "bind", "Source": "/etc/localtime", "Destination": "/etc/localtime", "RW": false},
				{"Type": "volume", "Name": "pgdata", "Source": volumeSrc, "Destination": "/var/lib/postgresql/data", "RW": true},
				{"Type": "tmpfs", "Source": "", "Destination": "/tmp", "RW": true},
			},
			"NetworkSettings": map[string]any{
				"Ports": map[string]any{
					"80/tcp": []map[string]any{
						{"HostIp": "0.0.0.0", "HostPort": "8080"},
						{"HostIp": "::", "HostPort": "8080"},
					},
					"443/tcp": []any{},
				},
				"Networks": map[string]any{
					"demo_default": map[string]any{"IPAddress": "172.18.0.2", "Gateway": "172.18.0.1"},
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal inspect payload: %v", err)
	}
	containers, err := parseDockerInspectOutput(raw)
	if err != nil {
		t.Fatalf("parse docker inspect: %v", err)
	}
	if len(containers) != 1 {
		t.Fatalf("want 1 container, got %d", len(containers))
	}
	c := containers[0]
	if c.Name != "web" || c.Image != "nginx:1.25" || c.Status != "running" ||
		c.RestartPolicy != "always" || c.NetworkMode != "bridge" ||
		c.ComposeProject != "demo" || c.ComposeService != "web" ||
		len(c.ComposeFiles) != 1 || c.ComposeFiles[0] != composeFile {
		t.Fatalf("bad container fields: %+v", c)
	}
	if c.Entrypoint == "" || c.Cmd == "" || !strings.Contains(c.Command, "nginx") {
		t.Fatalf("bad command fields: %+v", c)
	}
	if len(c.Networks) != 1 || c.Networks[0].Name != "demo_default" || c.Networks[0].IP != "172.18.0.2" {
		t.Fatalf("bad networks: %+v", c.Networks)
	}
	if len(c.Ports) != 3 {
		t.Fatalf("want 3 port rows (80 two bindings + exposed 443), got %+v", c.Ports)
	}
	if c.Ports[0].ContainerPort != "80" || c.Ports[0].HostPort != "8080" || c.Ports[2].ContainerPort != "443" || c.Ports[2].HostPort != "" {
		t.Fatalf("bad ports: %+v", c.Ports)
	}

	findEnv := func(key string) *DockerEnv {
		for i := range c.Env {
			if c.Env[i].Key == key {
				return &c.Env[i]
			}
		}
		return nil
	}
	if e := findEnv("POSTGRES_PASSWORD"); e == nil || e.Value != "***" || !e.Sensitive {
		t.Fatalf("password env not masked: %+v", e)
	}
	if e := findEnv("FTP_PASS"); e == nil || e.Value != "***" {
		t.Fatalf("FTP_PASS not masked: %+v", e)
	}
	if e := findEnv("LANG"); e == nil || e.Value != "C.UTF-8" {
		t.Fatalf("plain env bad: %+v", e)
	}
	foundLabel := false
	for _, l := range c.Labels {
		if l.Key == "traefik.enable" && l.Value == "true" {
			foundLabel = true
		}
		if strings.HasPrefix(l.Key, "org.opencontainers.image.") || strings.HasPrefix(l.Key, "com.docker.compose.") {
			t.Fatalf("metadata label should be filtered: %+v", l)
		}
	}
	if !foundLabel {
		t.Fatalf("labels missing traefik.enable: %+v", c.Labels)
	}

	analyzeDockerContainer(c)
	findEP := func(kind, name, host, port string) *Endpoint {
		for i := range c.Analysis.Endpoints {
			ep := &c.Analysis.Endpoints[i]
			if ep.Kind == kind && ep.Name == name && ep.Host == host && ep.Port == port {
				return ep
			}
		}
		return nil
	}
	if ep := findEP("数据库", "mysql", "10.0.0.5", "3306"); ep == nil || ep.Detail != "appdb" || ep.Verified != "" {
		t.Fatalf("env mysql endpoint bad: %+v; all=%+v", ep, c.Analysis.Endpoints)
	}
	if ep := findEP("中间件", "redis", "10.0.0.6", "6379"); ep == nil {
		t.Fatalf("env redis endpoint missing: %+v", c.Analysis.Endpoints)
	}
	if ep := findEP("第三方对接", "HTTPS", "api.example.com", "8443"); ep == nil || ep.Detail != "/hook" {
		t.Fatalf("env api endpoint bad: %+v", ep)
	}
	for _, ep := range c.Analysis.Endpoints {
		s := ep.Host + " " + ep.Detail + " " + strings.Join(ep.Sources, " ")
		if strings.Contains(s, "supersecret") || strings.Contains(s, "ftpsecret") || strings.Contains(s, "token") || strings.Contains(s, "abc") {
			t.Fatalf("sensitive endpoint leaked: %+v", ep)
		}
	}

	findRes := func(path, kind string) *Resource {
		path = filepath.Clean(path)
		for i := range c.Resources {
			if fileutil.SamePath(c.Resources[i].Path, path) && c.Resources[i].Kind == kind {
				return &c.Resources[i]
			}
		}
		return nil
	}
	if r := findRes(composeFile, "Docker Compose 配置"); r == nil || !r.Pack {
		t.Fatalf("compose resource missing: %+v", c.Resources)
	}
	if r := findRes(envFile, "Docker 环境文件"); r == nil || !r.Pack {
		t.Fatalf(".env resource missing: %+v", c.Resources)
	}
	if r := findRes(bindApp, "Docker 挂载"); r == nil || !r.Pack || !r.IsDir {
		t.Fatalf("bind app dir resource bad: %+v", c.Resources)
	}
	if r := findRes(logDir, "日志"); r == nil || r.Pack {
		t.Fatalf("log bind resource bad: %+v", c.Resources)
	}
	if r := findRes(dataDir, "数据目录"); r == nil || r.Pack {
		t.Fatalf("data bind resource bad: %+v", c.Resources)
	}
	if r := findRes(volumeSrc, "Docker 数据卷"); r == nil || r.Pack {
		t.Fatalf("volume resource bad: %+v", c.Resources)
	}
	if r := findRes(ftpDir, "Docker 挂载目录"); r == nil || r.Pack {
		t.Fatalf("arbitrary home bind dir should not be packed by default: %+v", c.Resources)
	}
	for _, r := range c.Resources {
		if strings.Contains(r.Path, "localtime") {
			t.Fatalf("runtime bind mount should be skipped: %+v", r)
		}
	}

	rep := &Report{
		GeneratedAt:      time.Now(),
		Hostname:         "docker-host",
		GOOS:             "linux",
		GOARCH:           "amd64",
		RunUser:          "root",
		Privileged:       true,
		DockerContainers: []*DockerContainer{c},
	}
	rep.PackPaths = collectPackPaths(rep)
	packSet := map[string]bool{}
	for _, p := range rep.PackPaths {
		packSet[p] = true
	}
	if !packSet[filepath.Clean(bindApp)] || !packSet[filepath.Clean(composeFile)] || !packSet[filepath.Clean(envFile)] {
		t.Fatalf("pack paths missing docker resources: %v", rep.PackPaths)
	}
	for _, p := range []string{logDir, dataDir, volumeSrc, ftpDir, dir} {
		if packSet[filepath.Clean(p)] {
			t.Fatalf("path should not be packed: %s (%v)", p, rep.PackPaths)
		}
	}

	md := RenderReport(rep)
	for _, want := range []string{
		"### Docker 容器（docker inspect）",
		"#### 容器 1. web",
		"**端口映射（inspect）：**",
		"**挂载与数据卷（inspect）：**",
		"**环境变量（inspect，敏感值已脱敏）：**",
		"10.0.0.5:3306",
		"POSTGRES_PASSWORD",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("report missing %q", want)
		}
	}
	for _, secret := range []string{"supersecret", "ftpsecret", "token=abc"} {
		if strings.Contains(md, secret) {
			t.Fatalf("report leaked secret %q", secret)
		}
	}
}

func TestParseDockerInspectEmptyAndInvalid(t *testing.T) {
	if res, err := parseDockerInspectOutput([]byte("  ")); err != nil || len(res) != 0 {
		t.Fatalf("empty inspect should be nil: %v %v", res, err)
	}
	if _, err := parseDockerInspectOutput([]byte("not-json")); err == nil {
		t.Fatal("invalid json should return error")
	}
}
