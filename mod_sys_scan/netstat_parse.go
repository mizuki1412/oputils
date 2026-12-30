package mod_sys_scan

import (
	"encoding/hex"
	"net"
	"strconv"
	"strings"
)

// splitAddrPort 解析 "0.0.0.0:80"、"[::]:80"、":::80" 形式的地址，返回主机与端口（端口非数字时为空）
func splitAddrPort(addr string) (host, port string) {
	addr = strings.TrimSpace(addr)
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return addr, ""
	}
	host = strings.Trim(addr[:i], "[]")
	port = addr[i+1:]
	if !isAllDigits(port) {
		return addr, ""
	}
	return host, port
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func makeListenPort(proto, local string) ListenPort {
	_, port := splitAddrPort(local)
	return ListenPort{Proto: proto, Addr: local, Port: port}
}

func makeRemoteConn(proto, remote, state string) RemoteConn {
	host, port := splitAddrPort(remote)
	return RemoteConn{Proto: proto, Addr: remote, State: state, IP: host, Port: port}
}

func isNetstatState(s string) bool {
	switch s {
	case "LISTEN", "ESTABLISHED", "TIME_WAIT", "CLOSE_WAIT", "SYN_SENT", "SYN_RECV",
		"FIN_WAIT1", "FIN_WAIT2", "LAST_ACK", "CLOSING", "CLOSED", "UNKNOWN", "NONE":
		return true
	}
	return false
}

// parsePIDProgram 解析 netstat 的 "1234/程序名" 字段；程序名可能带空格
func parsePIDProgram(tok string) (int, string, bool) {
	i := strings.Index(tok, "/")
	if i <= 0 {
		return 0, "", false
	}
	pid, err := strconv.Atoi(tok[:i])
	if err != nil || pid <= 0 {
		return 0, "", false
	}
	return pid, tok[i+1:], true
}

// parseLinuxNetstatLine 解析 linux netstat -lntpu / -tnp 的一行
func parseLinuxNetstatLine(fields []string) (pid int, proto, local, remote, state, program string, ok bool) {
	if len(fields) < 5 {
		return
	}
	proto = strings.ToLower(fields[0])
	switch proto {
	case "tcp", "tcp6", "udp", "udp6":
	default:
		return
	}
	local, remote = fields[3], fields[4]
	idx := 5
	if idx < len(fields) && isNetstatState(fields[idx]) {
		state = fields[idx]
		idx++
	}
	for _, f := range fields[idx:] {
		if p, prog, ok2 := parsePIDProgram(f); ok2 {
			return p, proto, local, remote, state, prog, true
		}
	}
	return
}

// parseLinuxListenNetstat 解析 linux `netstat -lntpu`，按 pid 汇总监听端口
func parseLinuxListenNetstat(out string) map[int][]ListenPort {
	res := map[int][]ListenPort{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		pid, proto, local, _, state, _, ok := parseLinuxNetstatLine(fields)
		if !ok {
			continue
		}
		if state != "LISTEN" && !strings.HasPrefix(proto, "udp") {
			continue
		}
		port := makeListenPort(proto, local)
		res[pid] = append(res[pid], port)
	}
	return res
}

// parseLinuxEstablishedNetstat 解析 linux `netstat -tnp`，按 pid 汇总已建立 TCP 连接的远端地址
func parseLinuxEstablishedNetstat(out string) map[int][]RemoteConn {
	res := map[int][]RemoteConn{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		pid, proto, _, remote, state, _, ok := parseLinuxNetstatLine(fields)
		if !ok || state != "ESTABLISHED" || !strings.HasPrefix(proto, "tcp") {
			continue
		}
		if _, port := splitAddrPort(remote); port == "" {
			continue
		}
		res[pid] = append(res[pid], makeRemoteConn(proto, remote, state))
	}
	return res
}

// parseWindowsNetstat 解析 windows `netstat -ano`，返回监听端口与已建立 TCP 连接
func parseWindowsNetstat(out string) (map[int][]ListenPort, map[int][]RemoteConn) {
	listen := map[int][]ListenPort{}
	est := map[int][]RemoteConn{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 4 {
			continue
		}
		proto := strings.ToLower(fields[0])
		if proto != "tcp" && proto != "udp" {
			continue
		}
		local, foreign := fields[1], fields[2]
		if proto == "tcp" {
			if len(fields) < 5 {
				continue
			}
			state := strings.ToUpper(fields[3])
			pid, err := strconv.Atoi(fields[4])
			if err != nil || pid <= 0 {
				continue
			}
			if state == "LISTENING" {
				listen[pid] = append(listen[pid], makeListenPort(proto, local))
			} else if state == "ESTABLISHED" {
				if _, port := splitAddrPort(foreign); port == "" {
					continue
				}
				est[pid] = append(est[pid], makeRemoteConn(proto, foreign, state))
			}
		} else {
			pid, err := strconv.Atoi(fields[3])
			if err != nil || pid <= 0 {
				continue
			}
			// UDP 在 windows netstat 中无状态列，绑定即视为监听
			listen[pid] = append(listen[pid], makeListenPort(proto, local))
		}
	}
	return listen, est
}

// procNetEntry 是 /proc/net/{tcp,tcp6,udp,udp6} 的一行解析结果
type procNetEntry struct {
	Proto      string
	LocalHost  string
	LocalPort  string
	RemoteHost string
	RemotePort string
	State      string
	Inode      string
}

// parseProcNet 解析 /proc/net/tcp 等文件内容
func parseProcNet(content, proto string, ipv6 bool) []procNetEntry {
	var res []procNetEntry
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 || fields[0] == "sl" {
			continue
		}
		localHost, localPort := parseProcNetAddr(fields[1], ipv6)
		remoteHost, remotePort := parseProcNetAddr(fields[2], ipv6)
		if localPort == "" {
			continue
		}
		res = append(res, procNetEntry{
			Proto:      proto,
			LocalHost:  localHost,
			LocalPort:  localPort,
			RemoteHost: remoteHost,
			RemotePort: remotePort,
			State:      strings.ToUpper(fields[3]),
			Inode:      fields[9],
		})
	}
	return res
}

func parseProcNetAddr(s string, ipv6 bool) (ip, port string) {
	i := strings.Index(s, ":")
	if i < 0 {
		return "", ""
	}
	addr := formatProcNetIP(s[:i], ipv6)
	portNum, err := strconv.ParseUint(s[i+1:], 16, 16)
	if err != nil {
		return addr, ""
	}
	return addr, strconv.FormatUint(portNum, 10)
}

// formatProcNetIP 转换 /proc/net 中的十六进制地址（按 32 位小端存储）
func formatProcNetIP(hexAddr string, ipv6 bool) string {
	wantLen := 8
	if ipv6 {
		wantLen = 32
	}
	if len(hexAddr) != wantLen {
		return ""
	}
	b, err := hex.DecodeString(hexAddr)
	if err != nil {
		return ""
	}
	// linux 内核按 32 位字打印为小端，逐 4 字节翻转
	for off := 0; off < len(b); off += 4 {
		for i, j := off, off+3; i < j; i, j = i+1, j-1 {
			b[i], b[j] = b[j], b[i]
		}
	}
	return net.IP(b).String()
}

func joinHostPort(host, port string) string {
	if host == "" {
		return ""
	}
	if port == "" {
		return host
	}
	return net.JoinHostPort(host, port)
}
