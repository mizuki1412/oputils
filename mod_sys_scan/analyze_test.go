package mod_sys_scan

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestNginxAnalyzer(t *testing.T) {
	dir := t.TempDir()
	htmlDir := filepath.Join(dir, "html")
	writeTestFile(t, filepath.Join(htmlDir, "index.html"), "<h1>ok</h1>")
	extraHTML := filepath.Join(dir, "extra_html")
	writeTestFile(t, filepath.Join(extraHTML, "a.txt"), "a")
	certPath := filepath.Join(dir, "server.crt")
	writeTestFile(t, certPath, "cert")
	logPath := filepath.Join(dir, "access.log")
	writeTestFile(t, logPath, "")
	writeTestFile(t, filepath.Join(dir, "mime.types"), "types { text/html html; }\n")
	confPath := filepath.Join(dir, "nginx.conf")
	writeTestFile(t, confPath, `user nginx;
events { worker_connections 1024; }
http {
  include mime.types;
  include conf.d/*.conf;
  upstream backend {
    server 10.0.0.10:8080;
    server 10.0.0.11:8080 backup;
  }
  server {
    listen 80;
    root `+filepath.ToSlash(htmlDir)+`;
    ssl_certificate `+filepath.ToSlash(certPath)+`;
    access_log `+filepath.ToSlash(logPath)+`;
    location /api/ {
      proxy_pass http://backend;
    }
    location /ext/ {
      proxy_pass http://192.168.1.20:9000/;
    }
  }
}
`)
	writeTestFile(t, filepath.Join(dir, "conf.d", "site.conf"), `server {
  listen 8080;
  root `+filepath.ToSlash(extraHTML)+`;
  location / {
    proxy_pass http://192.168.1.21:9001;
  }
}
`)

	p := &ProcInstance{
		PID:     100,
		Exe:     "/usr/sbin/nginx",
		Cwd:     dir,
		Args:    []string{"nginx", "-c", confPath},
		Cmdline: "nginx -c " + confPath,
		Remotes: []RemoteConn{{Proto: "tcp", Addr: "10.0.0.10:8080", State: "ESTABLISHED", IP: "10.0.0.10", Port: "8080"}},
	}
	svc := &Service{Name: "nginx", Kind: KindNginx, Category: CategoryBusiness}
	svc.Procs = []ProcInstance{*p}
	analyzeService(svc)

	cfgCount := 0
	hasHTML := map[string]bool{}
	for _, r := range svc.Resources {
		switch r.Kind {
		case "配置文件":
			if r.Pack {
				cfgCount++
			}
		case "HTML/静态资源":
			if r.Pack && r.IsDir {
				hasHTML[r.Path] = true
			}
		case "证书/密钥":
			if !r.Pack || r.Path != filepath.Clean(certPath) {
				t.Fatalf("bad cert resource: %+v", r)
			}
		case "日志":
			if r.Pack || r.Path != filepath.Clean(logPath) {
				t.Fatalf("bad log resource: %+v", r)
			}
		}
	}
	if cfgCount < 3 {
		t.Fatalf("want >=3 config files, got %d: %+v", cfgCount, svc.Resources)
	}
	if !hasHTML[filepath.Clean(htmlDir)] || !hasHTML[filepath.Clean(extraHTML)] {
		t.Fatalf("html dirs not found: %+v", svc.Resources)
	}

	findEP := func(host, port string) *Endpoint {
		for i := range svc.Analysis.Endpoints {
			ep := &svc.Analysis.Endpoints[i]
			if ep.Kind == "反向代理" && ep.Host == host && ep.Port == port {
				return ep
			}
		}
		return nil
	}
	up1 := findEP("10.0.0.10", "8080")
	if up1 == nil || !strings.Contains(up1.Detail, "upstream backend") || up1.Verified != "已建立连接" {
		t.Fatalf("upstream1 endpoint bad: %+v; all=%+v", up1, svc.Analysis.Endpoints)
	}
	if ep := findEP("10.0.0.11", "8080"); ep == nil || ep.Verified != "未发现存活连接" {
		t.Fatalf("upstream2 endpoint bad: %+v", ep)
	}
	if ep := findEP("192.168.1.20", "9000"); ep == nil || ep.Detail != "/" {
		t.Fatalf("external proxy endpoint bad: %+v", ep)
	}
	if ep := findEP("192.168.1.21", "9001"); ep == nil {
		t.Fatalf("included conf proxy endpoint missing: %+v", svc.Analysis.Endpoints)
	}
}

func TestNginxOptionFromProcTitle(t *testing.T) {
	p := &ProcInstance{Cmdline: "nginx: master process /usr/sbin/nginx -c /opt/nginx/conf/nginx.conf -g daemon on; master_process on;"}
	if got := nginxOptionValue(p, "-c"); got != "/opt/nginx/conf/nginx.conf" {
		t.Fatalf("nginx -c got %q", got)
	}
	if got := nginxOptionValue(p, "-p"); got != "" {
		t.Fatalf("nginx -p got %q", got)
	}
}

func createTestJar(t *testing.T, jarPath string, entries map[string]string) {
	t.Helper()
	f, err := os.Create(jarPath)
	if err != nil {
		t.Fatalf("create jar: %v", err)
	}
	zw := zip.NewWriter(f)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close jar: %v", err)
	}
}

func TestJavaAnalyzerJarAndExternalConfig(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "order-app.jar")
	createTestJar(t, jarPath, map[string]string{
		"META-INF/MANIFEST.MF": "Manifest-Version: 1.0\r\nStart-Class: com.example.OrderApp\r\nImplementation-Version: 1.2.3\r\n",
		"BOOT-INF/classes/application.yml": `spring:
  datasource:
    url: jdbc:mysql://10.1.1.5:3306/orderdb?useSSL=false
    username: order
    password: topsecret
  redis:
    host: 10.1.1.6
    port: 6379
cloud:
  partner:
    url: https://partner.example.com:8443/callback?token=secret
`,
		"BOOT-INF/classes/application-prod.properties": "spring.datasource.url=jdbc:postgresql://10.1.1.7:5432/reportdb\nupload.path=/data/order/upload\n",
		"BOOT-INF/lib/ignored.properties":              "fake.url=jdbc:mysql://9.9.9.9:3306/bad\n",
	})
	writeTestFile(t, filepath.Join(dir, "application-local.yml"), "feishu:\n  webhook:\n    url: https://open.feishu.cn:443/open-apis/bot/v2/hook/xxx\n")
	extConfDir := filepath.Join(dir, "extconf")
	writeTestFile(t, filepath.Join(extConfDir, "custom.yml"), "notify:\n  endpoint: 10.3.3.3:8888\n")

	p := &ProcInstance{
		PID:     200,
		Exe:     "/usr/bin/java",
		Cwd:     dir,
		Args:    []string{"java", "-Xmx512m", "-Dspring.profiles.active=prod", "--spring.config.additional-location=" + extConfDir, "-jar", jarPath},
		Cmdline: "java -Xmx512m -Dspring.profiles.active=prod --spring.config.additional-location=" + extConfDir + " -jar " + jarPath,
		Remotes: []RemoteConn{{Proto: "tcp", Addr: "10.1.1.5:3306", State: "ESTABLISHED", IP: "10.1.1.5", Port: "3306"}},
	}
	svc := &Service{Name: "java (order-app.jar)", Kind: KindJava, Category: CategoryBusiness}
	svc.Procs = []ProcInstance{*p}
	analyzeService(svc)

	hasResource := func(kind, path string, pack bool) bool {
		for _, r := range svc.Resources {
			if r.Kind == kind && r.Path == filepath.Clean(path) && r.Pack == pack {
				return true
			}
		}
		return false
	}
	if !hasResource("JAR 包", jarPath, true) {
		t.Fatalf("jar resource missing: %+v", svc.Resources)
	}
	if !hasResource("配置目录", extConfDir, true) {
		t.Fatalf("config dir resource missing: %+v", svc.Resources)
	}
	if !hasResource("配置文件", filepath.Join(extConfDir, "custom.yml"), true) {
		t.Fatalf("custom config resource missing: %+v", svc.Resources)
	}

	jarConfigs := strings.Join(svc.Analysis.JarConfigs, "\n")
	if !strings.Contains(jarConfigs, "BOOT-INF/classes/application.yml") || !strings.Contains(jarConfigs, "BOOT-INF/classes/application-prod.properties") {
		t.Fatalf("jar configs missing: %v", svc.Analysis.JarConfigs)
	}
	if strings.Contains(jarConfigs, "ignored.properties") {
		t.Fatalf("BOOT-INF/lib should not be treated as config: %v", svc.Analysis.JarConfigs)
	}

	find := func(kind, name, host, port string) *Endpoint {
		for i := range svc.Analysis.Endpoints {
			ep := &svc.Analysis.Endpoints[i]
			if ep.Kind == kind && ep.Name == name && ep.Host == host && ep.Port == port {
				return ep
			}
		}
		return nil
	}
	if ep := find("数据库", "mysql", "10.1.1.5", "3306"); ep == nil || ep.Detail != "orderdb" || ep.Verified != "已建立连接" {
		t.Fatalf("mysql endpoint bad: %+v; all=%+v", ep, svc.Analysis.Endpoints)
	}
	if ep := find("数据库", "postgresql", "10.1.1.7", "5432"); ep == nil || ep.Detail != "reportdb" || ep.Verified != "未发现存活连接" {
		t.Fatalf("postgres endpoint bad: %+v", ep)
	}
	if ep := find("中间件", "redis", "10.1.1.6", "6379"); ep == nil {
		t.Fatalf("redis endpoint missing: %+v", svc.Analysis.Endpoints)
	}
	if ep := find("第三方对接", "HTTPS", "partner.example.com", "8443"); ep == nil || ep.Detail != "/callback" {
		t.Fatalf("partner endpoint bad: %+v", ep)
	}
	if ep := find("第三方对接", "HTTPS", "open.feishu.cn", "443"); ep == nil || ep.Detail != "/open-apis/bot/v2/hook/xxx" {
		t.Fatalf("feishu endpoint bad: %+v", ep)
	}
	if ep := find("第三方对接", "TCP", "10.3.3.3", "8888"); ep == nil {
		t.Fatalf("external config endpoint missing: %+v", svc.Analysis.Endpoints)
	}
	uploadPath := filepath.Clean("/data/order/upload")
	foundUpload := false
	for _, r := range svc.Resources {
		if r.Kind == "本地路径关联" && r.Path == uploadPath {
			foundUpload = true
		}
	}
	if !foundUpload {
		t.Fatalf("upload local path missing: %+v", svc.Resources)
	}
	for _, ep := range svc.Analysis.Endpoints {
		all := ep.Host + " " + ep.Detail + " " + strings.Join(ep.Sources, " ")
		if strings.Contains(all, "9.9.9.9") || strings.Contains(all, "topsecret") || strings.Contains(all, "secret") || strings.Contains(all, "token") {
			t.Fatalf("sensitive/ignored endpoint leaked: %+v", ep)
		}
	}
	notes := strings.Join(svc.Analysis.Notes, "\n")
	if !strings.Contains(notes, "Start-Class=com.example.OrderApp") {
		t.Fatalf("manifest note missing: %v", svc.Analysis.Notes)
	}
	if !strings.Contains(notes, "spring.profiles.active=prod") {
		t.Fatalf("jvm args note missing: %v", svc.Analysis.Notes)
	}
}

func TestGroupingAndClassification(t *testing.T) {
	firefox := &ProcInstance{Exe: `C:\Program Files\Mozilla Firefox\firefox.exe`, Cwd: `C:\Users\x`, Args: []string{"firefox.exe", "-osint", "-url", "https://x/?utm=1"}}
	_, display := groupKeyFor(firefox, "")
	if display != "firefox.exe" {
		t.Fatalf("firefox display got %q", display)
	}
	py := &ProcInstance{Exe: "/usr/bin/python3", Cwd: "/opt/app", Args: []string{"python3", "/opt/app/main.py", "--port", "8080"}}
	_, display = groupKeyFor(py, "")
	if display != "python3 (main.py)" {
		t.Fatalf("python display got %q", display)
	}
	if isSystemProgram("docker-proxy", "/usr/bin/docker-proxy") != true {
		t.Fatal("docker-proxy should be system")
	}
	if isSystemProgram("python3", "/usr/bin/python3") {
		t.Fatal("python3 should be business")
	}
	if k := detectKind(&ProcInstance{Exe: "/usr/bin/java", Cmdline: "java -jar /opt/a.jar"}); k != KindJava {
		t.Fatalf("java kind got %q", k)
	}
	if k := detectKind(&ProcInstance{Exe: "/usr/bin/java", Cmdline: "java -Dcatalina.base=/opt/tomcat org.apache.catalina.startup.Bootstrap start"}); k != KindTomcat {
		t.Fatalf("tomcat kind got %q", k)
	}
	if k := detectKind(&ProcInstance{Exe: "/usr/sbin/nginx", Cmdline: "nginx"}); k != KindNginx {
		t.Fatalf("nginx kind got %q", k)
	}
}

func TestVerifyEndpoints(t *testing.T) {
	eps := []Endpoint{
		{Kind: "数据库", Name: "mysql", Host: "10.0.0.5", Port: "3306"},
		{Kind: "数据库", Name: "mysql", Host: "10.0.0.6", Port: "3306"},
		{Kind: "数据库", Name: "mysql", Host: "10.0.0.7", Port: "3307"},
	}
	remotes := []RemoteConn{{Proto: "tcp", Addr: "10.0.0.5:3306", IP: "10.0.0.5", Port: "3306"}}
	verifyEndpoints(eps, remotes)
	if eps[0].Verified != "已建立连接" {
		t.Fatalf("exact match got %q", eps[0].Verified)
	}
	if eps[1].Verified != "未发现存活连接" {
		t.Fatalf("wrong host got %q", eps[1].Verified)
	}
	if eps[2].Verified != "未发现存活连接" {
		t.Fatalf("wrong port got %q", eps[2].Verified)
	}
}
