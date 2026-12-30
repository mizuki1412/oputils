package mod_agent

import (
	"encoding/json"
	"os"
	"sync"

	"github.com/mizuki1412/go-frame/pkg/service/logkit"
)

// AuditEntry 终端本地审计日志条目，所有指令裁决与执行结果都会留痕。
type AuditEntry struct {
	TS           int64  `json:"ts"`
	CmdID        string `json:"cmd_id,omitempty"`
	MsgID        string `json:"msg_id,omitempty"`
	Action       string `json:"action,omitempty"`
	IssuedBy     string `json:"issued_by,omitempty"`
	ParamsSHA256 string `json:"params_sha256,omitempty"`
	Status       string `json:"status"`
	DurationMS   int64  `json:"duration_ms,omitempty"`
	Error        string `json:"error,omitempty"`
}

// AuditLog 追加写 JSON Lines 审计日志；中心无法通过协议删除本地记录。
type AuditLog struct {
	mu   sync.Mutex
	path string
}

// NewAuditLog 创建审计日志写入器。
func NewAuditLog(path string) *AuditLog {
	return &AuditLog{path: path}
}

// Write 追加一条审计记录；写失败只告警，不影响指令结果回传。
func (l *AuditLog) Write(e AuditEntry) {
	if l == nil || l.path == "" {
		return
	}
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		logkit.Error("写入审计日志失败: " + err.Error())
		return
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		logkit.Error("写入审计日志失败: " + err.Error())
	}
}
