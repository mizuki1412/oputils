package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

type listenProc struct {
	pid             int
	name            string
	nameFromNetstat string
	exe             string
	cwd             string
	ports           []string
}

func XcCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "xc-check",
		Short: "汇总监听端口：按程序归类 pid、端口、执行文件和工作目录",
		Run: func(cmd *cobra.Command, args []string) {
			out, err := exec.Command("netstat", "-lntpu").CombinedOutput()
			if err != nil {
				fmt.Println("netstat -lntpu 执行失败:", err)
				return
			}
			procs := parseNetstat(string(out))
			if len(procs) == 0 {
				fmt.Println("未解析到进程，请用 root 执行（非 root 只能看到本用户进程）")
				return
			}

			groups := map[string][]*listenProc{}
			for _, p := range procs {
				// /proc/<pid>/exe、cwd 是软链，Readlink 等价于 ll /proc/<pid>/exe
				p.exe, _ = os.Readlink(fmt.Sprintf("/proc/%d/exe", p.pid))
				p.cwd, _ = os.Readlink(fmt.Sprintf("/proc/%d/cwd", p.pid))
				if p.exe == "" {
					p.exe = "?"
					p.name = p.nameFromNetstat
				} else {
					p.name = filepath.Base(p.exe)
				}
				if p.cwd == "" {
					p.cwd = "?"
				}
				groups[p.name] = append(groups[p.name], p)
			}

			names := make([]string, 0, len(groups))
			for name := range groups {
				names = append(names, name)
			}
			sort.Strings(names)

			var b strings.Builder
			b.WriteString("# xc-report\n\n")
			for _, name := range names {
				list := groups[name]
				sort.Slice(list, func(i, j int) bool { return list[i].pid < list[j].pid })
				fmt.Fprintf(&b, "## %s (%d 个进程)\n\n", name, len(list))
				for _, p := range list {
					fmt.Fprintf(&b, "- pid %d\n  - exe: `%s`\n  - cwd: `%s`\n", p.pid, p.exe, p.cwd)
					for _, port := range p.ports {
						fmt.Fprintf(&b, "  - %s\n", port)
					}
				}
				b.WriteString("\n")
			}

			if err := os.WriteFile("xc-report.md", []byte(b.String()), 0644); err != nil {
				fmt.Println("写入 xc-report.md 失败:", err)
				return
			}
			fmt.Println("已写入 xc-report.md")
		},
	}
}

// shortcut: 依赖 netstat(net-tools)；非 root 时其它进程的 PID 列为 "-"，会被跳过
func parseNetstat(out string) map[int]*listenProc {
	procs := map[int]*listenProc{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[0] == "Proto" || fields[0] == "Active" {
			continue
		}
		// PID/Program name 列形如 "1234/sshd: /usr/sbin/sshd -D"，程序名可能带空格
		pid, program := 0, ""
		for _, f := range fields[4:] {
			if i := strings.Index(f, "/"); i > 0 {
				if n, err := strconv.Atoi(f[:i]); err == nil {
					pid, program = n, f[i+1:]
					break
				}
			}
		}
		if pid == 0 {
			continue
		}
		p := procs[pid]
		if p == nil {
			p = &listenProc{pid: pid, nameFromNetstat: program}
			procs[pid] = p
		}
		p.ports = append(p.ports, fields[0]+" "+fields[3])
	}
	return procs
}
