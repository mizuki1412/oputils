//go:build linux

package sysinfo

import (
	"fmt"
	"os"
	"strings"

	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
)

func platformOSName(info *host.InfoStat) string {
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				v := strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"'`)
				if v != "" {
					return v
				}
			}
		}
	}
	name := strings.TrimSpace(info.Platform)
	if v := strings.TrimSpace(info.PlatformVersion); v != "" {
		name = strings.TrimSpace(name + " " + v)
	}
	return name
}

func platformLoadAvg() string {
	avg, err := load.Avg()
	if err != nil || avg == nil {
		return ""
	}
	return fmt.Sprintf("%.2f %.2f %.2f", avg.Load1, avg.Load5, avg.Load15)
}
