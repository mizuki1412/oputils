package sysinfo

import (
	"errors"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
)

// MemoryStat 实时内存统计。
type MemoryStat struct {
	Total       uint64
	Available   uint64
	Used        uint64
	UsedPercent float64
}

// Collect 采集主机基本信息；单项失败写入 warnings 后继续。
func Collect() (SystemInfo, []string) {
	var warnings []string
	var si SystemInfo
	info, err := host.Info()
	if err != nil {
		warnings = append(warnings, "读取系统信息失败: "+err.Error())
	} else {
		si.Hostname = info.Hostname
		si.KernelVersion = info.KernelVersion
		si.OSName = platformOSName(info)
		si.UptimeSeconds = info.Uptime
	}
	if si.Hostname == "" {
		si.Hostname, _ = os.Hostname()
	}
	if si.OSName == "" {
		si.OSName = runtime.GOOS
	}

	if vals, err := cpu.Info(); err == nil && len(vals) > 0 {
		si.CPUModel = strings.TrimSpace(vals[0].ModelName)
		if si.CPUModel == "" {
			si.CPUModel = strings.TrimSpace(vals[0].Model)
		}
	}
	if n, err := cpu.Counts(true); err == nil && n > 0 {
		si.CPUPhysical = n
	}
	if n, err := cpu.Counts(false); err == nil && n > 0 {
		si.CPULogical = n
	}
	if si.CPULogical == 0 {
		si.CPULogical = runtime.NumCPU()
	}
	if pct, err := cpu.Percent(800*time.Millisecond, false); err == nil && len(pct) > 0 {
		si.CPUPercent = pct[0]
	}

	if mi, err := mem.VirtualMemory(); err == nil {
		si.MemTotal = mi.Total
		si.MemUsed = mi.Used
		si.MemAvailable = mi.Available
		si.MemPercent = mi.UsedPercent
	} else {
		warnings = append(warnings, "读取内存信息失败: "+err.Error())
	}
	if sw, err := mem.SwapMemory(); err == nil {
		si.SwapTotal = sw.Total
		si.SwapUsed = sw.Used
	}

	si.LoadAvg = platformLoadAvg()
	si.Disks = collectDisks(&warnings)
	return si, warnings
}

// Memory 读取当前内存使用情况（与 Collect 同一口径）。
func Memory() (MemoryStat, error) {
	info, err := mem.VirtualMemory()
	if err != nil {
		return MemoryStat{}, err
	}
	return MemoryStat{
		Total:       info.Total,
		Available:   info.Available,
		Used:        info.Used,
		UsedPercent: info.UsedPercent,
	}, nil
}

// CPUPercent 采样 interval 时间内的总 CPU 使用率。
func CPUPercent(interval time.Duration) (float64, error) {
	pct, err := cpu.Percent(interval, false)
	if err != nil {
		return 0, err
	}
	if len(pct) == 0 {
		return 0, errors.New("cpu.Percent 未返回数据")
	}
	return pct[0], nil
}

var pseudoFSTypes = map[string]bool{
	"tmpfs": true, "devtmpfs": true, "devpts": true, "proc": true, "sysfs": true,
	"cgroup": true, "cgroup2": true, "squashfs": true, "nsfs": true,
	"securityfs": true, "debugfs": true, "tracefs": true, "pstore": true,
	"efivarfs": true, "autofs": true, "mqueue": true, "hugetlbfs": true,
	"fusectl": true, "configfs": true, "binfmt_misc": true, "rpc_pipefs": true,
	"fuse.gvfsd-fuse": true, "fuse.portal": true, "selinuxfs": true, "bpf": true,
	"ramfs": true, "overlay": true,
}

func collectDisks(warnings *[]string) []DiskInfo {
	parts, err := disk.Partitions(false)
	if err != nil {
		*warnings = append(*warnings, "读取磁盘分区失败: "+err.Error())
	}
	seen := map[string]bool{}
	var disks []DiskInfo
	for _, p := range parts {
		if pseudoFSTypes[strings.ToLower(p.Fstype)] {
			continue
		}
		if p.Mountpoint == "/dev" || p.Mountpoint == "/proc" || p.Mountpoint == "/sys" || p.Mountpoint == "/run" {
			continue
		}
		if seen[p.Mountpoint] {
			continue
		}
		u, err := disk.Usage(p.Mountpoint)
		if err != nil || u == nil || u.Total == 0 {
			continue
		}
		seen[p.Mountpoint] = true
		disks = append(disks, DiskInfo{
			Device:      p.Device,
			Mount:       p.Mountpoint,
			FSType:      p.Fstype,
			Total:       u.Total,
			Used:        u.Used,
			Free:        u.Free,
			UsedPercent: u.UsedPercent,
		})
	}
	if len(disks) == 0 {
		mount := "/"
		if runtime.GOOS == "windows" {
			mount = os.Getenv("SystemDrive") + `\`
		}
		if u, err := disk.Usage(mount); err == nil && u != nil && u.Total > 0 {
			disks = append(disks, DiskInfo{
				Device:      mount,
				Mount:       mount,
				FSType:      "",
				Total:       u.Total,
				Used:        u.Used,
				Free:        u.Free,
				UsedPercent: u.UsedPercent,
			})
		}
	}
	sort.Slice(disks, func(i, j int) bool { return disks[i].Mount < disks[j].Mount })
	return disks
}
