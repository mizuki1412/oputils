package mod_sys_scan

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCronContent(t *testing.T) {
	content := `# comment
SHELL=/bin/bash
PATH=/usr/local/sbin:/usr/local/bin
17 * * * * root cd / && run-parts --report /etc/cron.hourly
@reboot root /usr/local/bin/start.sh
invalid line here
`
	jobs := parseCronContent(content, "/etc/crontab", "root", true, CategorySystem)
	if len(jobs) != 2 {
		t.Fatalf("want 2 jobs, got %d: %+v", len(jobs), jobs)
	}
	if jobs[0].Schedule != "17 * * * *" || jobs[0].User != "root" || !strings.Contains(jobs[0].Command, "run-parts") {
		t.Fatalf("bad job0: %+v", jobs[0])
	}
	if jobs[1].Schedule != "@reboot" || jobs[1].Command != "/usr/local/bin/start.sh" {
		t.Fatalf("bad job1: %+v", jobs[1])
	}

	userJobs := parseCronContent("0 3 * * * /opt/backup.sh\n@daily /usr/bin/foo\n", "crontab:app", "app", false, CategoryBusiness)
	if len(userJobs) != 2 || userJobs[0].User != "app" || userJobs[0].Command != "/opt/backup.sh" || userJobs[1].Schedule != "@daily" {
		t.Fatalf("bad user cron: %+v", userJobs)
	}
}

func TestParseIniAndSystemd(t *testing.T) {
	content := `[Unit]
Description=Demo Service
[Service]
ExecStart=/bin/one
ExecStart=
ExecStart=/bin/two --x
User=app
[Timer]
OnCalendar=*-*-* 03:00:00
OnCalendar=*-*-* 04:00:00
`
	f := parseIni(content)
	if got := f.first("Unit", "Description"); got != "Demo Service" {
		t.Fatalf("desc got %q", got)
	}
	if got := systemdExecStart(f); got != "/bin/two --x" {
		t.Fatalf("ExecStart got %q", got)
	}
	if got := systemdTimerSchedule(f); got != "*-*-* 03:00:00 ; *-*-* 04:00:00" {
		t.Fatalf("timer schedule got %q", got)
	}
}

func TestExtractConfigYAMLAndMasking(t *testing.T) {
	content := `spring:
  datasource:
    url: jdbc:mysql://10.0.0.5:3306/appdb?useSSL=false
    username: root
    password: secret123
  redis:
    host: 10.0.0.6
    port: 6380
  kafka:
    bootstrap-servers: 10.0.0.7:9092,10.0.0.8:9092
cloud:
  api:
    url: "http://user:pass@api.example.com:8443/v1/notify?token=abc"
upload:
  path: /data/app/upload
`
	f := extractConfig(content, "application.yml", "application.yml")
	find := func(kind, name, host, port string) *Endpoint {
		for i := range f.Endpoints {
			ep := &f.Endpoints[i]
			if ep.Kind == kind && ep.Name == name && ep.Host == host && ep.Port == port {
				return ep
			}
		}
		return nil
	}
	if ep := find("数据库", "mysql", "10.0.0.5", "3306"); ep == nil || ep.Detail != "appdb" {
		t.Fatalf("mysql endpoint not found: %+v", f.Endpoints)
	}
	redis := find("中间件", "redis", "10.0.0.6", "6380")
	if redis == nil {
		t.Fatalf("redis endpoint not found: %+v", f.Endpoints)
	}
	if find("中间件", "kafka", "10.0.0.7", "9092") == nil || find("中间件", "kafka", "10.0.0.8", "9092") == nil {
		t.Fatalf("kafka endpoints not found: %+v", f.Endpoints)
	}
	api := find("第三方对接", "HTTP", "api.example.com", "8443")
	if api == nil || api.Detail != "/v1/notify" {
		t.Fatalf("api endpoint not found or not masked: %+v", api)
	}
	for _, ep := range f.Endpoints {
		joined := ep.Detail + " " + strings.Join(ep.Sources, " ")
		if strings.Contains(joined, "pass") || strings.Contains(joined, "secret") || strings.Contains(joined, "token") || strings.Contains(joined, "abc") {
			t.Fatalf("sensitive data leaked in endpoint: %+v", ep)
		}
	}
	wantPath := filepath.Clean("/data/app/upload")
	foundPath := false
	for _, p := range f.Paths {
		if p.Path == wantPath && p.Key == "upload.path" {
			foundPath = true
		}
	}
	if !foundPath {
		t.Fatalf("local path not found: %+v", f.Paths)
	}
}

func TestExtractConfigPropertiesAndJDBC(t *testing.T) {
	content := `spring.datasource.url=jdbc:postgresql://10.2.0.3:5432/pgdb
spring.redis.host=10.2.0.4
spring.redis.port=6379
oracle.url=jdbc:oracle:thin:@10.2.0.5:1521:ORCL
sqlserver.url=jdbc:sqlserver://10.2.0.6:1433;databaseName=erp
my.api.url=https://x.example.com/api/v2
`
	f := extractConfig(content, "app.properties", "app.properties")
	has := func(kind, name, host, port, detail string) bool {
		for _, ep := range f.Endpoints {
			if ep.Kind == kind && ep.Name == name && ep.Host == host && ep.Port == port && ep.Detail == detail {
				return true
			}
		}
		return false
	}
	if !has("数据库", "postgresql", "10.2.0.3", "5432", "pgdb") {
		t.Fatalf("postgres endpoint missing: %+v", f.Endpoints)
	}
	if !has("中间件", "redis", "10.2.0.4", "6379", "配置项: spring.redis.host") {
		t.Fatalf("redis host/port pair missing: %+v", f.Endpoints)
	}
	if !has("数据库", "oracle", "10.2.0.5", "1521", "ORCL") {
		t.Fatalf("oracle endpoint missing: %+v", f.Endpoints)
	}
	if !has("数据库", "sqlserver", "10.2.0.6", "1433", "erp") {
		t.Fatalf("sqlserver endpoint missing: %+v", f.Endpoints)
	}
	if !has("第三方对接", "HTTPS", "x.example.com", "443", "/api/v2") {
		t.Fatalf("https endpoint missing: %+v", f.Endpoints)
	}
}

func TestExtractConfigSpaceSeparatedConf(t *testing.T) {
	content := "url jdbc:mysql://10.2.1.1:3306/confdb\nproxy_pass http://10.2.1.2:8080/api;\n"
	f := extractConfig(content, "app.conf", "app.conf")
	has := func(kind, name, host, port, detail string) bool {
		for _, ep := range f.Endpoints {
			if ep.Kind == kind && ep.Name == name && ep.Host == host && ep.Port == port && ep.Detail == detail {
				return true
			}
		}
		return false
	}
	if !has("数据库", "mysql", "10.2.1.1", "3306", "confdb") {
		t.Fatalf("conf mysql endpoint missing: %+v", f.Endpoints)
	}
	if !has("第三方对接", "HTTP", "10.2.1.2", "8080", "/api") {
		t.Fatalf("conf http endpoint missing: %+v", f.Endpoints)
	}
}
