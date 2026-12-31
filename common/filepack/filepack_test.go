package filepack

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readArchive(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			out[hdr.Name] = string(b)
		}
	}
	return out
}

func TestPackDirectoryRecursively(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "app")
	writeFile(t, filepath.Join(root, "conf", "app.conf"), "conf\n")
	writeFile(t, filepath.Join(root, "lib", "a.so"), "lib\n")
	writeFile(t, filepath.Join(dir, "other.txt"), "other\n")

	out := filepath.Join(dir, "bundle.tar.gz")
	res, err := Pack([]string{root, filepath.Join(dir, "other.txt")}, out)
	if err != nil {
		t.Fatal(err)
	}
	if res.Files != 3 {
		t.Fatalf("应打包 3 个文件: %+v", res)
	}
	if res.ArchiveSize <= 0 {
		t.Fatalf("归档大小异常: %+v", res)
	}
	contents := readArchive(t, out)
	key := ArchiveName(root) + "/conf/app.conf"
	if contents[key] != "conf\n" {
		t.Fatalf("归档内容缺失 %q: %v", key, contents)
	}
	if contents[ArchiveName(filepath.Join(dir, "other.txt"))] != "other\n" {
		t.Fatalf("归档缺少独立文件: %v", contents)
	}
}

func TestPackSkipsMissingPathWithWarning(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "a")
	out := filepath.Join(dir, "b.tar.gz")
	res, err := Pack([]string{filepath.Join(dir, "a.txt"), filepath.Join(dir, "missing.txt")}, out)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 {
		t.Fatalf("缺失路径应产生 1 条提示: %+v", res.Warnings)
	}
}

func TestPackExcludesArchiveItself(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "a")
	// 归档文件放在被归档目录内，必须被排除，否则会把自身打进包里
	out := filepath.Join(dir, "bundle.tar.gz")
	if _, err := Pack([]string{dir}, out); err != nil {
		t.Fatal(err)
	}
	contents := readArchive(t, out)
	for name := range contents {
		if strings.HasSuffix(name, "bundle.tar.gz") {
			t.Fatalf("归档不应包含自身: %v", contents)
		}
	}
	if contents[ArchiveName(filepath.Join(dir, "a.txt"))] != "a" {
		t.Fatalf("归档缺少 a.txt: %v", contents)
	}
}

func TestWriteTarGzStreamsToWriter(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "hello")
	var buf strings.Builder
	res, err := WriteTarGz(&buf, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if res.Files != 1 {
		t.Fatalf("应打包 1 个文件: %+v", res)
	}
	if buf.Len() == 0 {
		t.Fatal("归档流不应为空")
	}
}

func TestArchiveNameStripsDriveAndLeadingSlash(t *testing.T) {
	if got := ArchiveName("/etc/nginx/nginx.conf"); got != "etc/nginx/nginx.conf" {
		t.Fatalf("linux 归档名错误: %q", got)
	}
	if got := ArchiveName(`C:\data\app`); got != "C/data/app" {
		t.Fatalf("windows 归档名错误: %q", got)
	}
}

func TestDefaultArchivePathIsNotEmpty(t *testing.T) {
	p := DefaultArchivePath()
	if !strings.HasSuffix(p, ".tar.gz") {
		t.Fatalf("默认归档名异常: %q", p)
	}
}
