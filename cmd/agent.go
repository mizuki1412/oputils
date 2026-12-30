package cmd

import (
	"context"

	"github.com/spf13/cobra"
	"oputils/mod_agent"
	"oputils/mod_sys_scan"
)

func AgentCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "agent",
		Short: "运维终端代理：主动连接运维中心，接收签名指令并按本地白名单执行动作，按巡检计划探活上报",
		Long: "运维终端代理：读取 config.yaml 的 agent 节点，通过 wss 主动外连运维中心；" +
			"中心只能下发结构化动作名与参数，终端按本地动作注册表、deny_actions 与 allowed_writes 白名单裁决；" +
			"巡检计划由中心下发、终端本地调度并缓存结果上报",
		Run: func(cmd *cobra.Command, args []string) {
			mod_agent.Run(mod_agent.RunOptions{
				ScanSys: func(ctx context.Context) ([]byte, error) {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					rep := mod_sys_scan.Scan()
					return []byte(mod_sys_scan.RenderReport(rep)), nil
				},
			})
		},
	}
}
