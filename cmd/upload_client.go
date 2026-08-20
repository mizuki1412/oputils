package cmd

import (
	"github.com/spf13/cobra"
	"oputils/mod_uploader"
)

func UploadClientCmd() *cobra.Command {
	uploadClientCmd := &cobra.Command{
		Use:     "upload-client [通配符路径]...",
		Short:   "上传文件，支持通配符，如 './*.sql'，目标为nginx或upload-server",
		Example: "oputils upload-client './*.sql' --url http://192.168.1.10:8080/upload",
		Args:    cobra.MinimumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			mod_uploader.RunClient(args)
		},
	}
	uploadClientCmd.Flags().String("url", "http://127.0.0.1:18080/upload", "上传目标地址（nginx或upload-server）")
	return uploadClientCmd
}
