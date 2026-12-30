package platform

import (
	"os"
	"os/user"
)

// CurrentUserName 返回当前执行用户，取不到时回退环境变量。
func CurrentUserName() string {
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
