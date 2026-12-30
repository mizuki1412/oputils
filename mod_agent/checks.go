package mod_agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"oputils/common/dbutil"
	"oputils/common/netutil"
	"oputils/common/sysinfo"
)

// 巡检检查类型。
const (
	CheckSystem  = "system"
	CheckProcess = "process"
	CheckTCP     = "tcp"
	CheckHTTP    = "http"
	CheckDB      = "db"
)

// DefaultFailThreshold 连续失败多少次才判定为 down。
const DefaultFailThreshold = 3

var checkIDRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// ProcessCheckParams 进程/服务/端口检查参数，至少指定一项，任一命中即视为存活。
type ProcessCheckParams struct {
	Unit  string `json:"unit,omitempty"`
	Match string `json:"match,omitempty"`
	Port  int    `json:"port,omitempty"`
}

// TCPCheckParams TCP 探活参数。
type TCPCheckParams struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

// HTTPCheckParams HTTP(S) 探活参数。
type HTTPCheckParams struct {
	URL               string `json:"url"`
	Method            string `json:"method,omitempty"`
	ExpectStatus      int    `json:"expect_status,omitempty"`
	ExpectBody        string `json:"expect_body,omitempty"`
	TLSExpiryWarnDays int    `json:"tls_expiry_warn_days,omitempty"`
}

// DBCheckParams 数据库探活参数：conn 引用终端本地 db_conns 的名称，凭据不上传中心。
type DBCheckParams struct {
	Conn string `json:"conn"`
}

// ValidateCheckSpec 校验检查项配置并填充默认值到副本。
func ValidateCheckSpec(spec CheckSpec) error {
	if !checkIDRe.MatchString(spec.ID) {
		return errors.New("id 不合法（仅允许字母、数字、下划线、点、短横线，长度 1-64）")
	}
	if spec.IntervalS < 1 || spec.IntervalS > 3600 {
		return errors.New("interval_s 需在 1-3600 之间")
	}
	if spec.TimeoutS < 1 || spec.TimeoutS > 600 || spec.TimeoutS > spec.IntervalS {
		return errors.New("timeout_s 需在 1-600 之间且不超过 interval_s")
	}
	if spec.FailThreshold < 0 || spec.FailThreshold > 10 {
		return errors.New("fail_threshold 需在 1-10 之间")
	}
	switch spec.Type {
	case CheckSystem:
		var p struct{}
		if err := strictDecode(spec.Params, &p); err != nil {
			return fmt.Errorf("system 参数无效: %w", err)
		}
		return nil
	case CheckProcess:
		var p ProcessCheckParams
		if err := strictDecode(spec.Params, &p); err != nil {
			return fmt.Errorf("process 参数无效: %w", err)
		}
		if p.Unit == "" && p.Match == "" && p.Port == 0 {
			return errors.New("process 参数需至少指定 unit、match、port 之一")
		}
		if p.Unit != "" && !serviceNameRe.MatchString(p.Unit) {
			return errors.New("process.unit 名称不合法")
		}
		if len(p.Match) > 128 {
			return errors.New("process.match 长度不能超过 128")
		}
		if p.Port < 0 || p.Port > 65535 {
			return errors.New("process.port 不合法")
		}
		return nil
	case CheckTCP:
		var p TCPCheckParams
		if err := strictDecode(spec.Params, &p); err != nil {
			return fmt.Errorf("tcp 参数无效: %w", err)
		}
		if !netutil.ValidHost(p.Host) {
			return fmt.Errorf("tcp.host %q 不合法", p.Host)
		}
		if !netutil.IsValidPort(strconv.Itoa(p.Port)) {
			return fmt.Errorf("tcp.port %d 不合法", p.Port)
		}
		return nil
	case CheckHTTP:
		var p HTTPCheckParams
		if err := strictDecode(spec.Params, &p); err != nil {
			return fmt.Errorf("http 参数无效: %w", err)
		}
		if p.URL == "" {
			return errors.New("http.url 不能为空")
		}
		u, err := url.Parse(p.URL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("http.url 无效: %q", p.URL)
		}
		if p.Method != "" && p.Method != http.MethodGet && p.Method != http.MethodHead {
			return fmt.Errorf("http.method 仅支持 GET/HEAD，当前为 %q", p.Method)
		}
		if p.ExpectStatus != 0 && (p.ExpectStatus < 100 || p.ExpectStatus > 599) {
			return errors.New("http.expect_status 不合法")
		}
		if len(p.ExpectBody) > 256 {
			return errors.New("http.expect_body 长度不能超过 256")
		}
		if p.TLSExpiryWarnDays < 0 || p.TLSExpiryWarnDays > 365 {
			return errors.New("http.tls_expiry_warn_days 需在 0-365 之间")
		}
		return nil
	case CheckDB:
		var p DBCheckParams
		if err := strictDecode(spec.Params, &p); err != nil {
			return fmt.Errorf("db 参数无效: %w", err)
		}
		if p.Conn == "" {
			return errors.New("db.conn 不能为空")
		}
		if !checkIDRe.MatchString(p.Conn) {
			return errors.New("db.conn 名称不合法")
		}
		return nil
	default:
		return fmt.Errorf("未知检查类型 %q", spec.Type)
	}
}

type checkEnv struct {
	dbConns map[string]dbutil.Conn
}

type checkOutcome struct {
	Failed   bool
	Degraded bool
	Error    string
	Detail   map[string]any
}

func (e *checkEnv) Execute(ctx context.Context, spec CheckSpec) checkOutcome {
	detail, degraded, err := e.run(ctx, spec)
	if err != nil {
		return checkOutcome{Failed: true, Error: err.Error(), Detail: detail}
	}
	if degraded {
		return checkOutcome{Degraded: true, Detail: detail}
	}
	return checkOutcome{Detail: detail}
}

func (e *checkEnv) run(ctx context.Context, spec CheckSpec) (map[string]any, bool, error) {
	switch spec.Type {
	case CheckSystem:
		return runSystemCheck(ctx)
	case CheckProcess:
		return runProcessCheck(ctx, spec.Params)
	case CheckTCP:
		return runTCPCheck(ctx, spec.Params)
	case CheckHTTP:
		return runHTTPCheck(ctx, spec.Params)
	case CheckDB:
		return e.runDBCheck(ctx, spec.Params)
	default:
		return nil, false, fmt.Errorf("未知检查类型 %q", spec.Type)
	}
}

func runSystemCheck(ctx context.Context) (map[string]any, bool, error) {
	si, _ := sysinfo.Collect()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	disks := map[string]float64{}
	for _, d := range si.Disks {
		disks[d.Mount] = d.UsedPercent
	}
	detail := map[string]any{
		"hostname":      si.Hostname,
		"cpu_percent":   si.CPUPercent,
		"mem_percent":   si.MemPercent,
		"load_avg":      si.LoadAvg,
		"uptime_s":      si.UptimeSeconds,
		"disk_used_pct": disks,
	}
	return detail, false, nil
}

func runProcessCheck(ctx context.Context, raw json.RawMessage) (map[string]any, bool, error) {
	var p ProcessCheckParams
	if err := strictDecode(raw, &p); err != nil {
		return nil, false, fmt.Errorf("process 参数无效: %w", err)
	}
	detail := map[string]any{}
	matched := false
	if p.Unit != "" {
		if runtime.GOOS != "linux" {
			detail["unit_state"] = "unsupported"
		} else {
			out, err := exec.CommandContext(ctx, "systemctl", "is-active", p.Unit).Output()
			state := strings.TrimSpace(string(out))
			detail["unit_state"] = state
			if err == nil && state == "active" {
				matched = true
			}
		}
	}
	if p.Match != "" {
		_, total, err := sysinfo.ProcessList(p.Match, 20)
		if err != nil {
			detail["process_error"] = err.Error()
		} else {
			detail["process_count"] = total
			if total > 0 {
				matched = true
			}
		}
	}
	if p.Port > 0 {
		d := net.Dialer{Timeout: 2 * time.Second}
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p.Port)))
		if err == nil {
			_ = conn.Close()
			detail["port_open"] = true
			matched = true
		} else {
			detail["port_open"] = false
		}
	}
	if !matched {
		return detail, false, errors.New("进程/服务/端口均未命中")
	}
	return detail, false, nil
}

func runTCPCheck(ctx context.Context, raw json.RawMessage) (map[string]any, bool, error) {
	var p TCPCheckParams
	if err := strictDecode(raw, &p); err != nil {
		return nil, false, fmt.Errorf("tcp 参数无效: %w", err)
	}
	addr := netutil.JoinHostPort(p.Host, strconv.Itoa(p.Port))
	start := time.Now()
	d := net.Dialer{}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return map[string]any{"addr": addr}, false, fmt.Errorf("TCP 连接失败: %w", err)
	}
	_ = conn.Close()
	return map[string]any{"addr": addr, "connect_ms": time.Since(start).Milliseconds()}, false, nil
}

func runHTTPCheck(ctx context.Context, raw json.RawMessage) (map[string]any, bool, error) {
	var p HTTPCheckParams
	if err := strictDecode(raw, &p); err != nil {
		return nil, false, fmt.Errorf("http 参数无效: %w", err)
	}
	method := p.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, p.URL, nil)
	if err != nil {
		return nil, false, fmt.Errorf("构造 HTTP 请求失败: %w", err)
	}
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return map[string]any{"url": p.URL}, false, fmt.Errorf("HTTP 请求失败: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	detail := map[string]any{
		"url":         p.URL,
		"http_status": resp.StatusCode,
		"latency_ms":  time.Since(start).Milliseconds(),
	}
	if p.ExpectStatus > 0 {
		if resp.StatusCode != p.ExpectStatus {
			return detail, false, fmt.Errorf("状态码 %d，期望 %d", resp.StatusCode, p.ExpectStatus)
		}
	} else if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return detail, false, fmt.Errorf("状态码 %d 非 2xx", resp.StatusCode)
	}
	if p.ExpectBody != "" && !bytes.Contains(body, []byte(p.ExpectBody)) {
		return detail, false, fmt.Errorf("响应未包含关键字 %q", p.ExpectBody)
	}
	degraded := false
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 && p.TLSExpiryWarnDays > 0 {
		cert := resp.TLS.PeerCertificates[0]
		days := int(time.Until(cert.NotAfter).Hours() / 24)
		detail["tls_days_left"] = days
		if days <= p.TLSExpiryWarnDays {
			degraded = true
		}
	}
	return detail, degraded, nil
}

func (e *checkEnv) runDBCheck(ctx context.Context, raw json.RawMessage) (map[string]any, bool, error) {
	var p DBCheckParams
	if err := strictDecode(raw, &p); err != nil {
		return nil, false, fmt.Errorf("db 参数无效: %w", err)
	}
	conn, ok := e.dbConns[p.Conn]
	if !ok {
		return map[string]any{"conn": p.Conn}, false, fmt.Errorf("未找到数据库连接 %q", p.Conn)
	}
	timeout := 5 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if left := time.Until(dl); left < timeout {
			timeout = left
		}
	}
	res, err := dbutil.Ping(ctx, conn, timeout)
	if err != nil {
		return map[string]any{"conn": p.Conn, "driver": conn.Driver}, false, err
	}
	return map[string]any{"conn": p.Conn, "driver": res.Driver, "latency_ms": res.LatencyMS}, false, nil
}
