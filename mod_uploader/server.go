package mod_uploader

import (
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/example/go-ai-scaffold/pkg/service/configkit"
	"github.com/example/go-ai-scaffold/pkg/service/logkit"
	"github.com/gin-gonic/gin"
)

// RunServer 启动文件接收服务：提供一个 POST /upload 接口，接收任意文件
// --path 存放目录（必填）  --port 监听端口
// 采用MultipartReader流式落盘：数据从网络直接写进目标文件，单次写盘，不产生临时文件，支持超大文件
func RunServer() {
	dir := configkit.GetString("path")
	if dir == "" {
		panic("必须指定存放文件的目录：--path")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		panic(fmt.Sprintf("创建存放目录失败: %s", err.Error()))
	}
	port := configkit.GetString("port", "18080")

	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())

	r.POST("/upload", func(c *gin.Context) {
		mr, err := c.Request.MultipartReader()
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"code": 1, "msg": "Content-Type必须是multipart/form-data: " + err.Error()})
			return
		}
		var dstPath string
		var size int64
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"code": 1, "msg": "读取multipart失败: " + err.Error()})
				return
			}
			// 只保存第一个file字段，其余字段丢弃
			if part.FormName() != "file" || dstPath != "" {
				_, _ = io.Copy(io.Discard, part)
				continue
			}
			dst := filepath.Join(dir, safeName(part.FileName()))
			n, err := savePart(dst, part)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"code": 1, "msg": "保存失败: " + err.Error()})
				return
			}
			dstPath = dst
			size = n
		}
		if dstPath == "" {
			c.JSON(http.StatusBadRequest, gin.H{"code": 1, "msg": "缺少multipart文件字段file"})
			return
		}
		logkit.Info(fmt.Sprintf("接收文件: %s size: %d", dstPath, size))
		c.JSON(http.StatusOK, gin.H{
			"code": 0,
			"msg":  "ok",
			"data": gin.H{"path": dstPath, "size": size},
		})
	})

	addr := ":" + port
	logkit.Info(fmt.Sprintf("upload server 已启动 %s 存放目录: %s", addr, dir))
	if err := r.Run(addr); err != nil {
		panic(err.Error())
	}
}

// savePart 流式写盘；失败时删除写了一半的文件
func savePart(dst string, part *multipart.Part) (int64, error) {
	f, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, part)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
		return 0, err
	}
	return n, nil
}

// safeName 防路径穿越，只保留文件名本身
func safeName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "" || name == "." || name == "/" || name == `\` {
		return fmt.Sprintf("upload_%d.tmp", time.Now().UnixMilli())
	}
	return name
}
