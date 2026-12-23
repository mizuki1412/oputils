package cmd

import (
	"github.com/spf13/cobra"
	"oputils/mod_waster"
)

func WasterCmd() *cobra.Command {
	wasterCMD := &cobra.Command{
		Use:  "waster",
		Long: "不传 --cpu/--mem 时自动增压：内存使用率保持在 62% 以上（可用内存过低时释放），cpu 自适应保持在 50% 以上；在 yml 的 waster.db 下配置数据库连接后，会自动准备测试库并周期读写",
		Run: func(cmd *cobra.Command, args []string) {
			mod_waster.Run()
			select {}
		},
	}
	wasterCMD.Flags().Int("cpu", 0, "设定要增加的cpu%")
	wasterCMD.Flags().Int("mem", 0, "设定要增加的内存/MB")
	wasterCMD.Flags().Int("ssize", 0, "增加的GB")
	wasterCMD.Flags().String("spath", "", "生成的filename")
	return wasterCMD
}
