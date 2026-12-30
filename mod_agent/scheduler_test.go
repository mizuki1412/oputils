package mod_agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func waitPendingStatus(t *testing.T, s *Scheduler, checkID, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		results, _ := s.TakePending()
		for _, r := range results {
			if r.CheckID == checkID && r.Status == want {
				return
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("等待巡检结果 %s=%s 超时", checkID, want)
}

func TestSchedulerProbeLifecycle(t *testing.T) {
	dir := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	s := NewScheduler(dir, nil)
	plan := PlanUpdatePayload{
		PlanVersion: 1,
		Checks: []CheckSpec{{
			ID: "tcp-1", Type: CheckTCP, IntervalS: 1, TimeoutS: 1, FailThreshold: 1,
			Params: json.RawMessage(fmt.Sprintf(`{"host":"127.0.0.1","port":%d}`, port)),
		}},
	}
	if err := s.ApplyPlan(plan, true); err != nil {
		t.Fatalf("应用计划失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, planFileName)); err != nil {
		t.Fatalf("计划未持久化: %v", err)
	}
	restored := NewScheduler(dir, nil)
	if restored.PlanVersion() != 1 {
		t.Fatalf("重启后计划版本 = %d, want 1", restored.PlanVersion())
	}
	if err := s.ApplyPlan(plan, false); !errors.Is(err, ErrStalePlan) {
		t.Fatalf("相同版本计划应被拒绝，得到 %v", err)
	}
	bad := PlanUpdatePayload{PlanVersion: 2, Checks: []CheckSpec{{ID: "db-1", Type: CheckDB, IntervalS: 10, TimeoutS: 5, Params: json.RawMessage(`{"conn":"nope"}`)}}}
	if err := s.ApplyPlan(bad, false); err == nil {
		t.Fatal("引用未知数据库连接的计划应被拒绝")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitPendingStatus(t, s, "tcp-1", ProbeUp, 4*time.Second)
	if sum := s.Summary(); sum.Total != 1 || sum.Up != 1 {
		t.Fatalf("汇总错误: %+v", sum)
	}
	_ = ln.Close()
	waitPendingStatus(t, s, "tcp-1", ProbeDown, 5*time.Second)
	if sum := s.Summary(); sum.Down != 1 {
		t.Fatalf("关闭端口后汇总错误: %+v", sum)
	}
	res, err := s.RunCheckByID(context.Background(), "tcp-1")
	if err != nil || res.Status != ProbeDown {
		t.Fatalf("按需探测结果错误: %+v, %v", res, err)
	}
	if _, err := s.RunCheckByID(context.Background(), "not-exists"); err == nil {
		t.Fatal("未知 check_id 应报错")
	}
	s.Stop()
}
