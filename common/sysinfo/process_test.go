package sysinfo

import "testing"

func TestProcessList(t *testing.T) {
	list, total, err := ProcessList("", 5)
	if err != nil {
		t.Fatalf("ProcessList 失败: %v", err)
	}
	if total <= 0 || len(list) == 0 {
		t.Fatalf("应至少返回当前进程，total=%d len=%d", total, len(list))
	}
	if len(list) > 5 {
		t.Fatalf("limit 未生效: len=%d", len(list))
	}
	found := false
	for _, p := range list {
		if p.PID > 0 {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("进程列表缺少有效 PID: %+v", list)
	}
}
