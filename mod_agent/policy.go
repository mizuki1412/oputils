package mod_agent

import (
	"fmt"
	"strings"
)

// Policy 终端本地策略：只读动作默认允许（可被 deny_actions 禁用），
// 写动作必须在 allowed_writes 中显式按动作 + 对象白名单开放，中心无法远程打开。
type Policy struct {
	deny   map[string]bool
	writes map[string]*WriteRule
}

// NewPolicy 根据配置构造本地策略。
func NewPolicy(cfg Config) *Policy {
	p := &Policy{
		deny:   map[string]bool{},
		writes: map[string]*WriteRule{},
	}
	for _, name := range cfg.DenyActions {
		if n := strings.TrimSpace(name); n != "" {
			p.deny[n] = true
		}
	}
	for i := range cfg.AllowedWrites {
		rule := cfg.AllowedWrites[i]
		name := strings.TrimSpace(rule.Action)
		if name == "" {
			continue
		}
		cp := WriteRule{Action: name}
		for _, svc := range rule.Services {
			if s := strings.TrimSpace(svc); s != "" {
				cp.Services = append(cp.Services, s)
			}
		}
		for _, p := range rule.Paths {
			if s := strings.TrimSpace(p); s != "" {
				cp.Paths = append(cp.Paths, s)
			}
		}
		p.writes[name] = &cp
	}
	return p
}

// IsDenied 动作是否被本地 deny_actions 禁用。
func (p *Policy) IsDenied(action string) bool {
	if p == nil {
		return false
	}
	return p.deny[action]
}

// WriteRule 查询写动作是否在本地白名单中，并返回其对象白名单。
func (p *Policy) WriteRule(action string) (*WriteRule, bool) {
	if p == nil {
		return nil, false
	}
	rule, ok := p.writes[action]
	if !ok {
		return nil, false
	}
	cp := *rule
	return &cp, true
}

// Authorize 校验动作当前是否允许执行。
func (p *Policy) Authorize(a *Action, params any) error {
	if a == nil {
		return fmt.Errorf("动作不存在")
	}
	if p != nil && p.deny[a.Name] {
		return fmt.Errorf("动作 %s 已被本地 deny_actions 禁用", a.Name)
	}
	if a.Risk == RiskRead {
		return nil
	}
	if a.Risk != RiskWrite {
		return fmt.Errorf("动作 %s 的风险级别未知", a.Name)
	}
	rule, ok := p.WriteRule(a.Name)
	if !ok {
		return fmt.Errorf("写动作 %s 未在本地白名单开启", a.Name)
	}
	if a.AuthorizeWrite == nil {
		return fmt.Errorf("写动作 %s 缺少对象白名单校验，已拒绝", a.Name)
	}
	return a.AuthorizeWrite(rule, params)
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
