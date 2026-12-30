//go:build linux

package platform

import (
	"os"
	"os/user"
	"strings"
)

// IsPrivileged 判断当前是否以 root 运行。
func IsPrivileged() bool {
	return os.Geteuid() == 0
}

var userCache = map[string]string{}

// LookupUsername 把 uid 映射为用户名，失败时返回 uid 本身。
func LookupUsername(uid string) string {
	if v, ok := userCache[uid]; ok {
		return v
	}
	name := uid
	if u, err := user.LookupId(uid); err == nil && u.Username != "" {
		name = u.Username
	}
	userCache[uid] = name
	return name
}

// DecodeOutput 解码本机命令输出；Linux 下通常为 UTF-8，仅去 BOM。
func DecodeOutput(b []byte) string {
	return strings.TrimPrefix(string(b), "\ufeff")
}
