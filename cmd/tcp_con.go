package cmd

import (
	"github.com/example/go-ai-scaffold/pkg/cli"
	"github.com/example/go-ai-scaffold/pkg/service/configkit"
	"github.com/spf13/cobra"
	"net"
	"time"
)

func TcpConCmd() {
	tcpConnectCMD := &cobra.Command{
		Use: "tcp-con",
		Run: func(cmd *cobra.Command, args []string) {
			d := net.Dialer{Timeout: time.Duration(30) * time.Second}
			addr := configkit.GetString("addr")
			_, err := d.Dial("tcp", addr)
			if err != nil {
				println("connect error:", addr, err.Error())
			} else {
				println("connect success")
			}
		},
	}
	tcpConnectCMD.Flags().String("addr", "", "ip:port")
	cli.AddChildCMD(tcpConnectCMD)
}
