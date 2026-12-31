package mod_agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileAccessResolveRejectsOutsideRoot(t *testing.T) {
	root := t.TempDir()
	access := NewFileAccess([]string{root})
	if !access.Enabled() {
		t.Fatal("配置根目录后应启用文件访问")
	}
	inside := filepath.Join(root, "a.txt")
	if _, err := access.Resolve("", inside); err != nil {
		t.Fatalf("根目录内的路径应通过: %v", err)
	}
	if _, err := access.Resolve("", filepath.Join(root, "..", "outside.txt")); err == nil {
		t.Fatal("根目录外的路径应被拒绝")
	}
	// 相对路径以工作目录为基准解析
	if _, err := access.Resolve(root, "b.txt"); err != nil {
		t.Fatalf("相对路径应按 base 解析: %v", err)
	}
	empty := NewFileAccess(nil)
	if _, err := empty.Resolve("", inside); err == nil {
		t.Fatal("未配置根目录时应拒绝所有路径")
	}
}

func TestFileAccessResolveRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(target, []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("当前平台不支持软链: %v", err)
	}
	access := NewFileAccess([]string{root})
	if _, err := access.Resolve("", link); err == nil {
		t.Fatal("指向根目录外的软链应被拒绝")
	}
}

func TestFileListActionReturnsEntries(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	access := NewFileAccess([]string{root})
	registry, err := BuildRegistry(&ActionEnv{NodeID: "n1", StateDir: t.TempDir(), FileAccess: access})
	if err != nil {
		t.Fatal(err)
	}
	action, ok := registry.Get(ActionFileList)
	if !ok {
		t.Fatal("缺少 file.list 动作")
	}
	params, err := action.Validate(json.RawMessage(`{"path":` + jsonStr(root) + `}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := action.Run(t.Context(), &ActionEnv{FileAccess: access}, params)
	if err != nil {
		t.Fatalf("file.list 执行失败: %v", err)
	}
	list, ok := res.(FileListResult)
	if !ok {
		t.Fatalf("file.list 返回类型异常: %T", res)
	}
	if list.Total != 2 {
		t.Fatalf("应返回 2 个条目: %+v", list)
	}
	// 非递归时只列直接子项
	params2, err := action.Validate(json.RawMessage(`{"path":` + jsonStr(root) + `,"recursive":true}`))
	if err != nil {
		t.Fatal(err)
	}
	res2, err := action.Run(t.Context(), &ActionEnv{FileAccess: access}, params2)
	if err != nil {
		t.Fatal(err)
	}
	if res2.(FileListResult).Total != 3 {
		t.Fatalf("递归应返回 3 个条目: %+v", res2)
	}
}

func TestFileListActionRejectsFilePath(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "a.txt")
	if err := os.WriteFile(f, []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	access := NewFileAccess([]string{root})
	registry, err := BuildRegistry(&ActionEnv{NodeID: "n1", StateDir: t.TempDir(), FileAccess: access})
	if err != nil {
		t.Fatal(err)
	}
	action, _ := registry.Get(ActionFileList)
	params, err := action.Validate(json.RawMessage(`{"path":` + jsonStr(f) + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := action.Run(t.Context(), &ActionEnv{FileAccess: access}, params); err == nil {
		t.Fatal("对文件路径执行 file.list 应失败")
	}
}

func TestFileActionsNotRegisteredWithoutRoots(t *testing.T) {
	registry, err := BuildRegistry(&ActionEnv{NodeID: "n1", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ActionFileList, ActionFilePull, ActionFilePush} {
		if _, ok := registry.Get(name); ok {
			t.Fatalf("未配置 file_roots 时不应注册 %s", name)
		}
	}
}

func TestFilePushRequiresPathsWhitelist(t *testing.T) {
	root := t.TempDir()
	access := NewFileAccess([]string{root})
	registry, err := BuildRegistry(&ActionEnv{NodeID: "n1", StateDir: t.TempDir(), FileAccess: access})
	if err != nil {
		t.Fatal(err)
	}
	action, ok := registry.Get(ActionFilePush)
	if !ok {
		t.Fatal("缺少 file.push 动作")
	}
	if action.Risk != RiskWrite {
		t.Fatalf("file.push 应为写动作: %s", action.Risk)
	}
	params, err := action.Validate(json.RawMessage(`{"path":` + jsonStr(filepath.Join(root, "x.txt")) + `}`))
	if err != nil {
		t.Fatal(err)
	}
	// 没有白名单时应被拒绝
	if err := action.AuthorizeWrite(&WriteRule{}, params); err == nil {
		t.Fatal("未配置 allowed_writes.paths 时应拒绝")
	}
	// 白名单外的路径应被拒绝
	rule := &WriteRule{Paths: []string{filepath.Join(root, "allowed")}}
	if err := action.AuthorizeWrite(rule, params); err == nil {
		t.Fatal("白名单外的路径应被拒绝")
	}
	// 白名单内的路径应通过
	rule2 := &WriteRule{Paths: []string{filepath.Join(root, "allowed"), filepath.Join(root, "x.txt")}}
	if err := action.AuthorizeWrite(rule2, params); err != nil {
		t.Fatalf("白名单内的路径应通过: %v", err)
	}
}

func TestFilePushRejectsPathTraversalName(t *testing.T) {
	root := t.TempDir()
	access := NewFileAccess([]string{root})
	registry, err := BuildRegistry(&ActionEnv{NodeID: "n1", StateDir: t.TempDir(), FileAccess: access})
	if err != nil {
		t.Fatal(err)
	}
	action, _ := registry.Get(ActionFilePush)
	for _, raw := range []string{
		`{"path":"/tmp/x","name":"../evil"}`,
		`{"path":"/tmp/x","name":"sub/evil"}`,
		`{"path":""}`,
	} {
		if _, err := action.Validate(json.RawMessage(raw)); err == nil {
			t.Errorf("非法参数 %s 应被拒绝", raw)
		}
	}
	// 空 name 合法，表示用目标路径的文件名
	if _, err := action.Validate(json.RawMessage(`{"path":"/tmp/x","name":""}`)); err != nil {
		t.Fatalf("空 name 应合法: %v", err)
	}
}

func TestFilePullRejectsBadTransferID(t *testing.T) {
	root := t.TempDir()
	access := NewFileAccess([]string{root})
	registry, err := BuildRegistry(&ActionEnv{NodeID: "n1", StateDir: t.TempDir(), FileAccess: access})
	if err != nil {
		t.Fatal(err)
	}
	action, _ := registry.Get(ActionFilePull)
	if _, err := action.Validate(json.RawMessage(`{"path":"/tmp/x","transfer":"not-hex"}`)); err == nil {
		t.Fatal("非法 transfer 应被拒绝")
	}
}

func TestFileListActionRejectsUnknownParam(t *testing.T) {
	root := t.TempDir()
	access := NewFileAccess([]string{root})
	registry, err := BuildRegistry(&ActionEnv{NodeID: "n1", StateDir: t.TempDir(), FileAccess: access})
	if err != nil {
		t.Fatal(err)
	}
	action, _ := registry.Get(ActionFileList)
	if _, err := action.Validate(json.RawMessage(`{"path":"/tmp","extra":1}`)); err == nil {
		t.Fatal("多余参数应被拒绝")
	}
}

// jsonStr 把字符串编码为 JSON 字面量，便于拼测试参数。
func jsonStr(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}

func TestFileListEntryKeepsRelativeName(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a b.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, truncated, err := listDir(root, false, MaxListDepth)
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Fatal("小目录不应被截断")
	}
	if len(entries) != 1 || !strings.EqualFold(entries[0].Name, "a b.txt") {
		t.Fatalf("目录条目异常: %+v", entries)
	}
}
