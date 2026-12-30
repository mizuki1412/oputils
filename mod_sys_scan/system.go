package mod_sys_scan

import (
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

func collectSystemInfo(warnings *[]string) SystemInfo {
	var si SystemInfo
	info, err := host.Info()
	if err != nil {
		addWarning(warnings, "读取系统信息失败: "+err.Error())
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
		addWarning(warnings, "读取内存信息失败: "+err.Error())
	}
	if sw, err := mem.SwapMemory(); err == nil {
		si.SwapTotal = sw.Total
		si.SwapUsed = sw.Used
	}

	si.LoadAvg = platformLoadAvg()
	si.Disks = collectDisks(warnings)
	return si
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
		addWarning(warnings, "读取磁盘分区失败: "+err.Error())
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
