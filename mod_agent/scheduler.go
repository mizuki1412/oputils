package mod_agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mizuki1412/go-frame/pkg/service/logkit"
	"oputils/common/dbutil"
)

const (
	maxPendingResults = 1000
	planFileName      = "plan.json"
)

var (
	// ErrStalePlan 计划版本未递增。
	ErrStalePlan = errors.New("巡检计划版本未递增")
	// ErrPlanNotStarted 调度器尚未启动。
	ErrPlanNotStarted = errors.New("巡检调度器尚未启动")
)

// Scheduler 负责巡检计划持久化、本地周期调度、状态聚合与结果缓冲。
type Scheduler struct {
	mu       sync.Mutex
	stateDir string
	env      *checkEnv
	plan     PlanUpdatePayload
	hasPlan  bool
	states   map[string]string
	failures map[string]int
	pending  []ProbeResult
	dropped  int
	reportCh chan struct{}
	ctx      context.Context
	running  bool
	gen      uint64
	cancel   context.CancelFunc
}

// NewScheduler 创建调度器并加载本地持久化的巡检计划（如果存在且合法）。
func NewScheduler(stateDir string, dbConns []dbutil.Conn) *Scheduler {
	conns := make(map[string]dbutil.Conn, len(dbConns))
	for _, c := range dbConns {
		conns[c.Name] = c
	}
	s := &Scheduler{
		stateDir: stateDir,
		env:      &checkEnv{dbConns: conns},
		states:   map[string]string{},
		failures: map[string]int{},
		reportCh: make(chan struct{}, 1),
	}
	s.loadPersistedPlan()
	return s
}

func (s *Scheduler) planPath() string {
	return filepath.Join(s.stateDir, planFileName)
}

func (s *Scheduler) loadPersistedPlan() {
	b, err := os.ReadFile(s.planPath())
	if err != nil {
		return
	}
	var p PlanUpdatePayload
	if err := json.Unmarshal(b, &p); err != nil {
		logkit.Error(fmt.Sprintf("忽略损坏的本地巡检计划 %s: %v", s.planPath(), err))
		return
	}
	if err := s.validatePlan(p); err != nil {
		logkit.Error(fmt.Sprintf("忽略无效的本地巡检计划 %s: %v", s.planPath(), err))
		return
	}
	s.plan = clonePlan(p)
	s.hasPlan = true
	logkit.Info(fmt.Sprintf("已加载本地巡检计划 version=%d 检查项=%d", s.plan.PlanVersion, len(s.plan.Checks)))
}

func (s *Scheduler) validatePlan(p PlanUpdatePayload) error {
	if p.PlanVersion <= 0 {
		return errors.New("plan_version 必须大于 0")
	}
	seen := map[string]bool{}
	for _, c := range p.Checks {
		if err := ValidateCheckSpec(c); err != nil {
			return fmt.Errorf("检查项 %q 无效: %w", c.ID, err)
		}
		if seen[c.ID] {
			return fmt.Errorf("check_id 重复: %s", c.ID)
		}
		seen[c.ID] = true
		if c.Type == CheckDB {
			var params DBCheckParams
			if err := strictDecode(c.Params, &params); err != nil {
				return fmt.Errorf("检查项 %q 的 db 参数无效: %w", c.ID, err)
			}
			if _, ok := s.env.dbConns[params.Conn]; !ok {
				return fmt.Errorf("检查项 %q 引用了未知数据库连接 %q", c.ID, params.Conn)
			}
		}
	}
	return nil
}

// Start 启动调度器；已加载的持久化计划会立即开始执行。
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return
	}
	s.running = true
	s.ctx = ctx
	s.restartRunnersLocked()
}

// Stop 停止所有巡检协程。
func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

// ApplyPlan 应用新的巡检计划：版本必须递增，校验通过后原子持久化并重建调度协程。
func (s *Scheduler) ApplyPlan(p PlanUpdatePayload, persist bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hasPlan && p.PlanVersion <= s.plan.PlanVersion {
		return ErrStalePlan
	}
	if err := s.validatePlan(p); err != nil {
		return err
	}
	if persist {
		if err := s.persistPlanLocked(p); err != nil {
			return fmt.Errorf("保存巡检计划失败: %w", err)
		}
	}
	s.plan = clonePlan(p)
	s.hasPlan = true
	s.states = map[string]string{}
	s.failures = map[string]int{}
	s.pending = nil
	s.dropped = 0
	s.restartRunnersLocked()
	return nil
}

func (s *Scheduler) persistPlanLocked(p PlanUpdatePayload) error {
	if err := os.MkdirAll(s.stateDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.planPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.planPath())
}

func (s *Scheduler) restartRunnersLocked() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.gen++
	if !s.running || !s.hasPlan {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.cancel = cancel
	gen := s.gen
	for _, spec := range s.plan.Checks {
		go s.runLoop(ctx, gen, spec)
	}
}

func (s *Scheduler) runLoop(ctx context.Context, gen uint64, spec CheckSpec) {
	s.runOnce(ctx, gen, spec)
	interval := time.Duration(spec.IntervalS) * time.Second
	if interval <= 0 {
		interval = 10 * time.Second
	}
	for {
		// 0~10% 抖动，避免多终端在同一时刻集中打点
		jitter := time.Duration(rand.Int63n(int64(interval/10) + 1))
		timer := time.NewTimer(interval + jitter)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		s.runOnce(ctx, gen, spec)
	}
}

func (s *Scheduler) runOnce(ctx context.Context, gen uint64, spec CheckSpec) {
	timeout := time.Duration(spec.TimeoutS) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	start := time.Now()
	outcome := s.env.Execute(cctx, spec)
	cancel()
	if ctx.Err() != nil {
		return
	}
	res := ProbeResult{
		CheckID:   spec.ID,
		LatencyMS: time.Since(start).Milliseconds(),
		CheckedAt: start.Unix(),
		Error:     outcome.Error,
		Detail:    outcome.Detail,
	}
	s.recordResult(gen, spec, outcome, res)
}

func (s *Scheduler) recordResult(gen uint64, spec CheckSpec, outcome checkOutcome, res ProbeResult) {
	threshold := spec.FailThreshold
	if threshold <= 0 {
		threshold = DefaultFailThreshold
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen || !s.hasPlan {
		return
	}
	failCount := s.failures[spec.ID]
	if outcome.Failed {
		failCount++
	} else {
		failCount = 0
	}
	s.failures[spec.ID] = failCount
	res.ConsecutiveFailures = failCount
	newStatus := ProbeUp
	switch {
	case outcome.Failed && failCount >= threshold:
		newStatus = ProbeDown
	case outcome.Failed, outcome.Degraded:
		newStatus = ProbeDegraded
	}
	res.Status = newStatus
	prev := s.states[spec.ID]
	s.states[spec.ID] = newStatus
	s.pending = append(s.pending, res)
	if len(s.pending) > maxPendingResults {
		drop := len(s.pending) - maxPendingResults
		s.pending = s.pending[drop:]
		s.dropped += drop
	}
	if prev != "" && prev != newStatus {
		select {
		case s.reportCh <- struct{}{}:
		default:
		}
	}
}

// ReportNow 状态翻转信号：上报协程收到后立即 flush 待上报结果。
func (s *Scheduler) ReportNow() <-chan struct{} {
	return s.reportCh
}

// TakePending 取走当前缓存的探活结果与丢弃计数。
func (s *Scheduler) TakePending() ([]ProbeResult, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	results := s.pending
	dropped := s.dropped
	s.pending = nil
	s.dropped = 0
	return results, dropped
}

// Requeue 上报失败时把结果放回缓冲区，等待重连后补报。
func (s *Scheduler) Requeue(results []ProbeResult, dropped int) {
	if len(results) == 0 && dropped == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(results) > 0 {
		s.pending = append(append([]ProbeResult(nil), results...), s.pending...)
	}
	s.dropped += dropped
	if len(s.pending) > maxPendingResults {
		drop := len(s.pending) - maxPendingResults
		s.pending = s.pending[drop:]
		s.dropped += drop
	}
}

// PlanVersion 当前计划版本，0 表示尚未收到任何计划。
func (s *Scheduler) PlanVersion() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasPlan {
		return 0
	}
	return s.plan.PlanVersion
}

// CurrentPlan 返回当前计划的副本。
func (s *Scheduler) CurrentPlan() (PlanUpdatePayload, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasPlan {
		return PlanUpdatePayload{}, false
	}
	return clonePlan(s.plan), true
}

// Summary 返回当前各检查项最新状态汇总（供心跳携带）。
func (s *Scheduler) Summary() ProbeSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sum ProbeSummary
	if !s.hasPlan {
		return sum
	}
	for _, c := range s.plan.Checks {
		sum.Total++
		switch s.states[c.ID] {
		case ProbeUp:
			sum.Up++
		case ProbeDown:
			sum.Down++
		case ProbeDegraded:
			sum.Degraded++
		}
	}
	return sum
}

// RunCheckByID 按需立即执行一次计划内的检查项（不影响周期调度状态）。
func (s *Scheduler) RunCheckByID(ctx context.Context, id string) (ProbeResult, error) {
	s.mu.Lock()
	spec, found := s.findCheckLocked(id)
	s.mu.Unlock()
	if !found {
		return ProbeResult{}, fmt.Errorf("未找到巡检项 %q", id)
	}
	timeout := time.Duration(spec.TimeoutS) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	outcome := s.env.Execute(cctx, spec)
	res := ProbeResult{
		CheckID:   id,
		LatencyMS: time.Since(start).Milliseconds(),
		CheckedAt: start.Unix(),
		Error:     outcome.Error,
		Detail:    outcome.Detail,
	}
	switch {
	case outcome.Failed:
		res.Status = ProbeDown
		res.ConsecutiveFailures = 1
	case outcome.Degraded:
		res.Status = ProbeDegraded
	default:
		res.Status = ProbeUp
	}
	return res, nil
}

func (s *Scheduler) findCheckLocked(id string) (CheckSpec, bool) {
	if !s.hasPlan {
		return CheckSpec{}, false
	}
	for _, c := range s.plan.Checks {
		if c.ID == id {
			return cloneCheckSpec(c), true
		}
	}
	return CheckSpec{}, false
}

func clonePlan(p PlanUpdatePayload) PlanUpdatePayload {
	out := PlanUpdatePayload{PlanVersion: p.PlanVersion, Checks: make([]CheckSpec, 0, len(p.Checks))}
	for _, c := range p.Checks {
		out.Checks = append(out.Checks, cloneCheckSpec(c))
	}
	return out
}

func cloneCheckSpec(c CheckSpec) CheckSpec {
	if len(c.Params) > 0 {
		c.Params = append(json.RawMessage(nil), c.Params...)
	}
	return c
}
