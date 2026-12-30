package format

import (
	"fmt"
	"strings"

	"github.com/mizuki1412/go-frame/pkg/class"
)

// Bytes 把字节数格式化为易读文本，如 "1.50 GB"。
func Bytes(n uint64) string {
	switch {
	case n >= 1<<40:
		return fmt.Sprintf("%.2f TB", float64(n)/float64(1<<40))
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(n)/float64(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// Percent 格式化百分比，保留两位小数并带 % 号。
func Percent(f float64) string {
	return fmt.Sprintf("%.2f%%", f)
}

// Number 保留两位小数（不带 % 号），与原 waster 使用的 Decimal 舍入口径一致。
func Number(f float64) string {
	return class.NewDecimal(f).Round(2).Decimal.String()
}

// Uptime 把秒数格式化为 "N 天 N 小时 N 分钟"。
func Uptime(sec uint64) string {
	if sec == 0 {
		return "-"
	}
	days := sec / 86400
	sec %= 86400
	hours := sec / 3600
	sec %= 3600
	mins := sec / 60
	sec %= 60
	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%d 天", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%d 小时", hours))
	}
	if mins > 0 {
		parts = append(parts, fmt.Sprintf("%d 分钟", mins))
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%d 秒", sec))
	}
	return strings.Join(parts, " ")
}
