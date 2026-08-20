package cmd

import (
	"github.com/spf13/cobra"
	"oputils/mod_uploader"
)

func UploadServerCmd() *cobra.Command {
	uploadServerCmd := &cobra.Command{
		Use:     "upload-server",
		Short:   "启动文件接收服务(gin)，提供POST /upload接口接收任意文件",
		Example: "oputils upload-server --path /data/uploads --port 18080",
		Run: func(cmd *cobra.Command, args []string) {
			mod_uploader.RunServer()
		},
	}
	uploadServerCmd.Flags().String("path", "", "存放文件的目录（必填，不存在会自动创建）")
	uploadServerCmd.Flags().String("port", "18080", "监听端口")
	return uploadServerCmd
}
