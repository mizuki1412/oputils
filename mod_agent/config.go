package mod_agent

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/viper"
	"oputils/common/dbutil"
)

// Config 对应 config.yaml 中的 agent 节点。
type Config struct {
	Center          CenterConfig  `mapstructure:"center"`
	NodeID          string        `mapstructure:"node_id"`
	StateDir        string        `mapstructure:"state_dir"`
	HeartbeatS      int           `mapstructure:"heartbeat_s"`
	ReportIntervalS int           `mapstructure:"report_interval_s"`
	DenyActions     []string      `mapstructure:"deny_actions"`
	AllowedWrites   []WriteRule   `mapstructure:"allowed_writes"`
	DBConns         []dbutil.Conn `mapstructure:"db_conns"`
	// FileRoots 允许终端访问的文件根目录；为空表示不开放任何文件类动作。
	FileRoots []string `mapstructure:"file_roots"`
}

// CenterConfig 运维中心接入配置。
type CenterConfig struct {
	URL        string   `mapstructure:"url"`
	Token      string   `mapstructure:"token"`
	TokenFile  string   `mapstructure:"token_file"`
	PublicKeys []string `mapstructure:"public_keys"`
}

// WriteRule 写动作的本地开放规则：动作名 + 对象白名单。
type WriteRule struct {
	Action   string   `mapstructure:"action"`
	Services []string `mapstructure:"services"`
	// Paths 写文件类动作允许写入的路径白名单（file.push 使用）。
	Paths []string `mapstructure:"paths"`
}

// LoadConfig 读取 config.yaml 的 agent 配置并做默认值与合法性归一化。
func LoadConfig() (Config, error) {
	var cfg Config
	if err := viper.GetViper().UnmarshalKey("agent", &cfg); err != nil {
		return cfg, fmt.Errorf("解析 agent 配置失败: %w", err)
	}
	return NormalizeConfig(cfg)
}

// NormalizeConfig 填充默认值并校验配置。
func NormalizeConfig(cfg Config) (Config, error) {
	cfg.NodeID = strings.TrimSpace(cfg.NodeID)
	if cfg.NodeID == "" {
		if h, err := os.Hostname(); err == nil {
			cfg.NodeID = strings.TrimSpace(h)
		}
		if cfg.NodeID == "" {
			cfg.NodeID = "node"
		}
	}
	cfg.Center.URL = strings.TrimSpace(cfg.Center.URL)
	if err := ValidateCenterURL(cfg.Center.URL); err != nil {
		return cfg, err
	}
	cfg.Center.Token = strings.TrimSpace(cfg.Center.Token)
	tokenFile := strings.TrimSpace(cfg.Center.TokenFile)
	if cfg.Center.Token == "" && tokenFile != "" {
		b, err := os.ReadFile(tokenFile)
		if err != nil {
			return cfg, fmt.Errorf("读取 token_file 失败: %w", err)
		}
		cfg.Center.Token = strings.TrimSpace(string(b))
	}
	if cfg.Center.Token == "" {
		return cfg, errors.New("agent.center.token 或 token_file 不能为空")
	}
	if len(cfg.Center.PublicKeys) == 0 {
		return cfg, errors.New("agent.center.public_keys 不能为空")
	}
	cfg.StateDir = strings.TrimSpace(cfg.StateDir)
	if cfg.StateDir == "" {
		cfg.StateDir = "agent-state"
	}
	if cfg.HeartbeatS <= 0 {
		cfg.HeartbeatS = 20
	}
	if cfg.HeartbeatS > 300 {
		cfg.HeartbeatS = 300
	}
	if cfg.ReportIntervalS <= 0 {
		cfg.ReportIntervalS = 30
	}
	if cfg.ReportIntervalS > 3600 {
		cfg.ReportIntervalS = 3600
	}
	conns, err := normalizeDBConns(cfg.DBConns)
	if err != nil {
		return cfg, err
	}
	cfg.DBConns = conns
	return cfg, nil
}

// ValidateCenterURL 要求中心地址使用 wss://；仅本机回环地址允许明文 ws:// 便于本地 mock 联调。
func ValidateCenterURL(raw string) error {
	if raw == "" {
		return errors.New("agent.center.url 不能为空")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("agent.center.url 无效: %q", raw)
	}
	switch u.Scheme {
	case "wss":
		return nil
	case "ws":
		switch u.Hostname() {
		case "localhost", "127.0.0.1", "::1":
			return nil
		}
		return errors.New("非本机回环地址必须使用 wss://（明文 ws:// 仅允许本地 mock 联调）")
	default:
		return fmt.Errorf("agent.center.url 仅支持 wss://，当前为 %q", u.Scheme)
	}
}

func normalizeDBConns(conns []dbutil.Conn) ([]dbutil.Conn, error) {
	seen := map[string]bool{}
	out := make([]dbutil.Conn, 0, len(conns))
	for i, c := range conns {
		c.Name = strings.TrimSpace(c.Name)
		c.Driver = strings.ToLower(strings.TrimSpace(c.Driver))
		c.Host = strings.TrimSpace(c.Host)
		c.Port = strings.TrimSpace(c.Port)
		c.User = strings.TrimSpace(c.User)
		c.Password = strings.TrimSpace(c.Password)
		c.Database = strings.TrimSpace(c.Database)
		c.SSLMode = strings.ToLower(strings.TrimSpace(c.SSLMode))
		if c.Port == "" {
			switch c.Driver {
			case "mysql":
				c.Port = "3306"
			case "postgres":
				c.Port = "5432"
			}
		}
		if c.SSLMode == "" {
			c.SSLMode = "disable"
		}
		if c.Name == "" {
			c.Name = fmt.Sprintf("db-%d", i+1)
		}
		if seen[c.Name] {
			return nil, fmt.Errorf("db_conns 名称重复: %s", c.Name)
		}
		seen[c.Name] = true
		if err := c.Validate(); err != nil {
			return nil, fmt.Errorf("db_conns[%s] 配置无效: %w", c.Name, err)
		}
		out = append(out, c)
	}
	return out, nil
}
