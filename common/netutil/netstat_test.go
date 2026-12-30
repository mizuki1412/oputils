package netutil

import "testing"

func TestParseLinuxNetstat(t *testing.T) {
	out := `Active Internet connections (only servers)
Proto Recv-Q Send-Q Local Address           Foreign Address         State       PID/Program name
tcp        0      0 0.0.0.0:22              0.0.0.0:*               LISTEN      1234/sshd: /usr/sbin/sshd -D
tcp6       0      0 :::80                   :::*                    LISTEN      5678/nginx: master p
udp        0      0 127.0.0.1:323           0.0.0.0:*                           5678/nginx: master p
tcp        0      0 0.0.0.0:9999            0.0.0.0:*               LISTEN      -
`
	listen := ParseLinuxListenNetstat(out)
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
	est := ParseLinuxEstablishedNetstat(estOut)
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
	listen, est := ParseWindowsNetstat(out)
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
	entries := ParseProcNet(content, "tcp", false)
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
	if got := FormatProcNetIP("00000000000000000000000001000000", true); got != "::1" {
		t.Fatalf("ipv6 decode got %q", got)
	}
	if got := JoinHostPort("::", "80"); got != "[::]:80" {
		t.Fatalf("JoinHostPort got %q", got)
	}
}

func TestAddrHelpers(t *testing.T) {
	if host, port := SplitAddrPort("[::]:80"); host != "::" || port != "80" {
		t.Fatalf("SplitAddrPort got %q %q", host, port)
	}
	if !IsValidPort("8080") || IsValidPort("70000") || IsValidPort("abc") {
		t.Fatalf("IsValidPort 结果异常")
	}
	if !ValidHost("api.example.com") || ValidHost("bad host") || ValidHost("") {
		t.Fatalf("ValidHost 结果异常")
	}
	if got := NormalizeIP("::ffff:127.0.0.1"); got != "127.0.0.1" {
		t.Fatalf("NormalizeIP got %q", got)
	}
}
