//go:build windows

package mod_sys_scan

// Windows 场景不采集 Docker
func collectDockerContainers(_ *[]string) []*DockerContainer {
	return nil
}
