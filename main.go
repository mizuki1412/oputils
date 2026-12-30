package main

import (
	"github.com/mizuki1412/go-frame/pkg/cli"
	"github.com/spf13/cobra"
	"oputils/cmd"
)

func main() {
	cli.RootCMD(&cobra.Command{
		Use: "main",
		Run: func(cmd *cobra.Command, args []string) {

		},
	})
	cli.AddChildCMD(cmd.WasterCmd())
	cli.AddChildCMD(cmd.UploadServerCmd())
	cli.AddChildCMD(cmd.UploadClientCmd())
	cli.AddChildCMD(cmd.CodeLineCmd())
	cli.AddChildCMD(cmd.SysScanCmd())
	cli.AddChildCMD(cmd.AgentCmd())
	cli.AddChildCMD(cmd.MockCenterCmd())
	cli.Execute()
}
