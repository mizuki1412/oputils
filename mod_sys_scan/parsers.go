package mod_sys_scan

import "strings"

// parseCronContent 解析 crontab 文件内容；withUser=true 表示系统 crontab（含 user 列，如 /etc/crontab、/etc/cron.d）
func parseCronContent(content, source, defaultUser string, withUser bool, category string) []CronJob {
	var jobs []CronJob
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") || isCronEnvLine(line) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		var schedule, user, cmd string
		if strings.HasPrefix(fields[0], "@") {
			schedule = fields[0]
			if withUser {
				if len(fields) < 3 {
					continue
				}
				user = fields[1]
				cmd = strings.Join(fields[2:], " ")
			} else {
				if len(fields) < 2 {
					continue
				}
				user = defaultUser
				cmd = strings.Join(fields[1:], " ")
			}
		} else {
			if len(fields) < 6 {
				continue
			}
			schedule = strings.Join(fields[:5], " ")
			if withUser {
				if len(fields) < 7 {
					continue
				}
				user = fields[5]
				cmd = strings.Join(fields[6:], " ")
			} else {
				user = defaultUser
				cmd = strings.Join(fields[5:], " ")
			}
		}
		if user == "" {
			user = defaultUser
		}
		if cmd == "" {
			continue
		}
		jobs = append(jobs, CronJob{
			Source:   source,
			Kind:     "cron",
			Schedule: schedule,
			Command:  cmd,
			User:     user,
			Category: category,
		})
	}
	return jobs
}

func isCronEnvLine(line string) bool {
	i := strings.Index(line, "=")
	if i <= 0 {
		return false
	}
	name := strings.TrimSpace(line[:i])
	if name == "" {
		return false
	}
	for _, r := range name {
		if !(r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

// parseAnacronContent 解析 /etc/anacrontab：period delay job-id command
func parseAnacronContent(content, source, category string) []CronJob {
	var jobs []CronJob
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") || isCronEnvLine(line) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		jobs = append(jobs, CronJob{
			Name:        fields[2],
			Source:      source,
			Kind:        "anacron",
			Schedule:    "周期 " + fields[0] + " 天，延迟 " + fields[1] + " 分钟",
			Command:     strings.Join(fields[3:], " "),
			User:        "root",
			Description: "anacron 周期任务",
			Category:    category,
		})
	}
	return jobs
}

type iniFile struct {
	sections map[string][][2]string
}

func parseIni(content string) *iniFile {
	f := &iniFile{sections: map[string][][2]string{}}
	section := ""
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		i := strings.Index(line, "=")
		if i <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:i])
		val := strings.TrimSpace(line[i+1:])
		if key == "" {
			continue
		}
		f.sections[section] = append(f.sections[section], [2]string{key, val})
	}
	return f
}

func (f *iniFile) first(section, key string) string {
	for _, kv := range f.sections[section] {
		if kv[0] == key {
			return kv[1]
		}
	}
	return ""
}

func (f *iniFile) all(section, key string) []string {
	var res []string
	for _, kv := range f.sections[section] {
		if kv[0] == key {
			res = append(res, kv[1])
		}
	}
	return res
}

// systemdExecStart 按 systemd 语义合并 ExecStart：空值会清空前序定义
func systemdExecStart(f *iniFile) string {
	var cmds []string
	for _, kv := range f.sections["Service"] {
		if kv[0] != "ExecStart" {
			continue
		}
		v := strings.TrimSpace(kv[1])
		if v == "" {
			cmds = nil
			continue
		}
		cmds = append(cmds, v)
	}
	return strings.Join(cmds, " ; ")
}

func systemdTimerSchedule(f *iniFile) string {
	var parts []string
	for _, kv := range f.sections["Timer"] {
		if kv[0] == "OnCalendar" && strings.TrimSpace(kv[1]) != "" {
			parts = append(parts, strings.TrimSpace(kv[1]))
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, " ; ")
	}
	for _, key := range []string{"OnBootSec", "OnStartupSec", "OnUnitActiveSec", "OnUnitInactiveSec"} {
		for _, kv := range f.sections["Timer"] {
			if kv[0] == key && strings.TrimSpace(kv[1]) != "" {
				parts = append(parts, key+"="+strings.TrimSpace(kv[1]))
			}
		}
	}
	return strings.Join(parts, " ; ")
}
