package mod_sys_scan

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readTarGz(t *testing.T, path string) (map[string]string, map[string]int) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	contents := map[string]string{}
	counts := map[string]int{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		counts[hdr.Name]++
		if hdr.Typeflag == tar.TypeReg {
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatalf("tar read: %v", err)
			}
			contents[hdr.Name] = string(b)
		}
	}
	return contents, counts
}

func TestReportAndPackRoundtrip(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "etc", "nginx", "nginx.conf")
	htmlDir := filepath.Join(dir, "html")
	indexPath := filepath.Join(htmlDir, "index.html")
	subPath := filepath.Join(htmlDir, "sub", "app.js")
	logPath := filepath.Join(dir, "access.log")
	writeTestFile(t, confPath, "events {}\n")
	writeTestFile(t, indexPath, "<h1>hello</h1>")
	writeTestFile(t, subPath, "console.log(1)")
	writeTestFile(t, logPath, "log")

	rep := &Report{
		GeneratedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local),
		Hostname:    "test-host",
		GOOS:        "linux",
		GOARCH:      "amd64",
		RunUser:     "root",
		Privileged:  true,
		Business: []*Service{
			{
				Name:     "nginx",
				Category: CategoryBusiness,
				Procs: []ProcInstance{{
					PID: 123, PPID: 1, UID: "0", User: "root", Exe: "/usr/sbin/nginx",
					Cwd: "/", Cmdline: "nginx -c /etc/nginx/nginx.conf",
					Ports: []ListenPort{{Proto: "tcp", Addr: "0.0.0.0:80", Port: "80"}},
				}},
				Resources: []Resource{
					{Path: confPath, Kind: "配置文件", Pack: true},
					{Path: htmlDir, Kind: "HTML/静态资源", Pack: true, IsDir: true},
					{Path: indexPath, Kind: "配置文件", Pack: true},
					{Path: logPath, Kind: "日志", Pack: false},
				},
			},
		},
		Startups: []StartupItem{{Name: "nginx", Kind: "systemd 服务", Location: "/etc/systemd/system/nginx.service", Category: CategoryBusiness}},
	}
	rep.PackPaths = collectPackPaths(rep)
	want := map[string]bool{filepath.Clean(confPath): true, filepath.Clean(htmlDir): true}
	if len(rep.PackPaths) != 2 {
		t.Fatalf("pack paths should prune child inside dir, got %v", rep.PackPaths)
	}
	for _, p := range rep.PackPaths {
		if !want[p] {
			t.Fatalf("unexpected pack path %q", p)
		}
	}

	md := RenderReport(rep)
	if !strings.Contains(md, packSectionHeading) {
		t.Fatalf("report missing pack section")
	}
	if !strings.Contains(md, "### 1. nginx") || !strings.Contains(md, "## 四、开机启动项") {
		t.Fatalf("report missing sections")
	}
	mdPath := filepath.Join(dir, "report.md")
	if err := os.WriteFile(mdPath, []byte(md), 0644); err != nil {
		t.Fatalf("write report: %v", err)
	}
	paths, err := parsePackPaths(mdPath)
	if err != nil {
		t.Fatalf("parse pack paths: %v", err)
	}
	if len(paths) != 2 {
		t.Fatalf("parsed pack paths got %v", paths)
	}

	tarPath := filepath.Join(dir, "bundle.tar.gz")
	// 刻意加入重复、嵌套与不存在路径，验证去重、裁剪与跳过
	packInputs := append([]string{}, paths...)
	packInputs = append(packInputs, indexPath, filepath.Join(dir, "not-exist.txt"))
	res, err := PackPaths(packInputs, tarPath)
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	if res.Files != 3 || res.Dirs < 1 {
		t.Fatalf("unexpected pack result: %+v", res)
	}
	if len(res.Warnings) != 1 {
		t.Fatalf("want 1 warning for missing path, got %v", res.Warnings)
	}
	contents, counts := readTarGz(t, tarPath)
	if contents[archiveName(confPath)] != "events {}\n" {
		t.Fatalf("conf content missing: keys=%v", mapKeys(contents))
	}
	if contents[archiveName(indexPath)] != "<h1>hello</h1>" {
		t.Fatalf("index content missing: keys=%v", mapKeys(contents))
	}
	if counts[archiveName(indexPath)] != 1 {
		t.Fatalf("index packed more than once: %d", counts[archiveName(indexPath)])
	}
	if contents[archiveName(subPath)] != "console.log(1)" {
		t.Fatalf("sub content missing: keys=%v", mapKeys(contents))
	}
	if _, ok := counts[archiveName(logPath)]; ok {
		t.Fatalf("log should not be packed")
	}
}

func mapKeys(m map[string]string) []string {
	var res []string
	for k := range m {
		res = append(res, k)
	}
	return res
}

func TestParsePackPathsStopsAtNextSection(t *testing.T) {
	dir := t.TempDir()
	mdPath := filepath.Join(dir, "report.md")
	content := "# report\n\n" + packSectionHeading + "\n\n- `/etc/a.conf`\n- `/opt/web dir`\n\n## 其他章节\n\n- `/should/not-pack`\n"
	if err := os.WriteFile(mdPath, []byte(content), 0644); err != nil {
		t.Fatalf("write md: %v", err)
	}
	paths, err := parsePackPaths(mdPath)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(paths) != 2 || paths[0] != "/etc/a.conf" || paths[1] != "/opt/web dir" {
		t.Fatalf("got paths %v", paths)
	}
}

func TestArchiveName(t *testing.T) {
	if got := archiveName("/etc/nginx/nginx.conf"); got != "etc/nginx/nginx.conf" {
		t.Fatalf("linux archive name got %q", got)
	}
}

func TestPackTopLevelSymlinkFollowsTarget(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real_html")
	writeTestFile(t, filepath.Join(realDir, "index.html"), "hello-symlink")
	linkDir := filepath.Join(dir, "html-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	tarPath := filepath.Join(dir, "symlink.tar.gz")
	res, err := PackPaths([]string{linkDir}, tarPath)
	if err != nil {
		t.Fatalf("pack symlink root: %v", err)
	}
	if res.Files != 1 {
		t.Fatalf("want 1 file followed through symlink, got %+v", res)
	}
	contents, _ := readTarGz(t, tarPath)
	key := strings.TrimSuffix(archiveName(linkDir), "/") + "/index.html"
	if contents[key] != "hello-symlink" {
		t.Fatalf("followed symlink content missing at %q: keys=%v", key, mapKeys(contents))
	}
}
