package mod_agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mizuki1412/go-frame/pkg/service/logkit"
)

// MockCenter 本地 mock 运维中心：提供 wss 接入、Ed25519 签名指令下发、巡检计划推送与结果收集。
type MockCenter struct {
	mu                sync.Mutex
	token             string
	priv              ed25519.PrivateKey
	nodes             map[string]*mockNode
	planVersion       int
	plan              PlanUpdatePayload
	pending           map[string]chan *CmdResultPayload
	welcomeHeartbeatS int
	welcomeReportS    int
	demo              bool
	demoMu            sync.Mutex
}

type mockNode struct {
	id          string
	conn        *websocket.Conn
	writeMu     sync.Mutex
	hello       HelloPayload
	connectedAt time.Time

	mu            sync.Mutex
	lastHeartbeat *HeartbeatPayload
	lastReport    *ProbeReportPayload

	// transferMu 保护传输会话表。
	transferMu sync.Mutex
	// transfers 收到的传输会话：会话 ID -> 接收状态。
	transfers map[string]*mockTransfer
	// transfersOrder 传输会话到达顺序。
	transfersOrder []string
	// pullWaiters 等待终端回传文件的会话。
	pullWaiters map[string]*mockPullWaiter
}

// mockTransfer mock 中心侧正在接收的传输会话。
type mockTransfer struct {
	transfer string
	header   *TransferHeader
	buf      bytes.Buffer
	sum      hash.Hash
	written  int64
	done     chan struct{}
	err      error
}

// mockPullWaiter 等待终端发来的文件内容。
type mockPullWaiter struct {
	done    chan struct{}
	name    string
	content []byte
	sum     string
	err     error
}

func (n *mockNode) writeEnvelope(env *Envelope) error {
	data, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return n.writeFrame(data, websocket.TextMessage)
}

// writeFrame 写一帧；文本消息与二进制传输帧共用写锁，避免并发写导致帧交错。
func (n *mockNode) writeFrame(data []byte, mt int) error {
	n.writeMu.Lock()
	defer n.writeMu.Unlock()
	_ = n.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return n.conn.WriteMessage(mt, data)
}

// CmdRequest mock 中心下发指令请求（HTTP /mock/cmd 与 SendCmd 入参）。
type CmdRequest struct {
	NodeID     string `json:"node_id"`
	Action     string `json:"action"`
	Params     any    `json:"params,omitempty"`
	IssuedBy   string `json:"issued_by,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// MockNodeState 节点状态快照，供 /mock/nodes 与联调测试查看。
type MockNodeState struct {
	Hello         HelloPayload        `json:"hello"`
	ConnectedAt   time.Time           `json:"connected_at"`
	LastHeartbeat *HeartbeatPayload   `json:"last_heartbeat,omitempty"`
	LastReport    *ProbeReportPayload `json:"last_report,omitempty"`
}

// NewMockCenter 创建 mock 中心；内置默认巡检计划（system 检查每 10 秒一次）。
func NewMockCenter(token string, priv ed25519.PrivateKey) (*MockCenter, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("mock 中心私钥无效")
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("mock 中心 token 不能为空")
	}
	plan := PlanUpdatePayload{
		PlanVersion: 1,
		Checks: []CheckSpec{{
			ID: "sys-basic", Type: CheckSystem, IntervalS: 10, TimeoutS: 5,
			FailThreshold: DefaultFailThreshold, Params: json.RawMessage(`{}`),
		}},
	}
	return &MockCenter{
		token:             token,
		priv:              priv,
		nodes:             map[string]*mockNode{},
		planVersion:       1,
		plan:              plan,
		pending:           map[string]chan *CmdResultPayload{},
		welcomeHeartbeatS: 20,
		welcomeReportS:    30,
	}, nil
}

// SetWelcomeIntervals 调整 welcome 下发给终端的心跳/上报周期（联调测试可调小）。
func (m *MockCenter) SetWelcomeIntervals(heartbeatS, reportS int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if heartbeatS >= 1 {
		m.welcomeHeartbeatS = heartbeatS
	}
	if reportS >= 1 {
		m.welcomeReportS = reportS
	}
}

// SetDemo 控制节点上线后是否自动执行示例流程并打印终端返回结果。
func (m *MockCenter) SetDemo(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.demo = enabled
}

// PlanVersion 当前巡检计划版本。
func (m *MockCenter) PlanVersion() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.planVersion
}

// SetPlan 更新巡检计划并广播给所有在线节点。
func (m *MockCenter) SetPlan(checks []CheckSpec) (int, error) {
	for _, c := range checks {
		if err := ValidateCheckSpec(c); err != nil {
			return 0, fmt.Errorf("检查项 %q 无效: %w", c.ID, err)
		}
		if len(c.Params) == 0 {
			c.Params = json.RawMessage(`{}`)
		}
	}
	m.mu.Lock()
	m.planVersion++
	plan := PlanUpdatePayload{PlanVersion: m.planVersion}
	for _, c := range checks {
		if len(c.Params) == 0 {
			c.Params = json.RawMessage(`{}`)
		}
		plan.Checks = append(plan.Checks, cloneCheckSpec(c))
	}
	m.plan = plan
	nodes := make([]*mockNode, 0, len(m.nodes))
	for _, n := range m.nodes {
		nodes = append(nodes, n)
	}
	m.mu.Unlock()
	for _, n := range nodes {
		if err := m.sendPlanTo(n, plan); err != nil {
			logkit.Error(fmt.Sprintf("mock 中心: 推送巡检计划失败 node=%s: %v", n.id, err))
		}
	}
	return plan.PlanVersion, nil
}

func (m *MockCenter) sendPlanTo(n *mockNode, plan PlanUpdatePayload) error {
	env, err := NewSignedEnvelope(TypePlanUpdate, n.id, plan, MaxCmdTTL, m.priv)
	if err != nil {
		return err
	}
	return n.writeEnvelope(env)
}

// SendCmd 向指定节点下发签名指令并等待 cmd.result。
func (m *MockCenter) SendCmd(ctx context.Context, req CmdRequest) (*CmdResultPayload, error) {
	node, err := m.getNode(req.NodeID)
	if err != nil {
		return nil, err
	}
	cmdID := "c-" + NewID()
	if err := m.sendCmdAsync(node, cmdID, req); err != nil {
		return nil, err
	}
	return m.waitCmdResult(ctx, cmdID)
}

// sendCmdAsync 下发签名指令但不等待结果；cmdID 由调用方指定。
func (m *MockCenter) sendCmdAsync(node *mockNode, cmdID string, req CmdRequest) error {
	params := json.RawMessage(`{}`)
	if req.Params != nil {
		b, err := json.Marshal(req.Params)
		if err != nil {
			return fmt.Errorf("序列化 params 失败: %w", err)
		}
		params = b
	}
	issuedBy := strings.TrimSpace(req.IssuedBy)
	if issuedBy == "" {
		issuedBy = "mock.operator"
	}
	payload := CmdPayload{
		CmdID:      cmdID,
		Action:     req.Action,
		Params:     params,
		IssuedBy:   issuedBy,
		ApprovalID: req.ApprovalID,
		Reason:     req.Reason,
	}
	env, err := NewSignedEnvelope(TypeCmd, req.NodeID, payload, DefaultCmdTTL, m.priv)
	if err != nil {
		return err
	}
	waiter := make(chan *CmdResultPayload, 1)
	m.mu.Lock()
	m.pending[payload.CmdID] = waiter
	m.mu.Unlock()
	if err := node.writeEnvelope(env); err != nil {
		m.dropPending(payload.CmdID)
		return fmt.Errorf("发送指令失败: %w", err)
	}
	return nil
}

// waitCmdResult 等待指定 cmd_id 的执行结果。
func (m *MockCenter) waitCmdResult(ctx context.Context, cmdID string) (*CmdResultPayload, error) {
	m.mu.Lock()
	waiter := m.pending[cmdID]
	m.mu.Unlock()
	if waiter == nil {
		return nil, fmt.Errorf("指令 %s 未在等待中", cmdID)
	}
	defer m.dropPending(cmdID)
	select {
	case res := <-waiter:
		return res, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// dropPending 清理等待通道。
func (m *MockCenter) dropPending(cmdID string) {
	m.mu.Lock()
	delete(m.pending, cmdID)
	m.mu.Unlock()
}

// NodeState 返回节点状态快照；节点不在线返回 false。
func (m *MockCenter) NodeState(nodeID string) (MockNodeState, bool) {
	node, err := m.getNode(nodeID)
	if err != nil {
		return MockNodeState{}, false
	}
	state := MockNodeState{Hello: node.hello, ConnectedAt: node.connectedAt}
	node.mu.Lock()
	if node.lastHeartbeat != nil {
		cp := *node.lastHeartbeat
		state.LastHeartbeat = &cp
	}
	if node.lastReport != nil {
		cp := *node.lastReport
		state.LastReport = &cp
	}
	node.mu.Unlock()
	return state, true
}

func (m *MockCenter) getNode(nodeID string) (*mockNode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	node, ok := m.nodes[nodeID]
	if !ok {
		return nil, fmt.Errorf("节点 %s 未连接", nodeID)
	}
	return node, nil
}

func (m *MockCenter) addNode(node *mockNode) *mockNode {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.nodes[node.id]
	m.nodes[node.id] = node
	return old
}

func (m *MockCenter) removeNode(node *mockNode) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.nodes[node.id]; ok && cur == node {
		delete(m.nodes, node.id)
	}
}

func (m *MockCenter) deliverResult(res *CmdResultPayload) {
	m.mu.Lock()
	ch := m.pending[res.CmdID]
	m.mu.Unlock()
	if ch != nil {
		select {
		case ch <- res:
		default:
		}
	}
}

func (m *MockCenter) authorized(r *http.Request) bool {
	got := strings.TrimSpace(r.Header.Get("Authorization"))
	want := "Bearer " + m.token
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// Handler 返回 mock 中心的 HTTP 路由：/agent/v1/ws、/mock/cmd、/mock/plan、/mock/nodes。
func (m *MockCenter) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/agent/v1/ws", m.handleWS)
	mux.HandleFunc("/mock/cmd", m.handleCmdHTTP)
	mux.HandleFunc("/mock/plan", m.handlePlanHTTP)
	mux.HandleFunc("/mock/nodes", m.handleNodesHTTP)
	mux.HandleFunc("/mock/file/pull", m.handleFilePullHTTP)
	mux.HandleFunc("/mock/file/push", m.handleFilePushHTTP)
	return mux
}

func (m *MockCenter) handleWS(w http.ResponseWriter, r *http.Request) {
	if !m.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(MaxFrameBytes)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	mt, data, err := conn.ReadMessage()
	if err != nil || mt != websocket.TextMessage {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	var env Envelope
	if err := json.Unmarshal(data, &env); err != nil ||
		env.V != ProtocolVersion || env.Type != TypeHello || env.NodeID == "" {
		return
	}
	var hello HelloPayload
	if err := json.Unmarshal(env.Payload, &hello); err != nil {
		return
	}
	node := &mockNode{id: env.NodeID, conn: conn, hello: hello, connectedAt: time.Now()}
	old := m.addNode(node)
	if old != nil {
		_ = old.conn.Close()
	}
	defer m.removeNode(node)
	logkit.Info(fmt.Sprintf("mock 中心: 节点上线 node=%s host=%s actions=%d plan_version=%d",
		node.id, hello.Hostname, len(hello.Actions), hello.PlanVersion))

	m.mu.Lock()
	welcome := WelcomePayload{
		ServerTime:      time.Now().Unix(),
		HeartbeatS:      m.welcomeHeartbeatS,
		ReportIntervalS: m.welcomeReportS,
		PlanVersion:     m.planVersion,
	}
	plan := clonePlan(m.plan)
	demoEnabled := m.demo
	m.mu.Unlock()
	welcomeEnv, err := NewEnvelope(TypeWelcome, node.id, welcome)
	if err != nil {
		return
	}
	if err := node.writeEnvelope(welcomeEnv); err != nil {
		return
	}
	if hello.PlanVersion != plan.PlanVersion {
		if err := m.sendPlanTo(node, plan); err != nil {
			logkit.Error(fmt.Sprintf("mock 中心: 下发巡检计划失败 node=%s: %v", node.id, err))
			return
		}
	}
	sessionCtx, cancelSession := context.WithCancel(context.Background())
	defer cancelSession()
	if demoEnabled {
		go m.runDemo(sessionCtx, node.id, plan)
	}

	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			logkit.Info(fmt.Sprintf("mock 中心: 节点下线 node=%s: %v", node.id, err))
			return
		}
		if mt == websocket.BinaryMessage {
			if err := m.handleTransferFrame(node, data); err != nil {
				logkit.Error(fmt.Sprintf("mock 中心: 处理传输帧失败 node=%s: %v", node.id, err))
			}
			continue
		}
		if mt != websocket.TextMessage {
			continue
		}
		var in Envelope
		if err := json.Unmarshal(data, &in); err != nil {
			logkit.Error(fmt.Sprintf("mock 中心: 收到无法解析的消息: %v", err))
			continue
		}
		switch in.Type {
		case TypeHeartbeat:
			var hb HeartbeatPayload
			if err := json.Unmarshal(in.Payload, &hb); err != nil {
				continue
			}
			node.mu.Lock()
			node.lastHeartbeat = &hb
			node.mu.Unlock()
			logkit.Info(fmt.Sprintf("mock 中心: 心跳 node=%s mem=%.1f%% checks=%d(up=%d down=%d degraded=%d) plan=v%d",
				node.id, hb.MemUsedPct, hb.ProbeSummary.Total, hb.ProbeSummary.Up,
				hb.ProbeSummary.Down, hb.ProbeSummary.Degraded, hb.PlanVersion))
		case TypeProbeReport:
			var rep ProbeReportPayload
			if err := json.Unmarshal(in.Payload, &rep); err != nil {
				continue
			}
			node.mu.Lock()
			node.lastReport = &rep
			node.mu.Unlock()
			logProbeReport(node.id, rep)
		case TypeCmdResult:
			var res CmdResultPayload
			if err := json.Unmarshal(in.Payload, &res); err != nil {
				continue
			}
			m.deliverResult(&res)
			logkit.Info(fmt.Sprintf("mock 中心: 指令结果 node=%s cmd_id=%s action_result=%s duration=%dms error=%s",
				node.id, res.CmdID, res.Status, res.DurationMS, res.Error))
		default:
			logkit.Debug(fmt.Sprintf("mock 中心: 忽略消息 type=%s node=%s", in.Type, node.id))
		}
	}
}

func logProbeReport(nodeID string, rep ProbeReportPayload) {
	parts := make([]string, 0, len(rep.Results))
	for _, r := range rep.Results {
		parts = append(parts, fmt.Sprintf("%s=%s(%dms)", r.CheckID, r.Status, r.LatencyMS))
	}
	logkit.Info(fmt.Sprintf("mock 中心: 探活上报 node=%s trigger=%s plan=v%d dropped=%d %s",
		nodeID, rep.Trigger, rep.PlanVersion, rep.Dropped, strings.Join(parts, " ")))
}

func (m *MockCenter) handleCmdHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 POST"})
		return
	}
	var req CmdRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求 JSON 无效: " + err.Error()})
		return
	}
	if strings.TrimSpace(req.NodeID) == "" || strings.TrimSpace(req.Action) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "node_id 与 action 必填"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	res, err := m.SendCmd(ctx, req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type mockPlanRequest struct {
	Checks []CheckSpec `json:"checks"`
}

func (m *MockCenter) handlePlanHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 POST"})
		return
	}
	var req mockPlanRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求 JSON 无效: " + err.Error()})
		return
	}
	version, err := m.SetPlan(req.Checks)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plan_version": version, "checks": len(req.Checks)})
}

func (m *MockCenter) handleNodesHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 GET"})
		return
	}
	m.mu.Lock()
	ids := make([]string, 0, len(m.nodes))
	for id := range m.nodes {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	out := map[string]MockNodeState{}
	for _, id := range ids {
		if st, ok := m.NodeState(id); ok {
			out[id] = st
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// mockFileRequest 文件操作请求：node_id + path（拉取远端路径 / 推送本地路径）。
type mockFileRequest struct {
	NodeID string `json:"node_id"`
	// Path 终端上的远端路径（拉取时用）。
	Path string `json:"path,omitempty"`
	// LocalPath 中心本地的文件路径（推送时用）。
	LocalPath string `json:"local_path,omitempty"`
	// RemotePath 终端上的落地路径（推送时用）。
	RemotePath string `json:"remote_path,omitempty"`
}

// handleFilePullHTTP 从节点拉取文件：返回文件内容与摘要。
func (m *MockCenter) handleFilePullHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 POST"})
		return
	}
	var req mockFileRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求 JSON 无效: " + err.Error()})
		return
	}
	if strings.TrimSpace(req.NodeID) == "" || strings.TrimSpace(req.Path) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "node_id 与 path 必填"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	content, sum, err := m.PullFile(ctx, req.NodeID, req.Path)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id": req.NodeID, "path": req.Path,
		"size": len(content), "sha256": sum, "content": string(content),
	})
}

// handleFilePushHTTP 把中心本地文件推送到节点。
func (m *MockCenter) handleFilePushHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 POST"})
		return
	}
	var req mockFileRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求 JSON 无效: " + err.Error()})
		return
	}
	if strings.TrimSpace(req.NodeID) == "" || strings.TrimSpace(req.LocalPath) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "node_id 与 local_path 必填"})
		return
	}
	remote := strings.TrimSpace(req.RemotePath)
	if remote == "" {
		remote = filepath.Base(req.LocalPath)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	path, sum, err := m.PushFile(ctx, req.NodeID, req.LocalPath, remote)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": req.NodeID, "path": path, "sha256": sum})
}

type demoStep struct {
	action     string
	params     any
	approvalID string
	note       string
}

// runDemo 节点上线后自动执行一套示例指令并打印终端返回结果：只读动作演示 + 写动作/未知动作拦截演示。
func (m *MockCenter) runDemo(ctx context.Context, nodeID string, plan PlanUpdatePayload) {
	m.demoMu.Lock()
	defer m.demoMu.Unlock()
	steps := []demoStep{
		{action: "status.get", params: map[string]any{}, note: "系统状况摘要"},
		{action: "process.list", params: map[string]any{"filter": ""}, note: "进程摘要，输出截断显示"},
	}
	if len(plan.Checks) > 0 {
		steps = append(steps, demoStep{
			action: "probe.run", params: map[string]any{"check_id": plan.Checks[0].ID},
			note: "按需巡检计划项 " + plan.Checks[0].ID,
		})
	}
	steps = append(steps,
		demoStep{action: "service.restart", params: map[string]any{"service": "nginx.service"}, note: "写动作拦截：未带 approval_id，不会真正执行"},
		demoStep{action: "shell.exec", params: map[string]any{"cmd": "id"}, note: "未知动作拦截"},
	)
	fmt.Printf("\n========== mock-center 自动示例流程开始 node=%s 共 %d 步 ==========\n", nodeID, len(steps))
	okCount, blockedCount, failCount := 0, 0, 0
	for i, st := range steps {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		res, err := m.SendCmd(cctx, CmdRequest{
			NodeID: nodeID, Action: st.action, Params: st.params, ApprovalID: st.approvalID,
			Reason: "mock-center 自动示例: " + st.note,
		})
		cancel()
		if err != nil {
			failCount++
			fmt.Printf("[%d/%d] %s（%s）\n  调用失败: %v\n", i+1, len(steps), st.action, st.note, err)
			continue
		}
		if res.Status == ResultOK {
			okCount++
		} else {
			blockedCount++
		}
		fmt.Printf("[%d/%d] %s（%s）\n  status=%s  duration=%dms", i+1, len(steps), st.action, st.note, res.Status, res.DurationMS)
		if res.Truncated {
			fmt.Print("  truncated=true")
		}
		fmt.Println()
		if res.Error != "" {
			fmt.Printf("  error: %s\n", res.Error)
		}
		if res.Data != nil {
			fmt.Printf("  data: %s\n", formatDemoData(res.Data))
		}
	}
	fmt.Printf("========== mock-center 自动示例流程结束 node=%s 成功=%d 拦截=%d 失败=%d ==========\n\n",
		nodeID, okCount, blockedCount, failCount)
}

func formatDemoData(data any) string {
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", data)
	}
	s := string(b)
	const maxDemoPrintBytes = 1600
	if len(s) > maxDemoPrintBytes {
		s = strings.ToValidUTF8(s[:maxDemoPrintBytes], "") + "\n...（输出过长，仅显示前 1600 字节）"
	}
	return strings.ReplaceAll(s, "\n", "\n  ")
}

// RunMockCenterOptions mock 中心命令行启动参数。
type RunMockCenterOptions struct {
	Addr            string
	Token           string
	KeyPath         string
	HeartbeatS      int
	ReportIntervalS int
	Demo            bool
}

// RunMockCenter 启动本地 mock 中心 HTTP 服务；密钥文件不存在时自动生成，公钥写到 <key>.pub。
func RunMockCenter(opts RunMockCenterOptions) error {
	if strings.TrimSpace(opts.Addr) == "" {
		opts.Addr = "127.0.0.1:18090"
	}
	if strings.TrimSpace(opts.Token) == "" {
		opts.Token = "dev-token"
	}
	priv, pubPath, err := ensureCenterKeyFiles(opts.KeyPath)
	if err != nil {
		return err
	}
	mc, err := NewMockCenter(opts.Token, priv)
	if err != nil {
		return err
	}
	if opts.HeartbeatS > 0 || opts.ReportIntervalS > 0 {
		mc.SetWelcomeIntervals(opts.HeartbeatS, opts.ReportIntervalS)
	}
	mc.SetDemo(opts.Demo)
	wsURL := localCenterURL(opts.Addr)
	logkit.Info(fmt.Sprintf("mock 中心已启动 监听=%s 接入地址=%s 自动示例=%v", opts.Addr, wsURL, opts.Demo))
	logkit.Info(fmt.Sprintf("联调配置: agent.center.url=%s token=%s public_keys=[%s]（终端联调 HTTP: POST /mock/cmd、POST /mock/plan、GET /mock/nodes）",
		wsURL, opts.Token, pubPath))
	srv := &http.Server{Addr: opts.Addr, Handler: mc.Handler()}
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func localCenterURL(addr string) string {
	host := addr
	if strings.HasPrefix(host, ":") {
		host = "127.0.0.1" + host
	}
	host = strings.Replace(host, "0.0.0.0:", "127.0.0.1:", 1)
	return "ws://" + host + "/agent/v1/ws"
}
