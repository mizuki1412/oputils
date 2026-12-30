package netutil

// ListenPort 一个监听端口。
type ListenPort struct {
	Proto string
	Addr  string
	Port  string
}

// RemoteConn 一条远端连接。
type RemoteConn struct {
	Proto string
	Addr  string
	State string
	IP    string
	Port  string
}
