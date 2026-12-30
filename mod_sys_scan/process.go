package mod_sys_scan

import (
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

// splitArgs 按空白切分命令行，支持单双引号（windows 下保留路径中的反斜杠）
func splitArgs(s string) []string {
	var args []string
	var cur strings.Builder
	var quote byte
	has := false
	flush := func() {
		if has || cur.Len() > 0 {
			args = append(args, cur.String())
			cur.Reset()
			has = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			if c == '\\' && quote == '"' && i+1 < len(s) && s[i+1] == '"' {
				cur.WriteByte('"')
				i++
				has = true
				continue
			}
			cur.WriteByte(c)
			has = true
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
			has = true
		case ' ', '\t', '\r', '\n':
			flush()
		default:
			cur.WriteByte(c)
			has = true
		}
	}
	flush()
	return args
}

func pathBase(p string) string {
	p = strings.TrimRight(p, `\/`)
	if p == "" {
		return ""
	}
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// cleanProcName 清理 netstat / ps 里的程序名，如 "sshd: /usr/sbin/sshd -D" -> "sshd"
func cleanProcName(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.Index(name, ":"); i >= 0 {
		name = name[:i]
	}
	if fields := strings.Fields(name); len(fields) > 0 {
		name = fields[0]
	}
	return strings.TrimSpace(name)
}

func detectKind(p *ProcInstance) string {
	base := strings.ToLower(pathBase(p.Exe))
	if base == "" || base == "?" {
		base = strings.ToLower(cleanProcName(p.ProcName))
	}
	base = strings.TrimSuffix(base, ".exe")
	switch {
	case base == "nginx" || strings.HasPrefix(base, "nginx"):
		return KindNginx
	case base == "java" || base == "javaw":
		if isTomcatProcess(p) {
			return KindTomcat
		}
		return KindJava
	case strings.HasPrefix(base, "redis"):
		return KindRedis
	case base == "mysqld" || base == "mariadbd" || base == "mysql" || strings.HasPrefix(base, "mysqld"):
		return KindMySQL
	case base == "postgres" || strings.HasPrefix(base, "postmaster"):
		return KindPostgres
	case base == "mongod":
		return KindMongo
	}
	return ""
}

func isTomcatProcess(p *ProcInstance) bool {
	lower := strings.ToLower(p.Cmdline)
	if strings.Contains(lower, "catalina.base") || strings.Contains(lower, "org.apache.catalina.startup.bootstrap") {
		return true
	}
	for _, a := range p.Args {
		la := strings.ToLower(a)
		if strings.Contains(la, "catalina.base") || strings.Contains(la, "catalina.home") || strings.Contains(la, "org.apache.catalina.startup.bootstrap") {
			return true
		}
	}
	return false
}

var systemNames = map[string]bool{
	// linux
	"systemd": true, "systemd-journald": true, "systemd-logind": true, "systemd-udevd": true,
	"systemd-resolved": true, "systemd-networkd": true, "systemd-timesyncd": true,
	"systemd-userdbd": true, "systemd-oomd": true, "dbus-daemon": true, "dbus-broker": true,
	"sshd": true, "sshd-session": true, "ssh": true, "cron": true, "crond": true,
	"rsyslogd": true, "syslog-ng": true, "chronyd": true, "ntpd": true,
	"networkmanager": true, "avahi-daemon": true, "cupsd": true, "cups-browsed": true,
	"polkitd": true, "firewalld": true, "auditd": true, "irqbalance": true,
	"multipathd": true, "lvmetad": true, "lvm2": true, "snapd": true,
	"unattended-upgrade": true, "unattended-upgrades": true, "packagekitd": true,
	"wpa_supplicant": true, "bluetoothd": true, "modemmanager": true,
	"accounts-daemon": true, "upowerd": true, "udisksd": true,
	"gdm": true, "gdm3": true, "lightdm": true, "sddm": true, "xrdp": true,
	"containerd": true, "dockerd": true, "docker-proxy": true, "dockerd-proxy": true, "nscd": true,
	"rpcbind": true, "rpc.statd": true, "rpc.mountd": true, "portmap": true,
	"atd": true, "anacron": true, "xinetd": true, "inetd": true, "agetty": true, "login": true,
	"apparmor": true, "apport": true, "console-setup": true, "console-setup.sh": true,
	"dbus": true, "dmesg": true, "docker": true, "e2scrub_reap": true, "getty-static": true,
	"keyboard-setup": true, "keyboard-setup.sh": true, "kmod": true, "kmod-static-nodes": true,
	"landscape-client": true, "ldconfig": true, "netplan-ovs-cleanup": true, "networkd-dispatcher": true,
	"packagekit-offline-update": true, "procps": true, "rsync": true, "rsyslog": true,
	"setvtrgb": true, "ua-reboot-cmds": true, "ubuntu-advantage": true, "uuidd": true,
	"wsl-pro": true, "wsl-pro.service": true, "x11-common": true,
	// windows
	"system": true, "idle": true, "smss": true, "csrss": true, "wininit": true,
	"winlogon": true, "services": true, "lsass": true, "svchost": true, "spoolsv": true,
	"taskhostw": true, "taskhostex": true, "dwm": true, "explorer": true,
	"fontdrvhost": true, "sihost": true, "ctfmon": true, "searchindexer": true,
	"msmpeng": true, "nissrv": true, "securityhealthservice": true, "securityhealthsystray": true,
	"smartscreen": true, "wudfhost": true, "dashost": true, "winstore": true,
	"runtimebroker": true, "shellhost": true, "startmenuexperiencehost": true,
	"textinputhost": true, "applicationframehost": true, "lockapp": true, "logonui": true,
	"consent": true, "wmiprvse": true, "tiworker": true, "trustedinstaller": true,
	"sppsvc": true, "lsm": true, "dllhost": true, "unsecapp": true, "systemsettings": true,
	"servicehost": true, "vmtoolsd": true, "vgauthservice": true, "qemu-ga": true,
}

func isSystemName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	low = strings.TrimSuffix(low, ".exe")
	low = strings.TrimSuffix(low, ".service")
	low = strings.TrimSuffix(low, ".timer")
	if low == "" {
		return false
	}
	if systemNames[low] {
		return true
	}
	for _, pre := range []string{"systemd-", "getty@", "serial-getty@", "getty-static", "cloud-", "snapd.", "snapd-", "kworker", "ksoftirqd", "migration/", "rcu_", "watchdog/"} {
		if strings.HasPrefix(low, pre) {
			return true
		}
	}
	return false
}

func isSystemProgram(name, exe string) bool {
	n := cleanProcName(name)
	if n == "" {
		n = pathBase(exe)
	}
	if isSystemName(n) {
		return true
	}
	sl := filepath.ToSlash(strings.ToLower(exe))
	if runtime.GOOS == "windows" {
		if strings.Contains(sl, "/windows/") || strings.Contains(sl, "%systemroot%") || strings.Contains(sl, "%windir%") {
			return true
		}
	}
	if strings.HasPrefix(sl, "/usr/lib/systemd/") || strings.HasPrefix(sl, "/lib/systemd/") {
		return true
	}
	return false
}

// isSystemBinPath 判断是否为系统自带可执行文件/库目录路径（这类路径不作为打包资源）
func isSystemBinPath(p string) bool {
	if p == "" || p == "?" {
		return true
	}
	s := strings.ToLower(filepath.ToSlash(p))
	if strings.Contains(s, "/windows/") || strings.Contains(s, "%windir%") || strings.Contains(s, "%systemroot%") {
		return true
	}
	for _, pre := range []string{"/bin/", "/sbin/", "/usr/bin/", "/usr/sbin/", "/usr/lib/", "/usr/lib64/", "/usr/libexec/", "/lib/", "/lib64/", "/lib32/", "/snap/", "/boot/"} {
		if strings.HasPrefix(s, pre) {
			return true
		}
	}
	return false
}

// isUnsafeCwd 判断工作目录是否适合扫描配置文件（根目录、系统目录不做 cwd 配置发现）
func isUnsafeCwd(cwd string) bool {
	if cwd == "" || cwd == "?" {
		return true
	}
	c := filepath.Clean(cwd)
	if c == "." || c == "/" || c == `\` {
		return true
	}
	s := filepath.ToSlash(strings.ToLower(c))
	if strings.Contains(s, ":") {
		// windows 盘符根目录或 Windows 系统目录
		if len(s) <= 3 && strings.HasSuffix(s, "/") {
			return true
		}
		if len(s) == 2 && s[1] == ':' {
			return true
		}
		if s == "c:/windows" || strings.HasPrefix(s, "c:/windows/") {
			return true
		}
		return false
	}
	for _, pre := range []string{"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/lib32", "/proc", "/sys", "/dev", "/boot", "/run", "/snap"} {
		if c == pre || strings.HasPrefix(c, pre+"/") {
			return true
		}
	}
	return false
}

func groupKeyFor(p *ProcInstance, kind string) (key, display string) {
	base := pathBase(p.Exe)
	if base == "" || base == "?" || base == "." {
		base = cleanProcName(p.ProcName)
	}
	if base == "" {
		base = "unknown"
	}
	switch kind {
	case KindNginx:
		return base + "|" + p.Exe + "|" + nginxConfigArgHint(p) + "|" + p.Cwd, base
	case KindJava:
		jar, mainClass := javaMainInfo(p.Args, p.Cwd)
		id := jar
		if id == "" {
			id = mainClass
		}
		if id == "" {
			id = p.Cmdline
		}
		disp := base
		if jar != "" {
			disp = base + " (" + pathBase(jar) + ")"
		} else if mainClass != "" {
			disp = base + " (" + mainClass + ")"
		}
		return base + "|" + id, disp
	case KindTomcat:
		baseDir := tomcatBaseDir(p.Args, p.Cwd)
		id := baseDir
		if id == "" {
			id = p.Cwd + "|" + p.Cmdline
		}
		disp := "tomcat"
		if baseDir != "" {
			disp = "tomcat (" + pathBase(baseDir) + ")"
		}
		return "tomcat|" + id, disp
	default:
		script := primaryArg(p.Args, p.Exe)
		disp := base
		if b := scriptDisplayName(script); b != "" && b != base {
			disp = base + " (" + b + ")"
		}
		return base + "|" + p.Cwd + "|" + script, disp
	}
}

// scriptDisplayName 提取可作为展示后缀的脚本/配置文件参数，过滤浏览器/桌面程序的控制参数
func scriptDisplayName(script string) string {
	if script == "" || strings.ContainsAny(script, "?=") || strings.HasPrefix(script, "-") {
		return ""
	}
	b := pathBase(script)
	if b == "" || b == "." || b == "?" {
		return ""
	}
	hasSep := strings.ContainsAny(script, `/\`)
	if !hasSep && extOf(script) == "" {
		return ""
	}
	return b
}

// primaryArg 取第一个非 flag 的启动参数，用于区分同可执行文件的不同服务
func primaryArg(args []string, exe string) string {
	for i := 1; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "" || a == exe || a == pathBase(exe) {
			continue
		}
		if strings.HasPrefix(a, "-") || isAllDigits(a) {
			continue
		}
		// nginx 等会改写进程标题，整条命令带空格和具体特征，跳过
		if strings.ContainsAny(a, " \t") && strings.ContainsAny(a, ";|&`") {
			continue
		}
		return a
	}
	return ""
}

var portServices = map[string]string{
	"21": "ftp", "22": "ssh", "23": "telnet", "25": "smtp", "53": "dns",
	"67": "dhcp", "68": "dhcp", "80": "http", "110": "pop3", "123": "ntp",
	"143": "imap", "161": "snmp", "389": "ldap", "443": "https", "445": "smb",
	"465": "smtps", "514": "syslog", "587": "smtp", "636": "ldaps", "873": "rsync",
	"993": "imaps", "995": "pop3s", "1433": "mssql", "1521": "oracle", "2049": "nfs",
	"2181": "zookeeper", "2375": "docker", "2376": "docker", "2379": "etcd",
	"2380": "etcd", "3306": "mysql", "33060": "mysqlx", "3389": "rdp",
	"4369": "rabbitmq", "5432": "postgresql", "5672": "rabbitmq", "5900": "vnc",
	"6379": "redis", "6443": "kube-apiserver", "7001": "weblogic", "8000": "http",
	"8009": "tomcat-ajp", "8080": "http", "8081": "http", "8088": "http",
	"8443": "https", "8500": "consul", "8848": "nacos", "8888": "http", "9000": "http",
	"9090": "http", "9092": "kafka", "9093": "kafka", "9200": "elasticsearch",
	"9300": "elasticsearch", "9418": "git", "11211": "memcached", "15672": "rabbitmq-mgmt",
	"27017": "mongodb", "50000": "db2", "5236": "dameng", "54321": "kingbase",
}

func guessPortService(port string) string {
	if s, ok := portServices[port]; ok {
		return s
	}
	return ""
}

func extOf(name string) string {
	b := pathBase(name)
	i := strings.LastIndex(b, ".")
	if i <= 0 {
		return ""
	}
	return strings.ToLower(b[i:])
}

func isConfigExt(ext string) bool {
	switch ext {
	case ".conf", ".cnf", ".cfg", ".ini", ".yaml", ".yml", ".properties", ".toml", ".json", ".xml", ".env":
		return true
	}
	return false
}

func addWarning(list *[]string, msg string) {
	if msg == "" {
		return
	}
	for _, v := range *list {
		if v == msg {
			return
		}
	}
	*list = append(*list, msg)
}

func currentUserName() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	for _, k := range []string{"USER", "USERNAME", "LOGNAME"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return "?"
}
