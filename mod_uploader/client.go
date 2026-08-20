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

	"github.com/mizuki1412/go-core-kit/v2/service/configkit"
)

// RunClient 上传文件：args 为一个或多个通配符路径，如 './*.sql'
// --url 上传目标地址（nginx 或 upload-server 的地址）
func RunClient(args []string) {
	url := configkit.GetString("url", "http://127.0.0.1:18080/upload")
	var files []string
	for _, pattern := range args {
		files = append(files, globFiles(pattern)...)
	}
	if len(files) == 0 {
		fmt.Println("没有待上传的文件")
		return
	}
	fmt.Printf("目标: %s 待上传: %d 个文件\n", url, len(files))
	client := &http.Client{}
	var fail int
	for _, f := range files {
		if err := uploadOne(client, url, f); err != nil {
			fail++
			fmt.Printf("[失败] %s: %s\n", f, err.Error())
		}
	}
	fmt.Printf("完成: 成功 %d 失败 %d\n", len(files)-fail, fail)
	if fail > 0 {
		os.Exit(1)
	}
}

// globFiles 解析通配符（/分隔符在Windows下同样支持）
func globFiles(pattern string) []string {
	matches, err := filepath.Glob(pattern)
	if err != nil {
		fmt.Printf("通配符错误: %s: %s\n", pattern, err.Error())
		return nil
	}
	if len(matches) == 0 {
		fmt.Printf("未匹配到文件: %s\n", pattern)
	}
	return matches
}

// uploadOne 以流式multipart上传单个文件，不把整个文件读进内存
func uploadOne(client *http.Client, url, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("是目录，跳过")
	}

	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)
	go func() {
		part, err := writer.CreateFormFile("file", filepath.Base(path))
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, file); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = writer.Close()
		_ = pw.Close()
	}()

	req, err := http.NewRequest(http.MethodPost, url, pr)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())

	start := time.Now()
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("http %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	cost := time.Since(start).Seconds()
	speed := 0.0
	if cost > 0 {
		speed = float64(info.Size()) / 1024 / 1024 / cost
	}
	fmt.Printf("[成功] %s size: %d cost: %.2fs speed: %.2f MB/s\n", filepath.Base(path), info.Size(), cost, speed)
	return nil
}
