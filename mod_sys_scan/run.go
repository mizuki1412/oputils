package mod_sys_scan

import (
	"fmt"
	"os"

	"github.com/mizuki1412/go-frame/pkg/service/configkit"
)

// Run 是 sys-scan 命令入口：扫描生成 Markdown 报告，可选按报告打包资源
func Run() {
	out := configkit.GetString("out", "sys-scan-report.md")
	if out == "" {
		out = "sys-scan-report.md"
	}
	pack := configkit.GetBool("pack", false)
	packFrom := configkit.GetString("pack-from", "")
	tarPath := configkit.GetString("tar", "")

	if packFrom != "" {
		if err := PackFromMarkdown(packFrom, tarPath); err != nil {
			fmt.Printf("打包失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	fmt.Println("开始扫描系统，正在收集系统信息与监听服务...")
	rep := Scan()
	md := RenderReport(rep)
	if err := os.WriteFile(out, []byte(md), 0644); err != nil {
		fmt.Printf("写入报告失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("报告已写入: %s\n", out)
	if len(rep.DockerContainers) > 0 {
		fmt.Printf("业务程序 %d 个，Docker 容器 %d 个，系统监听服务 %d 个，定时任务 %d 项，开机启动项 %d 项\n",
			len(rep.Business), len(rep.DockerContainers), len(rep.SystemProcs), len(rep.CronJobs), len(rep.Startups))
	} else {
		fmt.Printf("业务程序 %d 个，系统监听服务 %d 个，定时任务 %d 项，开机启动项 %d 项\n",
			len(rep.Business), len(rep.SystemProcs), len(rep.CronJobs), len(rep.Startups))
	}
	for _, w := range rep.Warnings {
		fmt.Printf("注意: %s\n", w)
	}
	if pack {
		if err := PackFromMarkdown(out, tarPath); err != nil {
			fmt.Printf("打包失败: %v\n", err)
			os.Exit(1)
		}
	}
}
