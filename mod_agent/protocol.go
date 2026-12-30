package mod_agent

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 协议常量：wss 上一条文本帧一条 JSON 消息，中心下发消息使用 Ed25519 签名。
const (
	ProtocolVersion = 1
	SignPrefix      = "oputils-agent-v1"

	DefaultCmdTTL = 60 * time.Second
	MaxCmdTTL     = 300 * time.Second
	MaxClockSkew  = 120 * time.Second

	MaxFrameBytes  = 1 << 20
	MaxOutputBytes = 256 << 10
)

// MsgType 消息类型。
type MsgType string

const (
	TypeHello       MsgType = "hello"
	TypeWelcome     MsgType = "welcome"
	TypeHeartbeat   MsgType = "heartbeat"
	TypeCmd         MsgType = "cmd"
	TypeCmdResult   MsgType = "cmd.result"
	TypePlanUpdate  MsgType = "plan.update"
	TypeProbeReport MsgType = "probe.report"
)

// Risk 动作风险级别。
type Risk string

const (
	RiskRead  Risk = "read"
	RiskWrite Risk = "write"
)

// 指令结果状态。
const (
	ResultOK            = "ok"
	ResultDenied        = "denied"
	ResultExpired       = "expired"
	ResultInvalid       = "invalid"
	ResultUnknownAction = "unknown_action"
	ResultTimeout       = "timeout"
	ResultError         = "error"
)

// 探活结果状态。
const (
	ProbeUp       = "up"
	ProbeDown     = "down"
	ProbeDegraded = "degraded"
)

// Envelope 所有消息共用的信封；中心下发的 cmd / plan.update 额外携带 expires_at、nonce、sig。
type Envelope struct {
	V         int             `json:"v"`
	Type      MsgType         `json:"type"`
	MsgID     string          `json:"msg_id"`
	NodeID    string          `json:"node_id"`
	TS        int64           `json:"ts"`
	ExpiresAt int64           `json:"expires_at,omitempty"`
	Nonce     string          `json:"nonce,omitempty"`
	Sig       string          `json:"sig,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// ActionCapability 终端在 hello 中上报的能力清单。
type ActionCapability struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	Risk    Risk   `json:"risk"`
	Enabled bool   `json:"enabled"`
}

// HelloPayload 终端上线注册信息。
type HelloPayload struct {
	Hostname     string             `json:"hostname"`
	AgentVersion string             `json:"agent_version"`
	OS           string             `json:"os"`
	Arch         string             `json:"arch"`
	PlanVersion  int                `json:"plan_version"`
	Actions      []ActionCapability `json:"actions"`
}

// WelcomePayload 中心对 hello 的应答，下发心跳/上报节奏与最新计划版本。
type WelcomePayload struct {
	ServerTime      int64 `json:"server_time"`
	HeartbeatS      int   `json:"heartbeat_s"`
	ReportIntervalS int   `json:"report_interval_s"`
	PlanVersion     int   `json:"plan_version"`
}

// ProbeSummary 心跳中的探活摘要。
type ProbeSummary struct {
	Total    int `json:"total"`
	Up       int `json:"up"`
	Down     int `json:"down"`
	Degraded int `json:"degraded"`
}

// HeartbeatPayload 终端周期心跳，只带轻量摘要。
type HeartbeatPayload struct {
	MemUsedPct   float64      `json:"mem_used_pct"`
	ProbeSummary ProbeSummary `json:"probe_summary"`
	PlanVersion  int          `json:"plan_version"`
}

// CmdPayload 中心下发的结构化动作指令：只给动作名与参数，不下发命令行或脚本。
type CmdPayload struct {
	CmdID      string          `json:"cmd_id"`
	Action     string          `json:"action"`
	Params     json.RawMessage `json:"params"`
	IssuedBy   string          `json:"issued_by"`
	ApprovalID string          `json:"approval_id,omitempty"`
	Reason     string          `json:"reason,omitempty"`
}

// CmdResultPayload 终端执行指令后的结果回传。
type CmdResultPayload struct {
	CmdID      string `json:"cmd_id"`
	ReplyTo    string `json:"reply_to"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	Truncated  bool   `json:"truncated"`
	Data       any    `json:"data,omitempty"`
	Error      string `json:"error,omitempty"`
}

// CheckSpec 单个巡检项配置。
type CheckSpec struct {
	ID            string          `json:"id"`
	Type          string          `json:"type"`
	IntervalS     int             `json:"interval_s"`
	TimeoutS      int             `json:"timeout_s"`
	FailThreshold int             `json:"fail_threshold,omitempty"`
	Params        json.RawMessage `json:"params,omitempty"`
}

// PlanUpdatePayload 中心下发的巡检计划（全量覆盖）。
type PlanUpdatePayload struct {
	PlanVersion int         `json:"plan_version"`
	Checks      []CheckSpec `json:"checks"`
}

// ProbeResult 单次探活结果。
type ProbeResult struct {
	CheckID             string         `json:"check_id"`
	Status              string         `json:"status"`
	LatencyMS           int64          `json:"latency_ms"`
	CheckedAt           int64          `json:"checked_at"`
	ConsecutiveFailures int            `json:"consecutive_failures"`
	Error               string         `json:"error,omitempty"`
	Detail              map[string]any `json:"detail,omitempty"`
}

// ProbeReportPayload 终端批量/状态翻转时上报的探活结果。
type ProbeReportPayload struct {
	PlanVersion int           `json:"plan_version"`
	Trigger     string        `json:"trigger"`
	Dropped     int           `json:"dropped"`
	Results     []ProbeResult `json:"results"`
}

// NewID 生成 16 字节随机消息 ID。
func NewID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewNonce 生成 8 字节随机防重放串。
func NewNonce() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewEnvelope 构造普通消息（终端→中心，或 welcome）。
func NewEnvelope(typ MsgType, nodeID string, payload any) (*Envelope, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("序列化 %s 负载失败: %w", typ, err)
	}
	return &Envelope{
		V:       ProtocolVersion,
		Type:    typ,
		MsgID:   NewID(),
		NodeID:  nodeID,
		TS:      time.Now().Unix(),
		Payload: raw,
	}, nil
}

// NewSignedEnvelope 构造中心下发的签名消息；ttl 超过 MaxCmdTTL 时会被截断到上限。
func NewSignedEnvelope(typ MsgType, nodeID string, payload any, ttl time.Duration, priv ed25519.PrivateKey) (*Envelope, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("签名私钥无效")
	}
	if ttl <= 0 {
		ttl = DefaultCmdTTL
	}
	if ttl > MaxCmdTTL {
		ttl = MaxCmdTTL
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("序列化 %s 负载失败: %w", typ, err)
	}
	now := time.Now().Unix()
	env := &Envelope{
		V:         ProtocolVersion,
		Type:      typ,
		MsgID:     NewID(),
		NodeID:    nodeID,
		TS:        now,
		ExpiresAt: now + int64(ttl/time.Second),
		Nonce:     NewNonce(),
		Payload:   raw,
	}
	if err := SignEnvelope(env, priv); err != nil {
		return nil, err
	}
	return env, nil
}

// SigningInput 签名原文：固定字段按换行拼接，末尾附 payload 原始字节。
// 终端必须对收到的 payload 原始字节验签，不能重新序列化。
func SigningInput(env *Envelope) []byte {
	var b strings.Builder
	b.WriteString(SignPrefix)
	b.WriteByte('\n')
	b.WriteString(strconv.Itoa(env.V))
	b.WriteByte('\n')
	b.WriteString(string(env.Type))
	b.WriteByte('\n')
	b.WriteString(env.MsgID)
	b.WriteByte('\n')
	b.WriteString(env.NodeID)
	b.WriteByte('\n')
	b.WriteString(strconv.FormatInt(env.TS, 10))
	b.WriteByte('\n')
	b.WriteString(strconv.FormatInt(env.ExpiresAt, 10))
	b.WriteByte('\n')
	b.WriteString(env.Nonce)
	b.WriteByte('\n')
	b.Write(env.Payload)
	return []byte(b.String())
}

// SignEnvelope 用中心私钥给消息签名。
func SignEnvelope(env *Envelope, priv ed25519.PrivateKey) error {
	if env == nil || len(priv) != ed25519.PrivateKeySize {
		return errors.New("签名参数无效")
	}
	env.Sig = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, SigningInput(env)))
	return nil
}

// VerifySignature 只做 Ed25519 验签，支持传入多把公钥（密钥轮换）。
func VerifySignature(env *Envelope, pubs ...ed25519.PublicKey) bool {
	if env == nil || env.Sig == "" {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(env.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	input := SigningInput(env)
	for _, pub := range pubs {
		if len(pub) == ed25519.PublicKeySize && ed25519.Verify(pub, input, sig) {
			return true
		}
	}
	return false
}

var (
	ErrBadEnvelope  = errors.New("消息格式错误")
	ErrBadSignature = errors.New("签名校验失败")
	ErrExpired      = errors.New("消息已过期")
	ErrClockSkew    = errors.New("消息时间偏差过大")
	ErrReplay       = errors.New("检测到重放消息")
)

// VerifyPolicy 校验中心签名消息所需参数。
type VerifyPolicy struct {
	Now          time.Time
	NodeID       string
	PublicKeys   []ed25519.PublicKey
	MaxClockSkew time.Duration
	MaxTTL       time.Duration
	Nonces       *NonceCache
}

// VerifySignedEnvelope 按固定顺序校验中心下发消息：格式、节点绑定、时间窗、签名、nonce 防重放。
func VerifySignedEnvelope(env *Envelope, p VerifyPolicy) error {
	if env == nil {
		return ErrBadEnvelope
	}
	if env.V != ProtocolVersion {
		return fmt.Errorf("%w: 不支持的协议版本 %d", ErrBadEnvelope, env.V)
	}
	if env.Type != TypeCmd && env.Type != TypePlanUpdate {
		return fmt.Errorf("%w: 不支持的下发类型 %q", ErrBadEnvelope, env.Type)
	}
	if env.MsgID == "" || env.Nonce == "" || len(env.Payload) == 0 {
		return ErrBadEnvelope
	}
	if env.NodeID != p.NodeID {
		return fmt.Errorf("%w: node_id 不匹配", ErrBadEnvelope)
	}
	if len(p.PublicKeys) == 0 {
		return errors.New("未配置中心公钥")
	}
	now := p.Now
	if now.IsZero() {
		now = time.Now()
	}
	skew := p.MaxClockSkew
	if skew <= 0 {
		skew = MaxClockSkew
	}
	maxTTL := p.MaxTTL
	if maxTTL <= 0 {
		maxTTL = MaxCmdTTL
	}
	ts := time.Unix(env.TS, 0)
	if now.Sub(ts) > skew || ts.Sub(now) > skew {
		return ErrClockSkew
	}
	exp := time.Unix(env.ExpiresAt, 0)
	if !now.Before(exp) {
		return ErrExpired
	}
	if env.ExpiresAt <= env.TS || exp.Sub(ts) > maxTTL {
		return fmt.Errorf("%w: 有效期超过上限", ErrBadEnvelope)
	}
	if !VerifySignature(env, p.PublicKeys...) {
		return ErrBadSignature
	}
	// 验签通过后再写入 nonce 缓存，避免未认证消息污染缓存。
	if p.Nonces != nil && !p.Nonces.Add(env.Nonce, exp) {
		return ErrReplay
	}
	return nil
}

// NonceCache 记录已见 nonce 直到其消息过期，用于防重放。
type NonceCache struct {
	mu   sync.Mutex
	seen map[string]int64
}

// NewNonceCache 创建防重放缓存。
func NewNonceCache() *NonceCache {
	return &NonceCache{seen: map[string]int64{}}
}

// Add 登记 nonce；若已存在返回 false。
func (c *NonceCache) Add(nonce string, exp time.Time) bool {
	if c == nil {
		return true
	}
	now := time.Now().Unix()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string]int64{}
	}
	for k, v := range c.seen {
		if v < now {
			delete(c.seen, k)
		}
	}
	if _, ok := c.seen[nonce]; ok {
		return false
	}
	c.seen[nonce] = exp.Unix()
	return true
}
