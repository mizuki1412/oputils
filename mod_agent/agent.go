package mod_agent

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mizuki1412/go-frame/pkg/service/logkit"
	"oputils/common/sysinfo"
)

// AgentVersion 终端代理版本。
const AgentVersion = "0.1.0"

// RunOptions 运行 agent 时的可选注入（scan.sys 需要 sys-scan 能力，由 cmd 层接入避免 mod_* 互相 import）。
type RunOptions struct {
	ScanSys func(ctx context.Context) ([]byte, error)
}

// Run 是 agent 子命令入口：读取 config.yaml 的 agent 节点并运行直到收到退出信号。
func Run(opts RunOptions) {
	cfg, err := LoadConfig()
	if err != nil {
		panic(err.Error())
	}
	agent, err := NewAgent(cfg, opts)
	if err != nil {
		panic(err.Error())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logkit.Info(fmt.Sprintf("agent 启动 node=%s center=%s state_dir=%s", cfg.NodeID, cfg.Center.URL, cfg.StateDir))
	if err := agent.Run(ctx); err != nil {
		logkit.Error(fmt.Sprintf("agent 退出: %v", err))
	}
}

// Agent 运维终端代理：wss 长连接、动作白名单执行、本地巡检调度与结果上报。
type Agent struct {
	cfg       Config
	opts      RunOptions
	policy    *Policy
	registry  *ActionRegistry
	pubKeys   []ed25519.PublicKey
	nonces    *NonceCache
	scheduler *Scheduler
	audit     *AuditLog
	tracker   *cmdTracker
	cmdSem    chan struct{}
	actionEnv *ActionEnv
	transfer  *TransferManager

	intervalsMu  sync.RWMutex
	heartbeatSec int
	reportSec    int
}

// NewAgent 构建终端代理：归一化配置、加载公钥、恢复本地巡检计划与审计日志。
func NewAgent(cfg Config, opts RunOptions) (*Agent, error) {
	cfg, err := NormalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	pubKeys, err := LoadPublicKeys(cfg.Center.PublicKeys)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.StateDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建 state_dir 失败: %w", err)
	}
	scheduler := NewScheduler(cfg.StateDir, cfg.DBConns)
	transfer := NewTransferManager(cfg.NodeID, pubKeys)
	env := &ActionEnv{NodeID: cfg.NodeID, StateDir: cfg.StateDir, ScanSys: opts.ScanSys}
	env.RunCheckByID = scheduler.RunCheckByID
	env.Transfer = transfer
	if len(cfg.FileRoots) > 0 {
		env.FileAccess = NewFileAccess(cfg.FileRoots)
	}
	registry, err := BuildRegistry(env)
	if err != nil {
		return nil, err
	}
	audit := NewAuditLog(filepath.Join(cfg.StateDir, "audit.jsonl"))
	return &Agent{
		cfg:          cfg,
		opts:         opts,
		policy:       NewPolicy(cfg),
		registry:     registry,
		pubKeys:      pubKeys,
		nonces:       NewNonceCache(),
		scheduler:    scheduler,
		audit:        audit,
		tracker:      newCmdTracker(10 * time.Minute),
		cmdSem:       make(chan struct{}, 8),
		actionEnv:    env,
		transfer:     transfer,
		heartbeatSec: cfg.HeartbeatS,
		reportSec:    cfg.ReportIntervalS,
	}, nil
}

// Run 启动巡检调度并循环重连中心，直到 ctx 取消。
func (a *Agent) Run(ctx context.Context) error {
	a.scheduler.Start(ctx)
	defer a.scheduler.Stop()
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		connected, err := a.runSession(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if connected {
			backoff = time.Second
		}
		if err == nil {
			err = errors.New("连接结束")
		}
		jitter := time.Duration(rand.Int63n(int64(backoff/5) + 1))
		wait := backoff + jitter
		logkit.Info(fmt.Sprintf("agent 连接断开: %v；%s 后重连", err, wait))
		if !sleepCtx(ctx, wait) {
			return nil
		}
		backoff *= 2
		if backoff > time.Minute {
			backoff = time.Minute
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

type session struct {
	agent     *Agent
	conn      *websocket.Conn
	ctx       context.Context
	cancel    context.CancelFunc
	writeMu   sync.Mutex
	closeOnce sync.Once
}

func (s *session) writeEnvelope(env *Envelope) error {
	data, err := json.Marshal(env)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return s.conn.WriteMessage(websocket.TextMessage, data)
}

// writeFrame 写一帧二进制数据；与文本消息共用写锁，避免并发写导致帧交错。
func (s *session) writeFrame(data []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return s.conn.WriteMessage(websocket.BinaryMessage, data)
}

func (s *session) close() {
	s.closeOnce.Do(func() {
		s.cancel()
		_ = s.conn.Close()
	})
}

func (a *Agent) runSession(parent context.Context) (bool, error) {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+a.cfg.Center.Token)
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second, Proxy: http.ProxyFromEnvironment}
	conn, resp, err := dialer.DialContext(parent, a.cfg.Center.URL, header)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return false, fmt.Errorf("连接中心失败: %w", err)
	}
	ctx, cancel := context.WithCancel(parent)
	sess := &session{agent: a, conn: conn, ctx: ctx, cancel: cancel}
	defer sess.close()
	// 传输帧写出口复用同一条连接，写操作与文本消息共用写锁
	a.transfer.SetWriter(sess.writeFrame)
	// 父 ctx 取消时主动关连接，唤醒阻塞中的 ReadMessage
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	conn.SetReadLimit(MaxFrameBytes)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))

	hello, err := a.buildHello()
	if err != nil {
		return false, err
	}
	if err := sess.writeEnvelope(hello); err != nil {
		return false, fmt.Errorf("发送 hello 失败: %w", err)
	}
	welcome, err := a.waitWelcome(sess)
	if err != nil {
		return false, err
	}
	a.setIntervals(welcome.HeartbeatS, welcome.ReportIntervalS)
	heartbeat := time.Duration(a.heartbeatIntervalS()) * time.Second
	_ = conn.SetReadDeadline(time.Now().Add(heartbeat * 5 / 2))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(heartbeat * 5 / 2))
		return nil
	})
	logkit.Info(fmt.Sprintf("agent 已连接中心: node=%s 心跳=%ds 上报=%ds 中心计划=v%d 本地计划=v%d",
		a.cfg.NodeID, a.heartbeatIntervalS(), a.reportIntervalS(), welcome.PlanVersion, a.scheduler.PlanVersion()))

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); a.heartbeatLoop(sess) }()
	go func() { defer wg.Done(); a.reportLoop(sess) }()
	defer func() {
		cancel()
		wg.Wait()
	}()

	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			return true, err
		}
		_ = conn.SetReadDeadline(time.Now().Add(heartbeat * 5 / 2))
		if mt == websocket.BinaryMessage {
			// 文件传输帧：走独立的二进制通道，不与文本 JSON 消息混用
			if ok, ferr := a.transfer.OnFrame(ctx, data); ok {
				if ferr != nil {
					logkit.Error(fmt.Sprintf("处理传输帧失败: %v", ferr))
				}
				continue
			}
			logkit.Error("收到无法识别的二进制帧，已丢弃")
			continue
		}
		if mt != websocket.TextMessage {
			continue
		}
		var env Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			logkit.Error(fmt.Sprintf("收到无法解析的消息: %v", err))
			continue
		}
		switch env.Type {
		case TypeCmd:
			if err := a.verifyInbound(&env); err != nil {
				logkit.Error(fmt.Sprintf("拒绝指令消息: %v", err))
				a.audit.Write(AuditEntry{TS: time.Now().Unix(), MsgID: env.MsgID, Status: "rejected", Error: err.Error()})
				continue
			}
			a.dispatchCmd(sess, &env)
		case TypePlanUpdate:
			if err := a.verifyInbound(&env); err != nil {
				logkit.Error(fmt.Sprintf("拒绝巡检计划消息: %v", err))
				continue
			}
			a.handlePlanUpdate(&env)
		default:
			logkit.Debug(fmt.Sprintf("忽略消息类型 %q", env.Type))
		}
	}
}

func (a *Agent) verifyInbound(env *Envelope) error {
	return VerifySignedEnvelope(env, VerifyPolicy{
		Now:        time.Now(),
		NodeID:     a.cfg.NodeID,
		PublicKeys: a.pubKeys,
		Nonces:     a.nonces,
	})
}

func (a *Agent) waitWelcome(sess *session) (WelcomePayload, error) {
	for {
		mt, data, err := sess.conn.ReadMessage()
		if err != nil {
			return WelcomePayload{}, fmt.Errorf("等待 welcome 失败: %w", err)
		}
		if mt != websocket.TextMessage {
			continue
		}
		var env Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			return WelcomePayload{}, fmt.Errorf("welcome 消息格式错误: %w", err)
		}
		if env.Type != TypeWelcome {
			return WelcomePayload{}, fmt.Errorf("期望 welcome，收到 %q", env.Type)
		}
		if env.V != ProtocolVersion || env.NodeID != a.cfg.NodeID {
			return WelcomePayload{}, errors.New("welcome 节点或协议版本不匹配")
		}
		var p WelcomePayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return WelcomePayload{}, fmt.Errorf("welcome 负载无效: %w", err)
		}
		return p, nil
	}
}

func (a *Agent) buildHello() (*Envelope, error) {
	host, _ := os.Hostname()
	return NewEnvelope(TypeHello, a.cfg.NodeID, HelloPayload{
		Hostname:     host,
		AgentVersion: AgentVersion,
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		PlanVersion:  a.scheduler.PlanVersion(),
		Actions:      a.registry.Capabilities(a.policy),
	})
}

func (a *Agent) heartbeatLoop(sess *session) {
	interval := time.Duration(a.heartbeatIntervalS()) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-sess.ctx.Done():
			return
		case <-ticker.C:
			hb := HeartbeatPayload{
				ProbeSummary: a.scheduler.Summary(),
				PlanVersion:  a.scheduler.PlanVersion(),
			}
			if mem, err := sysinfo.Memory(); err == nil {
				hb.MemUsedPct = mem.UsedPercent
			}
			env, err := NewEnvelope(TypeHeartbeat, a.cfg.NodeID, hb)
			if err != nil {
				logkit.Error("构造心跳失败: " + err.Error())
				continue
			}
			if err := sess.writeEnvelope(env); err != nil {
				logkit.Error("发送心跳失败: " + err.Error())
				_ = sess.conn.Close()
				return
			}
		}
	}
}

func (a *Agent) reportLoop(sess *session) {
	interval := time.Duration(a.reportIntervalS()) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-sess.ctx.Done():
			return
		case <-ticker.C:
			if !a.flushReports(sess, "interval") {
				return
			}
		case <-a.scheduler.ReportNow():
			if !a.flushReports(sess, "state_change") {
				return
			}
		}
	}
}

func (a *Agent) flushReports(sess *session, trigger string) bool {
	results, dropped := a.scheduler.TakePending()
	if len(results) == 0 && dropped == 0 {
		return true
	}
	if results == nil {
		results = []ProbeResult{}
	}
	payload := ProbeReportPayload{
		PlanVersion: a.scheduler.PlanVersion(),
		Trigger:     trigger,
		Dropped:     dropped,
		Results:     results,
	}
	env, err := NewEnvelope(TypeProbeReport, a.cfg.NodeID, payload)
	if err != nil {
		a.scheduler.Requeue(results, dropped)
		return true
	}
	if err := sess.writeEnvelope(env); err != nil {
		a.scheduler.Requeue(results, dropped)
		logkit.Error("上报探活结果失败: " + err.Error())
		_ = sess.conn.Close()
		return false
	}
	return true
}

func (a *Agent) handlePlanUpdate(env *Envelope) {
	var plan PlanUpdatePayload
	if err := json.Unmarshal(env.Payload, &plan); err != nil {
		logkit.Error(fmt.Sprintf("巡检计划负载无效: %v", err))
		return
	}
	if err := a.scheduler.ApplyPlan(plan, true); err != nil {
		logkit.Error(fmt.Sprintf("应用巡检计划失败(version=%d): %v", plan.PlanVersion, err))
		return
	}
	logkit.Info(fmt.Sprintf("已应用巡检计划 version=%d 检查项=%d", plan.PlanVersion, len(plan.Checks)))
}

func (a *Agent) dispatchCmd(sess *session, env *Envelope) {
	// 前置状态必须在派发前同步建立：中心可能在指令结果回来之前就发传输帧
	if status, errMsg, failed := a.prepareCmd(sess.ctx, env); failed {
		start := time.Now()
		var payload CmdPayload
		if err := json.Unmarshal(env.Payload, &payload); err != nil || payload.CmdID == "" {
			return
		}
		res := CmdResultPayload{
			CmdID: payload.CmdID, ReplyTo: env.MsgID, Status: status,
			Error: errMsg, DurationMS: time.Since(start).Milliseconds(),
		}
		a.audit.Write(AuditEntry{
			TS: start.Unix(), CmdID: payload.CmdID, MsgID: env.MsgID, Action: payload.Action,
			IssuedBy: payload.IssuedBy, Status: status, Error: res.Error,
		})
		a.sendCmdResult(sess, &res)
		return
	}
	select {
	case a.cmdSem <- struct{}{}:
		go func() {
			defer func() { <-a.cmdSem }()
			a.handleCmd(sess, env)
		}()
	default:
		start := time.Now()
		var payload CmdPayload
		if err := json.Unmarshal(env.Payload, &payload); err != nil || payload.CmdID == "" {
			return
		}
		res := CmdResultPayload{
			CmdID: payload.CmdID, ReplyTo: env.MsgID, Status: ResultError,
			Error: "命令并发数超过上限", DurationMS: time.Since(start).Milliseconds(),
		}
		a.audit.Write(AuditEntry{
			TS: start.Unix(), CmdID: payload.CmdID, MsgID: env.MsgID, Action: payload.Action,
			IssuedBy: payload.IssuedBy, Status: ResultError, Error: res.Error,
		})
		a.sendCmdResult(sess, &res)
	}
}

// releaseCmdSession 指令失败时释放动作预先建立的前置状态（如传输会话）。
func (a *Agent) releaseCmdSession(action *Action, payload CmdPayload) {
	if action == nil || action.Release == nil {
		return
	}
	params, err := action.Validate(payload.Params)
	if err != nil {
		return
	}
	action.Release(a.actionEnv, params)
}

// prepareCmd 在指令派发前同步校验并建立前置状态（如文件推送的传输会话登记）。
// 返回值：状态码（空表示通过）、错误信息、是否失败。
// 这里必须做与 executeCmd 相同的检查，否则被拒绝的指令也会登记出传输会话。
func (a *Agent) prepareCmd(ctx context.Context, env *Envelope) (string, string, bool) {
	var payload CmdPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return ResultInvalid, "指令负载无效", true
	}
	action, ok := a.registry.Get(payload.Action)
	if !ok {
		// 未知动作由执行阶段返回 unknown_action，这里不拦
		return "", "", false
	}
	params, err := action.Validate(payload.Params)
	if err != nil {
		return ResultInvalid, "参数校验失败: " + err.Error(), true
	}
	if err := a.policy.Authorize(action, params); err != nil {
		return ResultDenied, err.Error(), true
	}
	if action.Risk == RiskWrite && strings.TrimSpace(payload.ApprovalID) == "" {
		return ResultDenied, "写动作缺少 approval_id", true
	}
	if action.PreRun == nil {
		return "", "", false
	}
	if err := action.PreRun(ctx, a.actionEnv, params); err != nil {
		return ResultError, err.Error(), true
	}
	return "", "", false
}

func (a *Agent) handleCmd(sess *session, env *Envelope) {
	start := time.Now()
	var payload CmdPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil ||
		strings.TrimSpace(payload.CmdID) == "" || strings.TrimSpace(payload.Action) == "" {
		logkit.Error("指令负载无效：缺少 cmd_id 或 action")
		a.audit.Write(AuditEntry{TS: start.Unix(), MsgID: env.MsgID, Status: ResultInvalid, Error: "指令负载无效"})
		return
	}
	if cached, duplicate := a.tracker.Begin(payload.CmdID); duplicate {
		if cached != nil {
			a.sendCmdResult(sess, cached)
		}
		return
	}
	res := a.executeCmd(sess.ctx, env, payload, start)
	a.tracker.Finish(payload.CmdID, &res)
	a.sendCmdResult(sess, &res)
}

func (a *Agent) executeCmd(ctx context.Context, env *Envelope, payload CmdPayload, start time.Time) CmdResultPayload {
	res := CmdResultPayload{CmdID: payload.CmdID, ReplyTo: env.MsgID}
	action, ok := a.registry.Get(payload.Action)
	if !ok {
		return a.commandFailed(res, env, payload, start, ResultUnknownAction, fmt.Sprintf("未知动作 %q", payload.Action))
	}
	params, err := action.Validate(payload.Params)
	if err != nil {
		a.releaseCmdSession(action, payload)
		return a.commandFailed(res, env, payload, start, ResultInvalid, "参数校验失败: "+err.Error())
	}
	if err := a.policy.Authorize(action, params); err != nil {
		a.releaseCmdSession(action, payload)
		return a.commandFailed(res, env, payload, start, ResultDenied, err.Error())
	}
	if action.Risk == RiskWrite && strings.TrimSpace(payload.ApprovalID) == "" {
		a.releaseCmdSession(action, payload)
		return a.commandFailed(res, env, payload, start, ResultDenied, "写动作缺少 approval_id")
	}
	runCtx, cancel := context.WithTimeout(ctx, action.Timeout)
	defer cancel()
	data, err := action.Run(runCtx, a.actionEnv, params)
	if err != nil {
		a.releaseCmdSession(action, payload)
		status := ResultError
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			status = ResultTimeout
		}
		return a.commandFailed(res, env, payload, start, status, err.Error())
	}
	data, truncated := truncateResultData(data, action.MaxOutput)
	res.Status = ResultOK
	res.Truncated = truncated
	res.Data = data
	res.DurationMS = time.Since(start).Milliseconds()
	a.audit.Write(AuditEntry{
		TS: start.Unix(), CmdID: payload.CmdID, MsgID: env.MsgID, Action: payload.Action,
		IssuedBy: payload.IssuedBy, ParamsSHA256: hashParams(payload.Params),
		Status: ResultOK, DurationMS: res.DurationMS,
	})
	return res
}

func (a *Agent) commandFailed(res CmdResultPayload, env *Envelope, payload CmdPayload, start time.Time, status, errMsg string) CmdResultPayload {
	res.Status = status
	res.Error = errMsg
	res.DurationMS = time.Since(start).Milliseconds()
	a.audit.Write(AuditEntry{
		TS: start.Unix(), CmdID: payload.CmdID, MsgID: env.MsgID, Action: payload.Action,
		IssuedBy: payload.IssuedBy, ParamsSHA256: hashParams(payload.Params),
		Status: status, DurationMS: res.DurationMS, Error: errMsg,
	})
	return res
}

func (a *Agent) sendCmdResult(sess *session, res *CmdResultPayload) {
	env, err := NewEnvelope(TypeCmdResult, a.cfg.NodeID, res)
	if err != nil {
		logkit.Error("构造指令结果失败: " + err.Error())
		return
	}
	if err := sess.writeEnvelope(env); err != nil {
		logkit.Error("回传指令结果失败: " + err.Error())
		_ = sess.conn.Close()
	}
}

func hashParams(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func truncateResultData(data any, maxBytes int) (any, bool) {
	if data == nil {
		return nil, false
	}
	if maxBytes <= 0 {
		maxBytes = MaxOutputBytes
	}
	b, err := json.Marshal(data)
	if err != nil {
		return map[string]any{"error": "结果序列化失败"}, false
	}
	if len(b) <= maxBytes {
		return data, false
	}
	cut := maxBytes - 1024
	if cut < 0 {
		cut = 0
	}
	if cut > len(b) {
		cut = len(b)
	}
	return map[string]any{"truncated": true, "size_bytes": len(b), "preview": string(b[:cut])}, true
}

func (a *Agent) setIntervals(heartbeatS, reportS int) {
	a.intervalsMu.Lock()
	defer a.intervalsMu.Unlock()
	if heartbeatS >= 1 && heartbeatS <= 300 {
		a.heartbeatSec = heartbeatS
	}
	if reportS >= 1 && reportS <= 3600 {
		a.reportSec = reportS
	}
}

func (a *Agent) heartbeatIntervalS() int {
	a.intervalsMu.RLock()
	defer a.intervalsMu.RUnlock()
	return a.heartbeatSec
}

func (a *Agent) reportIntervalS() int {
	a.intervalsMu.RLock()
	defer a.intervalsMu.RUnlock()
	return a.reportSec
}

type cmdTracker struct {
	mu    sync.Mutex
	ttl   time.Duration
	items map[string]*trackedCmd
}

type trackedCmd struct {
	done   bool
	result *CmdResultPayload
	at     time.Time
}

func newCmdTracker(ttl time.Duration) *cmdTracker {
	return &cmdTracker{ttl: ttl, items: map[string]*trackedCmd{}}
}

// Begin 登记 cmd_id：重复指令返回 true（已完成的附带缓存结果），首次返回 false。
func (t *cmdTracker) Begin(cmdID string) (*CmdResultPayload, bool) {
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, v := range t.items {
		if now.Sub(v.at) > t.ttl {
			delete(t.items, k)
		}
	}
	if it, ok := t.items[cmdID]; ok {
		if it.done && it.result != nil {
			cp := *it.result
			return &cp, true
		}
		return nil, true
	}
	t.items[cmdID] = &trackedCmd{at: now}
	return nil, false
}

// Finish 记录 cmd_id 的最终结果，供重复指令幂等回放。
func (t *cmdTracker) Finish(cmdID string, res *CmdResultPayload) {
	if res == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	it, ok := t.items[cmdID]
	if !ok {
		it = &trackedCmd{}
		t.items[cmdID] = it
	}
	cp := *res
	it.done = true
	it.result = &cp
	it.at = time.Now()
}
