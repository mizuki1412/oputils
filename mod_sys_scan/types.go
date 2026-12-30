package mod_sys_scan

import (
	"time"

	"oputils/common/netutil"
	"oputils/common/sysinfo"
)

const (
	CategoryBusiness = "业务"
	CategorySystem   = "系统"
)

// 程序识别类型，空字符串表示通用程序
const (
	KindNginx    = "nginx"
	KindJava     = "java"
	KindTomcat   = "tomcat"
	KindRedis    = "redis"
	KindMySQL    = "mysql"
	KindPostgres = "postgres"
	KindMongo    = "mongodb"
)

// Report 是一次 sys-scan 扫描的完整结果
type Report struct {
	GeneratedAt time.Time
	Hostname    string
	GOOS        string
	GOARCH      string
	RunUser     string
	Privileged  bool
	Warnings    []string
	System      SystemInfo
	Business    []*Service
	// DockerContainers 仅 Linux 采集：通过 docker inspect 还原的容器配置
	DockerContainers []*DockerContainer
	SystemProcs      []*Service
	CronJobs         []CronJob
	Startups         []StartupItem
	PackPaths        []string
}

// SystemInfo 系统基本信息（定义在 common/sysinfo）
type SystemInfo = sysinfo.SystemInfo

type DiskInfo = sysinfo.DiskInfo

// Service 按程序归类的服务（同一程序的多个进程合并展示，分析结果在组内共享）
type Service struct {
	Name      string
	Kind      string
	Category  string
	Procs     []ProcInstance
	Resources []Resource
	Analysis  *Analysis
}

type ProcInstance struct {
	PID      int
	PPID     int
	ProcName string
	UID      string
	User     string
	Exe      string
	Cwd      string
	Cmdline  string
	Args     []string
	Ports    []ListenPort
	Remotes  []RemoteConn
}

// ListenPort / RemoteConn 定义在 common/netutil
type ListenPort = netutil.ListenPort

type RemoteConn = netutil.RemoteConn

// Resource 程序关联的资源路径
type Resource struct {
	Path  string
	Kind  string
	Note  string
	Pack  bool
	IsDir bool
}

// Analysis 程序专项分析结果
type Analysis struct {
	Kind       string
	JarConfigs []string
	Endpoints  []Endpoint
	Notes      []string
}

// Endpoint 配置中解析出的网络端点（数据库、中间件、第三方对接、反向代理等）
type Endpoint struct {
	Kind     string
	Name     string
	Host     string
	Port     string
	Detail   string
	Sources  []string
	Verified string
}

type CronJob struct {
	Name        string
	Source      string
	Kind        string
	Schedule    string
	Command     string
	User        string
	State       string
	Description string
	Category    string
}

type StartupItem struct {
	Name        string
	Kind        string
	Location    string
	User        string
	Command     string
	State       string
	Description string
	Category    string
}

// DockerContainer 是通过 docker inspect 还原出的容器配置（仅 Linux 扫描）
type DockerContainer struct {
	ID                string
	Name              string
	Image             string
	Status            string
	Created           string
	RestartPolicy     string
	NetworkMode       string
	Privileged        bool
	User              string
	WorkingDir        string
	Entrypoint        string
	Cmd               string
	Command           string
	ComposeProject    string
	ComposeService    string
	ComposeWorkingDir string
	ComposeFiles      []string
	Networks          []DockerNetwork
	Ports             []DockerPortMapping
	Mounts            []DockerMount
	Env               []DockerEnv
	Labels            []DockerKV
	Resources         []Resource
	Analysis          *Analysis
	rawEnv            []string
}

type DockerNetwork struct {
	Name    string
	IP      string
	Gateway string
}

type DockerPortMapping struct {
	ContainerPort string
	Proto         string
	HostIP        string
	HostPort      string
}

type DockerMount struct {
	Type        string
	Name        string
	Source      string
	Destination string
	RW          bool
}

type DockerEnv struct {
	Key       string
	Value     string
	Sensitive bool
}

type DockerKV struct {
	Key   string
	Value string
}
