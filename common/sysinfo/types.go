package sysinfo

// SystemInfo 系统基本信息。
type SystemInfo struct {
	OSName        string
	KernelVersion string
	Hostname      string
	CPUModel      string
	CPUPhysical   int
	CPULogical    int
	CPUPercent    float64
	MemTotal      uint64
	MemUsed       uint64
	MemAvailable  uint64
	MemPercent    float64
	SwapTotal     uint64
	SwapUsed      uint64
	UptimeSeconds uint64
	LoadAvg       string
	Disks         []DiskInfo
}

// DiskInfo 单个磁盘分区信息。
type DiskInfo struct {
	Device      string
	Mount       string
	FSType      string
	Total       uint64
	Used        uint64
	Free        uint64
	UsedPercent float64
}
