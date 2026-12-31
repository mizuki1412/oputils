package mod_agent

import (
	"encoding/json"
	"os"
	"testing"
)

func TestProtocolSchema(t *testing.T) {
	b, err := os.ReadFile("protocol.schema.json")
	if err != nil {
		t.Fatalf("读取协议 schema 失败: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("协议 schema 不是合法 JSON: %v", err)
	}
	if doc["$schema"] == nil {
		t.Fatal("协议 schema 缺少 $schema")
	}
	defs, ok := doc["$defs"].(map[string]any)
	if !ok {
		t.Fatal("协议 schema 缺少 $defs")
	}
	for _, name := range []string{
		"envelope", "signedFields",
		"helloPayload", "welcomePayload", "heartbeatPayload", "cmdPayload",
		"cmdResultPayload", "planUpdatePayload", "probeReportPayload",
		"checkSpec", "probeResult", "probeSummary",
		"helloMessage", "welcomeMessage", "heartbeatMessage", "cmdMessage",
		"cmdResultMessage", "planUpdateMessage", "probeReportMessage",
		"fileListParams", "filePullParams", "filePushParams", "fileEntry", "transferHeader",
	} {
		if _, ok := defs[name]; !ok {
			t.Errorf("协议 schema 缺少定义 %q", name)
		}
	}
	if doc["x-transfer"] == nil {
		t.Error("协议 schema 缺少 x-transfer 传输帧说明")
	}
}

func TestEnvelopeMatchesSchemaRequiredFields(t *testing.T) {
	env, err := NewEnvelope(TypeHello, "node-1", HelloPayload{
		Hostname: "h", AgentVersion: AgentVersion, OS: "linux", Arch: "amd64",
		Actions: []ActionCapability{},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"v", "type", "msg_id", "node_id", "ts", "payload"} {
		if _, ok := m[key]; !ok {
			t.Errorf("消息信封缺少字段 %q", key)
		}
	}
}
