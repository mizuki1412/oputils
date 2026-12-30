//go:build linux

package mod_sys_scan

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// shortcut: 仅通过 docker CLI（docker ps + docker inspect）读取本机 Docker 守护进程，非 root 且无 docker 组权限时会提示失败；Windows 不采集 Docker
func collectDockerContainers(warnings *[]string) []*DockerContainer {
	if _, err := exec.LookPath("docker"); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "ps", "-q").Output()
	if err != nil {
		if dockerDaemonLikelyPresent() {
			addWarning(warnings, "Docker 扫描失败（可能需要 root 或 docker 组权限）: "+dockerErrText(err))
		}
		return nil
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return nil
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel2()
	args := append([]string{"inspect"}, ids...)
	inspectOut, err := exec.CommandContext(ctx2, "docker", args...).Output()
	if err != nil && len(inspectOut) == 0 {
		addWarning(warnings, "docker inspect 失败: "+dockerErrText(err))
		return nil
	}
	containers, err := parseDockerInspectOutput(inspectOut)
	if err != nil {
		addWarning(warnings, "解析 docker inspect 输出失败: "+err.Error())
		return nil
	}
	return containers
}

func dockerDaemonLikelyPresent() bool {
	if strings.TrimSpace(os.Getenv("DOCKER_HOST")) != "" {
		return true
	}
	sockets := []string{"/var/run/docker.sock", "/run/docker.sock"}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		sockets = append(sockets, filepath.Join(home, ".docker", "run", "docker.sock"))
	}
	for _, p := range sockets {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func dockerErrText(err error) string {
	if ee, ok := err.(*exec.ExitError); ok {
		if msg := strings.TrimSpace(string(ee.Stderr)); msg != "" {
			lines := strings.Split(msg, "\n")
			return truncateRunes(strings.TrimSpace(lines[len(lines)-1]), 200)
		}
	}
	return err.Error()
}
