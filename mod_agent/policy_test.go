package mod_agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestValidateCenterURL(t *testing.T) {
	okCases := []string{
		"wss://ops.example.com/agent/v1/ws",
		"ws://127.0.0.1:18090/agent/v1/ws",
		"ws://localhost:18090/agent/v1/ws",
		"ws://[::1]:18090/agent/v1/ws",
	}
	for _, raw := range okCases {
		if err := ValidateCenterURL(raw); err != nil {
			t.Errorf("ValidateCenterURL(%q) 应通过，得到 %v", raw, err)
		}
	}
	badCases := []string{
		"",
		"http://127.0.0.1:18090/agent/v1/ws",
		"ws://10.0.0.8:18090/agent/v1/ws",
		"tcp://10.0.0.8:9000",
		"not-a-url",
	}
	for _, raw := range badCases {
		if err := ValidateCenterURL(raw); err == nil {
			t.Errorf("ValidateCenterURL(%q) 应被拒绝", raw)
		}
	}
}

func TestNormalizeConfigDefaultsAndTokenFile(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "agent.token")
	if err := os.WriteFile(tokenPath, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := NormalizeConfig(Config{
		Center: CenterConfig{
			URL:        "ws://127.0.0.1:18090/agent/v1/ws",
			TokenFile:  tokenPath,
			PublicKeys: []string{"unused.pub"},
		},
	})
	if err != nil {
		t.Fatalf("NormalizeConfig 失败: %v", err)
	}
	if cfg.NodeID == "" {
		t.Fatal("node_id 应回退主机名")
	}
	if cfg.Center.Token != "secret-token" {
		t.Fatalf("token_file 读取错误: %q", cfg.Center.Token)
	}
	if cfg.HeartbeatS != 20 || cfg.ReportIntervalS != 30 {
		t.Fatalf("默认周期错误: heartbeat=%d report=%d", cfg.HeartbeatS, cfg.ReportIntervalS)
	}
	if cfg.StateDir != "agent-state" {
		t.Fatalf("默认 state_dir 错误: %q", cfg.StateDir)
	}
}

func TestPolicyAuthorize(t *testing.T) {
	cfg := Config{
		DenyActions:   []string{"scan.sys"},
		AllowedWrites: []WriteRule{{Action: "service.restart", Services: []string{"nginx.service"}}},
	}
	p := NewPolicy(cfg)
	registry, err := BuildRegistry(&ActionEnv{NodeID: "n1", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	readAction, ok := registry.Get("status.get")
	if !ok {
		t.Fatal("缺少 status.get")
	}
	if err := p.Authorize(readAction, struct{}{}); err != nil {
		t.Fatalf("只读动作应默认允许: %v", err)
	}
	deniedRead, _ := registry.Get("scan.sys")
	if err := p.Authorize(deniedRead, struct{}{}); err == nil {
		t.Fatal("deny_actions 中的只读动作应被拒绝")
	}

	writeAction, ok := registry.Get("service.restart")
	if !ok {
		t.Fatal("缺少 service.restart")
	}
	params, err := writeAction.Validate(json.RawMessage(`{"service":"nginx.service"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Authorize(writeAction, params); err != nil {
		t.Fatalf("白名单内服务应允许: %v", err)
	}
	other, err := writeAction.Validate(json.RawMessage(`{"service":"sshd.service"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Authorize(writeAction, other); err == nil {
		t.Fatal("白名单外服务应被拒绝")
	}

	// 默认配置下所有写动作关闭
	empty := NewPolicy(Config{})
	if err := empty.Authorize(writeAction, params); err == nil {
		t.Fatal("未配置 allowed_writes 时写动作应被拒绝")
	}
	caps := registry.Capabilities(p)
	enabled := map[string]bool{}
	for _, c := range caps {
		enabled[c.Name] = c.Enabled
	}
	if !enabled["status.get"] || enabled["scan.sys"] || !enabled["service.restart"] {
		t.Fatalf("能力启用状态不符合预期: %+v", caps)
	}
}

func TestServiceRestartRejectsBadName(t *testing.T) {
	registry, err := BuildRegistry(&ActionEnv{NodeID: "n1", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	action, _ := registry.Get("service.restart")
	for _, raw := range []string{`{"service":"nginx; rm -rf /"}`, `{"service":"-rf"}`, `{"service":""}`, `{"service":"nginx","extra":1}`} {
		if _, err := action.Validate(json.RawMessage(raw)); err == nil {
			t.Errorf("非法参数 %s 应被拒绝", raw)
		}
	}
}

func TestValidateCheckSpec(t *testing.T) {
	base := CheckSpec{ID: "c1", Type: CheckTCP, IntervalS: 10, TimeoutS: 5, Params: json.RawMessage(`{"host":"127.0.0.1","port":80}`)}
	if err := ValidateCheckSpec(base); err != nil {
		t.Fatalf("合法 tcp 检查应通过: %v", err)
	}
	bad := []CheckSpec{
		{ID: "", Type: CheckTCP, IntervalS: 10, TimeoutS: 5, Params: base.Params},
		{ID: "c1", Type: "unknown", IntervalS: 10, TimeoutS: 5, Params: json.RawMessage(`{}`)},
		{ID: "c1", Type: CheckTCP, IntervalS: 0, TimeoutS: 5, Params: base.Params},
		{ID: "c1", Type: CheckTCP, IntervalS: 5, TimeoutS: 6, Params: base.Params},
		{ID: "c1", Type: CheckTCP, IntervalS: 10, TimeoutS: 5, Params: json.RawMessage(`{"host":"bad host","port":80}`)},
		{ID: "c1", Type: CheckTCP, IntervalS: 10, TimeoutS: 5, Params: json.RawMessage(`{"host":"127.0.0.1","port":70000}`)},
		{ID: "c1", Type: CheckHTTP, IntervalS: 10, TimeoutS: 5, Params: json.RawMessage(`{"url":"ftp://x"}`)},
		{ID: "c1", Type: CheckProcess, IntervalS: 10, TimeoutS: 5, Params: json.RawMessage(`{}`)},
		{ID: "c1", Type: CheckDB, IntervalS: 10, TimeoutS: 5, Params: json.RawMessage(`{"conn":"bad name"}`)},
	}
	for i, spec := range bad {
		if err := ValidateCheckSpec(spec); err == nil {
			t.Errorf("非法检查项 #%d 应被拒绝: %+v", i, spec)
		}
	}
}
