package cmd

import (
	"fmt"

	"github.com/mizuki1412/go-frame/pkg/service/configkit"
	"github.com/mizuki1412/go-frame/pkg/service/logkit"
	"github.com/spf13/cobra"
	"oputils/mod_agent"
)

func MockCenterCmd() *cobra.Command {
	mockCenterCmd := &cobra.Command{
		Use:     "mock-center",
		Short:   "本地 mock 运维中心：提供 wss 接入、签名指令下发与巡检计划推送，用于 agent 本地联调",
		Example: "oputils mock-center --addr 127.0.0.1:18090 --token dev-token --key mock-center-key.pem",
		Run: func(cmd *cobra.Command, args []string) {
			err := mod_agent.RunMockCenter(mod_agent.RunMockCenterOptions{
				Addr:            configkit.GetString("addr", "127.0.0.1:18090"),
				Token:           configkit.GetString("token", "dev-token"),
				KeyPath:         configkit.GetString("key", "mock-center-key.pem"),
				HeartbeatS:      configkit.GetInt("heartbeat", 20),
				ReportIntervalS: configkit.GetInt("report-interval", 30),
				Demo:            configkit.GetBool("demo", true),
			})
			if err != nil {
				logkit.Error(fmt.Sprintf("mock 中心退出: %v", err))
			}
		},
	}
	mockCenterCmd.Flags().String("addr", "127.0.0.1:18090", "监听地址")
	mockCenterCmd.Flags().String("token", "dev-token", "终端接入 token")
	mockCenterCmd.Flags().String("key", "mock-center-key.pem", "中心 Ed25519 私钥文件（不存在自动生成，公钥写入 <key>.pub）")
	mockCenterCmd.Flags().Int("heartbeat", 20, "welcome 下发给终端的心跳周期/秒")
	mockCenterCmd.Flags().Int("report-interval", 30, "welcome 下发给终端的探活上报周期/秒")
	mockCenterCmd.Flags().Bool("demo", true, "节点上线后自动执行一套示例指令并打印终端返回结果")
	return mockCenterCmd
}
