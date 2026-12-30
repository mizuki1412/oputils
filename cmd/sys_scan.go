package cmd

import (
	"github.com/spf13/cobra"
	"oputils/mod_sys_scan"
)

func SysScanCmd() *cobra.Command {
	sysScanCmd := &cobra.Command{
		Use:   "sys-scan",
		Short: "扫描系统业务程序、资源路径、定时任务、开机启动项与系统信息，输出 Markdown 报告并可按报告打包资源",
		Long: "扫描 Linux/Windows 服务器：监听中的业务程序（uid、工作目录、端口、可执行文件、启动命令）、" +
			"nginx/java 等程序的关联资源（配置、HTML、JAR 内配置、数据库/第三方对接端点、存活 TCP 连接印证）、" +
			"定时任务、开机启动项与系统基本信息，输出 Markdown 报告；--pack 可按报告中的资源清单打包 tar.gz",
		Run: func(cmd *cobra.Command, args []string) {
			mod_sys_scan.Run()
		},
	}
	sysScanCmd.Flags().StringP("out", "o", "sys-scan-report.md", "Markdown 报告输出路径")
	sysScanCmd.Flags().Bool("pack", false, "扫描并生成报告后，按报告中的资源清单打包 tar.gz")
	sysScanCmd.Flags().String("pack-from", "", "不执行扫描，直接读取已有报告的“打包资源清单”打包 tar.gz")
	sysScanCmd.Flags().String("tar", "", "tar.gz 输出路径（默认 sys-scan-<主机名>-<时间>.tar.gz）")
	return sysScanCmd
}
