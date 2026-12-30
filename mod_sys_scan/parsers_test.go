package mod_sys_scan

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestParseLinuxNetstat(t *testing.T) {
	out := `Active Internet connections (only servers)
Proto Recv-Q Send-Q Local Address           Foreign Address         State       PID/Program name
tcp        0      0 0.0.0.0:22              0.0.0.0:*               LISTEN      1234/sshd: /usr/sbin/sshd -D
tcp6       0      0 :::80                   :::*                    LISTEN      5678/nginx: master p
udp        0      0 127.0.0.1:323           0.0.0.0:*                           5678/nginx: master p
tcp        0      0 0.0.0.0:9999            0.0.0.0:*               LISTEN      -
`
	listen := parseLinuxListenNetstat(out)
	if len(listen) != 2 {
		t.Fatalf("want 2 listen procs, got %d", len(listen))
	}
	ssh := listen[1234]
	if len(ssh) != 1 || ssh[0].Proto != "tcp" || ssh[0].Addr != "0.0.0.0:22" || ssh[0].Port != "22" {
		t.Fatalf("bad ssh listen: %+v", ssh)
	}
	nginx := listen[5678]
	if len(nginx) != 2 || nginx[0].Addr != ":::80" || nginx[1].Proto != "udp" || nginx[1].Port != "323" {
		t.Fatalf("bad nginx listen: %+v", nginx)
	}

	estOut := `Proto Recv-Q Send-Q Local Address           Foreign Address         State       PID/Program name
tcp        0      0 10.0.0.1:22             10.0.0.5:54321          ESTABLISHED 1234/sshd: /usr/sbin/sshd -D
tcp        0      0 10.0.0.1:80             10.0.0.9:12345          TIME_WAIT   -
`
	est := parseLinuxEstablishedNetstat(estOut)
	if len(est) != 1 || len(est[1234]) != 1 {
		t.Fatalf("bad established parse: %+v", est)
	}
	r := est[1234][0]
	if r.Addr != "10.0.0.5:54321" || r.IP != "10.0.0.5" || r.Port != "54321" || r.State != "ESTABLISHED" {
		t.Fatalf("bad remote conn: %+v", r)
	}
}

func TestParseWindowsNetstat(t *testing.T) {
	out := `
Active Connections

  Proto  Local Address          Foreign Address        State           PID
  TCP    0.0.0.0:135            0.0.0.0:0              LISTENING       1040
  TCP    127.0.0.1:8080         0.0.0.0:0              LISTENING       4321
  TCP    10.0.0.2:54321         10.0.0.5:3306          ESTABLISHED     4321
  UDP    0.0.0.0:5353           *:*                                    2120
  UDP    127.0.0.1:5353         *:*                                    2120
`
	listen, est := parseWindowsNetstat(out)
	if len(listen[1040]) != 1 || listen[1040][0].Addr != "0.0.0.0:135" {
		t.Fatalf("bad listen 1040: %+v", listen[1040])
	}
	if len(listen[4321]) != 1 || listen[4321][0].Port != "8080" {
		t.Fatalf("bad listen 4321: %+v", listen[4321])
	}
	if len(listen[2120]) != 2 || listen[2120][0].Proto != "udp" {
		t.Fatalf("bad udp listen: %+v", listen[2120])
	}
	if len(est[4321]) != 1 || est[4321][0].Addr != "10.0.0.5:3306" || est[4321][0].Port != "3306" {
		t.Fatalf("bad established: %+v", est[4321])
	}
}

func TestParseProcNet(t *testing.T) {
	content := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 10001 1 0000000000000000 100 0 0 10 0
   1: 0200000A:C350 0500000A:0CEA 01 00000000:00000000 00:00000000 00000000     0        0 10002 1 0000000000000000 100 0 0 10 0
`
	entries := parseProcNet(content, "tcp", false)
	if len(entries) != 2 {
		t.Fatalf("want 2 entries, got %d", len(entries))
	}
	e0 := entries[0]
	if e0.LocalHost != "127.0.0.1" || e0.LocalPort != "8080" || e0.State != "0A" || e0.Inode != "10001" {
		t.Fatalf("bad entry0: %+v", e0)
	}
	e1 := entries[1]
	if e1.LocalHost != "10.0.0.2" || e1.LocalPort != "50000" || e1.RemoteHost != "10.0.0.5" || e1.RemotePort != "3306" || e1.State != "01" {
		t.Fatalf("bad entry1: %+v", e1)
	}
	if got := formatProcNetIP("00000000000000000000000001000000", true); got != "::1" {
		t.Fatalf("ipv6 decode got %q", got)
	}
	if got := joinHostPort("::", "80"); got != "[::]:80" {
		t.Fatalf("joinHostPort got %q", got)
	}
}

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
