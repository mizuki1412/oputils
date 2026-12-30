package mod_agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func waitFor(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", desc)
}

func TestAgentMockCenterIntegration(t *testing.T) {
	pub, priv, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	mc, err := NewMockCenter("test-token", priv)
	if err != nil {
		t.Fatal(err)
	}
	mc.SetWelcomeIntervals(1, 1)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if _, err := mc.SetPlan([]CheckSpec{{
		ID: "tcp-health", Type: CheckTCP, IntervalS: 1, TimeoutS: 1, FailThreshold: 1,
		Params: json.RawMessage(fmt.Sprintf(`{"host":"127.0.0.1","port":%d}`, port)),
	}}); err != nil {
		t.Fatalf("设置巡检计划失败: %v", err)
	}

	server := httptest.NewServer(mc.Handler())
	defer server.Close()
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
	agent, err := NewAgent(Config{
		Center:          CenterConfig{URL: wsURL, Token: "test-token", PublicKeys: []string{pubPath}},
		NodeID:          "it-node",
		StateDir:        stateDir,
		HeartbeatS:      1,
		ReportIntervalS: 1,
	}, RunOptions{
		ScanSys: func(ctx context.Context) ([]byte, error) { return []byte("# mock sys-scan\n"), nil },
	})
	if err != nil {
		t.Fatalf("创建 agent 失败: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("agent 未在超时内退出")
		}
	}()

	waitFor(t, 8*time.Second, "节点上线并上报首次探活", func() bool {
		st, ok := mc.NodeState("it-node")
		if !ok || st.LastReport == nil {
			return false
		}
		for _, r := range st.LastReport.Results {
			if r.CheckID == "tcp-health" && r.Status == ProbeUp {
				return true
			}
		}
		return false
	})
	waitFor(t, 6*time.Second, "收到心跳且计划版本已同步", func() bool {
		st, ok := mc.NodeState("it-node")
		return ok && st.LastHeartbeat != nil && st.LastHeartbeat.PlanVersion == 2 && st.LastHeartbeat.ProbeSummary.Total == 1
	})

	call := func(req CmdRequest) *CmdResultPayload {
		t.Helper()
		cctx, ccancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer ccancel()
		res, err := mc.SendCmd(cctx, req)
		if err != nil {
			t.Fatalf("下发指令 %s 失败: %v", req.Action, err)
		}
		return res
	}

	res := call(CmdRequest{NodeID: "it-node", Action: "status.get"})
	if res.Status != ResultOK {
		t.Fatalf("status.get 应成功: %+v", res)
	}
	data, ok := res.Data.(map[string]any)
	if !ok || data["hostname"] == nil {
		t.Fatalf("status.get 返回数据异常: %+v", res.Data)
	}

	res = call(CmdRequest{NodeID: "it-node", Action: "process.list", Params: map[string]any{"filter": ""}})
	if res.Status != ResultOK {
		t.Fatalf("process.list 应成功: %+v", res)
	}

	res = call(CmdRequest{NodeID: "it-node", Action: "probe.run", Params: map[string]any{"check_id": "tcp-health"}})
	if res.Status != ResultOK {
		t.Fatalf("probe.run 应成功: %+v", res)
	}
	probeData, ok := res.Data.(map[string]any)
	if !ok || probeData["status"] != ProbeUp {
		t.Fatalf("probe.run 返回异常: %+v", res.Data)
	}

	res = call(CmdRequest{NodeID: "it-node", Action: "probe.run", Params: map[string]any{}})
	if res.Status != ResultInvalid {
		t.Fatalf("probe.run 缺参数应返回 invalid: %+v", res)
	}

	res = call(CmdRequest{NodeID: "it-node", Action: "shell.exec", Params: map[string]any{"cmd": "id"}})
	if res.Status != ResultUnknownAction {
		t.Fatalf("未知动作应返回 unknown_action: %+v", res)
	}

	res = call(CmdRequest{
		NodeID: "it-node", Action: "service.restart",
		Params: map[string]any{"service": "nginx.service"}, ApprovalID: "apr-1",
	})
	if res.Status != ResultDenied {
		t.Fatalf("未在本地白名单的写动作应返回 denied: %+v", res)
	}

	res = call(CmdRequest{NodeID: "it-node", Action: "scan.sys"})
	if res.Status != ResultOK {
		t.Fatalf("scan.sys 应成功: %+v", res)
	}
	scanData, ok := res.Data.(map[string]any)
	if !ok {
		t.Fatalf("scan.sys 返回异常: %+v", res.Data)
	}
	name, _ := scanData["name"].(string)
	if name == "" {
		t.Fatalf("scan.sys 缺少报告名称: %+v", scanData)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "artifacts", name)); err != nil {
		t.Fatalf("scan.sys 报告未落盘: %v", err)
	}

	waitFor(t, 2*time.Second, "巡检计划已落盘", func() bool {
		b, err := os.ReadFile(filepath.Join(stateDir, planFileName))
		if err != nil {
			return false
		}
		var p PlanUpdatePayload
		return json.Unmarshal(b, &p) == nil && p.PlanVersion == 2
	})
	auditBytes, err := os.ReadFile(filepath.Join(stateDir, "audit.jsonl"))
	if err != nil || len(auditBytes) == 0 {
		t.Fatalf("审计日志缺失: %v", err)
	}
	if !strings.Contains(string(auditBytes), `"status":"denied"`) {
		t.Fatalf("审计日志缺少拒绝记录: %s", string(auditBytes))
	}
}

func TestMockCenterAutoDemo(t *testing.T) {
	pub, priv, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	mc, err := NewMockCenter("test-token", priv)
	if err != nil {
		t.Fatal(err)
	}
	mc.SetWelcomeIntervals(1, 1)
	mc.SetDemo(true)

	server := httptest.NewServer(mc.Handler())
	defer server.Close()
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
	agent, err := NewAgent(Config{
		Center:          CenterConfig{URL: wsURL, Token: "test-token", PublicKeys: []string{pubPath}},
		NodeID:          "demo-node",
		StateDir:        stateDir,
		HeartbeatS:      1,
		ReportIntervalS: 1,
	}, RunOptions{
		ScanSys: func(ctx context.Context) ([]byte, error) { return []byte("# mock sys-scan\n"), nil },
	})
	if err != nil {
		t.Fatalf("创建 agent 失败: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("agent 未在超时内退出")
		}
	}()

	want := map[string]string{
		"status.get":      ResultOK,
		"process.list":    ResultOK,
		"probe.run":       ResultOK,
		"service.restart": ResultDenied,
		"shell.exec":      ResultUnknownAction,
	}
	waitFor(t, 12*time.Second, "mock-center 自动示例流程执行完成", func() bool {
		b, err := os.ReadFile(filepath.Join(stateDir, "audit.jsonl"))
		if err != nil {
			return false
		}
		got := map[string]string{}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if line == "" {
				continue
			}
			var e AuditEntry
			if json.Unmarshal([]byte(line), &e) == nil && e.Action != "" {
				got[e.Action] = e.Status
			}
		}
		for action, status := range want {
			if got[action] != status {
				return false
			}
		}
		return true
	})
}
