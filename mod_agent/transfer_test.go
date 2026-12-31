package mod_agent

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// newTransferTestAgent 拉起一个带文件访问范围的 agent 与 mock 中心，返回节点 ID 与两端句柄。
func newTransferTestAgent(t *testing.T, fileRoot string, allowedWrites []WriteRule) (*MockCenter, string, string) {
	t.Helper()
	pub, priv, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	mc, err := NewMockCenter("test-token", priv)
	if err != nil {
		t.Fatal(err)
	}
	mc.SetWelcomeIntervals(1, 1)
	mc.SetDemo(false)

	server := httptest.NewServer(mc.Handler())
	t.Cleanup(server.Close)
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/agent/v1/ws"

	dir := t.TempDir()
	pubPEM, err := EncodePublicKeyPEM(pub)
	if err != nil {
		t.Fatal(err)
	}
	pubPath := filepath.Join(dir, "center.pub.pem")
	if err := os.WriteFile(pubPath, pubPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "state")
	cfg := Config{
		Center:          CenterConfig{URL: wsURL, Token: "test-token", PublicKeys: []string{pubPath}},
		NodeID:          "file-node",
		StateDir:        stateDir,
		HeartbeatS:      1,
		ReportIntervalS: 1,
		FileRoots:       []string{fileRoot},
		AllowedWrites:   allowedWrites,
	}
	agent, err := NewAgent(cfg, RunOptions{})
	if err != nil {
		t.Fatalf("创建 agent 失败: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("agent 未在超时内退出")
		}
	})
	waitFor(t, 8*time.Second, "节点上线", func() bool {
		_, ok := mc.NodeState("file-node")
		return ok
	})
	return mc, "file-node", stateDir
}

func TestFilePullEndToEnd(t *testing.T) {
	root := t.TempDir()
	content := []byte("hello 文件传输\n第二行\n")
	if err := os.WriteFile(filepath.Join(root, "a.txt"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	mc, nodeID, _ := newTransferTestAgent(t, root, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got, sum, err := mc.PullFile(ctx, nodeID, filepath.Join(root, "a.txt"))
	if err != nil {
		t.Fatalf("拉取文件失败: %v", err)
	}
	if string(got) != string(content) {
		t.Fatalf("内容不一致: %q", string(got))
	}
	if sum == "" {
		t.Fatal("应返回摘要")
	}
}

func TestFileListEndToEnd(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	mc, nodeID, _ := newTransferTestAgent(t, root, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := mc.SendCmd(ctx, CmdRequest{
		NodeID: nodeID, Action: ActionFileList,
		Params: map[string]any{"path": root},
	})
	if err != nil {
		t.Fatalf("file.list 失败: %v", err)
	}
	if res.Status != ResultOK {
		t.Fatalf("file.list 应成功: %+v", res)
	}
	data, ok := res.Data.(map[string]any)
	if !ok {
		t.Fatalf("file.list 返回异常: %+v", res.Data)
	}
	if data["total"] != float64(1) {
		t.Fatalf("应返回 1 个条目: %+v", data)
	}
}

func TestFileListOutsideRootDenied(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	mc, nodeID, _ := newTransferTestAgent(t, root, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := mc.SendCmd(ctx, CmdRequest{
		NodeID: nodeID, Action: ActionFileList,
		Params: map[string]any{"path": outside},
	})
	if err != nil {
		t.Fatalf("file.list 失败: %v", err)
	}
	if res.Status != ResultError {
		t.Fatalf("越界路径应失败: %+v", res)
	}
}

func TestFilePushEndToEnd(t *testing.T) {
	root := t.TempDir()
	mc, nodeID, _ := newTransferTestAgent(t, root, []WriteRule{{
		Action: ActionFilePush,
		Paths:  []string{root},
	}})
	local := filepath.Join(t.TempDir(), "payload.txt")
	content := []byte("push 内容\n")
	if err := os.WriteFile(local, content, 0o644); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "received.txt")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, _, err := mc.PushFile(ctx, nodeID, local, remote); err != nil {
		t.Fatalf("推送文件失败: %v", err)
	}
	got, err := os.ReadFile(remote)
	if err != nil {
		t.Fatalf("落地文件缺失: %v", err)
	}
	if string(got) != string(content) {
		t.Fatalf("落地内容不一致: %q", string(got))
	}
}

func TestFilePushDeniedWithoutWhitelist(t *testing.T) {
	root := t.TempDir()
	mc, nodeID, _ := newTransferTestAgent(t, root, nil)
	local := filepath.Join(t.TempDir(), "payload.txt")
	if err := os.WriteFile(local, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := mc.SendCmd(ctx, CmdRequest{
		NodeID: nodeID, Action: ActionFilePush,
		Params: map[string]any{"path": filepath.Join(root, "x.txt"), "transfer": TransferIDHex(newTransferID())},
	})
	if err != nil {
		t.Fatalf("file.push 失败: %v", err)
	}
	if res.Status != ResultDenied {
		t.Fatalf("未配置白名单时应拒绝: %+v", res)
	}
}

func TestFilePushOutsideRootDenied(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	mc, nodeID, _ := newTransferTestAgent(t, root, []WriteRule{{
		Action: ActionFilePush,
		Paths:  []string{root},
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := mc.SendCmd(ctx, CmdRequest{
		NodeID: nodeID, Action: ActionFilePush,
		Params: map[string]any{"path": filepath.Join(outside, "x.txt"), "transfer": TransferIDHex(newTransferID())},
	})
	if err != nil {
		t.Fatalf("file.push 失败: %v", err)
	}
	if res.Status != ResultDenied {
		t.Fatalf("越界路径应被拒绝: %+v", res)
	}
}

func TestFilePushRejectsUnsignedTransferHeader(t *testing.T) {
	// 终端收到未签名的传输头时必须拒绝，文件不落地
	root := t.TempDir()
	mc, nodeID, _ := newTransferTestAgent(t, root, []WriteRule{{
		Action: ActionFilePush,
		Paths:  []string{root},
	}})
	remote := filepath.Join(root, "evil.txt")

	// 直接构造未签名的传输头帧，绕过 mock 中心的 PushFile
	node, err := mc.getNode(nodeID)
	if err != nil {
		t.Fatal(err)
	}
	id := newTransferID()
	header := &TransferHeader{
		Transfer: TransferIDHex(id),
		Kind:     TransferKindFile,
		Path:     remote,
		Name:     "evil.txt",
		Size:     3,
	}
	frame, err := EncodeTransferFrame(TransferFrameHeader, 0, 0, id, header, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := node.writeFrame(frame, websocket.BinaryMessage); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(remote); err == nil {
		t.Fatal("未签名的传输头不应落地文件")
	}
}

func TestTransferAuditRecorded(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	mc, nodeID, stateDir := newTransferTestAgent(t, root, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := mc.SendCmd(ctx, CmdRequest{
		NodeID: nodeID, Action: ActionFileList,
		Params: map[string]any{"path": root},
	}); err != nil {
		t.Fatalf("file.list 失败: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(stateDir, "audit.jsonl"))
	if err != nil {
		t.Fatalf("审计日志缺失: %v", err)
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var e AuditEntry
		if json.Unmarshal([]byte(line), &e) == nil && e.Action == ActionFileList {
			found = true
		}
	}
	if !found {
		t.Fatalf("审计日志缺少 file.list 记录: %s", string(b))
	}
}
