package cmd

import "testing"

func TestParseNetstat(t *testing.T) {
	out := `Active Internet connections (only servers)
Proto Recv-Q Send-Q Local Address           Foreign Address         State       PID/Program name
tcp        0      0 0.0.0.0:22              0.0.0.0:*               LISTEN      1234/sshd: /usr/sbin/sshd -D
tcp6       0      0 :::80                   :::*                    LISTEN      5678/nginx: master p
udp        0      0 127.0.0.1:323           0.0.0.0:*                           5678/nginx: master p
tcp        0      0 0.0.0.0:9999            0.0.0.0:*               LISTEN      -                   
`
	procs := parseNetstat(out)
	if len(procs) != 2 {
		t.Fatalf("want 2 procs, got %d", len(procs))
	}
	ssh := procs[1234]
	if ssh == nil || ssh.nameFromNetstat != "sshd:" || len(ssh.ports) != 1 || ssh.ports[0] != "tcp 0.0.0.0:22" {
		t.Fatalf("bad sshd parse: %+v", ssh)
	}
	nginx := procs[5678]
	if nginx == nil || len(nginx.ports) != 2 || nginx.ports[1] != "udp 127.0.0.1:323" {
		t.Fatalf("bad nginx parse: %+v", nginx)
	}
}
