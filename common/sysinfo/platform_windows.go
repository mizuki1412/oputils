//go:build windows

package sysinfo

import (
	"strings"

	"github.com/shirou/gopsutil/v4/host"
)

func platformOSName(info *host.InfoStat) string {
	name := strings.TrimSpace(info.Platform)
	ver := strings.TrimSpace(info.PlatformVersion)
	if name == "" {
		name = "Windows"
	}
	if ver != "" && !strings.Contains(name, ver) {
		name = strings.TrimSpace(name + " " + ver)
	}
	return name
}

func platformLoadAvg() string {
	return ""
}
