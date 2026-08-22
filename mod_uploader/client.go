package mod_uploader

import (
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/example/go-ai-scaffold/pkg/service/configkit"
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
	for i, f := range files {
		fmt.Printf("(%d/%d) %s\n", i+1, len(files), filepath.Base(f))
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

// progressReader 统计已读字节数，供进度输出
type progressReader struct {
	r io.Reader
	n int64
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	atomic.AddInt64(&p.n, int64(n))
	return n, err
}

// humanSize 可读的字节数
func humanSize(n float64) string {
	switch {
	case n >= 1024*1024*1024:
		return fmt.Sprintf("%.2fGB", n/1024/1024/1024)
	case n >= 1024*1024:
		return fmt.Sprintf("%.1fMB", n/1024/1024)
	case n >= 1024:
		return fmt.Sprintf("%.1fKB", n/1024)
	default:
		return fmt.Sprintf("%.0fB", n)
	}
}

// uploadOne 以流式multipart上传单个文件，不把整个文件读进内存；传输中每3秒输出一次进度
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

	name := filepath.Base(path)
	total := info.Size()
	reader := &progressReader{r: file}
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		start := time.Now()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				n := atomic.LoadInt64(&reader.n)
				pct := 0.0
				if total > 0 {
					pct = float64(n) / float64(total) * 100
				}
				cost := time.Since(start).Seconds()
				speed := 0.0
				if cost > 0 {
					speed = float64(n) / 1024 / 1024 / cost
				}
				fmt.Printf("[进度] %s %s/%s (%.1f%%) 均速: %.1f MB/s\n", name, humanSize(float64(n)), humanSize(float64(total)), pct, speed)
			}
		}
	}()

	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)
	go func() {
		part, err := writer.CreateFormFile("file", name)
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, reader); err != nil {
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
		speed = float64(total) / 1024 / 1024 / cost
	}
	fmt.Printf("[成功] %s size: %s cost: %.2fs speed: %.2f MB/s\n", name, humanSize(float64(total)), cost, speed)
	return nil
}
