package mod_waster

import "testing"

func TestNeededMemBytes(t *testing.T) {
	const total = 100 << 30 // 100GB
	cases := []struct {
		current float64
		want    uint64
	}{
		{0, total * 64 / 100},
		{50, total * 14 / 100},
		{62, 0},
		{70, 0},
	}
	for _, c := range cases {
		if got := neededMemBytes(c.current, total); got != c.want {
			t.Errorf("neededMemBytes(%v) = %d, want %d", c.current, got, c.want)
		}
	}
}

func TestNextCPUDuty(t *testing.T) {
	cases := []struct {
		currentPct, currentDuty, want float64
	}{
		{0, 0, 52},   // 空闲起步，补到 52%
		{50, 42, 44}, // 基线 8%，已有 42%，补到 52%
		{52, 52, 52}, // 稳定
		{80, 10, 0},  // 已超目标，降到 0
		{0, 100, 100},
	}
	for _, c := range cases {
		if got := nextCPUDuty(c.currentPct, c.currentDuty); got != c.want {
			t.Errorf("nextCPUDuty(%v, %v) = %v, want %v", c.currentPct, c.currentDuty, got, c.want)
		}
	}
}
