package mod_waster

import (
	"fmt"
	"math"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/mizuki1412/go-frame/pkg/class"
	"github.com/mizuki1412/go-frame/pkg/library/c"
	"github.com/mizuki1412/go-frame/pkg/library/filekit"
	"github.com/mizuki1412/go-frame/pkg/service/configkit"
	"github.com/mizuki1412/go-frame/pkg/service/logkit"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

// 自动增压目标：内存使用率不低于 autoMemPercent，cpu 使用率不低于 autoCPUPercent。
const (
	autoMemPercent    = 62
	autoCPUPercent    = 50
	memMarginPercent  = 2  // 分配时多补的比例，避免测量波动导致压不到目标
	memCapPercent     = 70 // 单次补量的总使用率上限，防止把机器压到 OOM
	memCheckInterval  = 2 * time.Minute
	memReservePercent = 5 // 可用内存低于总内存该比例时，释放自己的占用

	cpuMarginPercent = 2                      // cpu 目标上浮量，避免测量波动压不到目标
	cpuCheckInterval = time.Minute            // cpu 采样校准周期
	cpuDutyInterval  = 500 * time.Millisecond // 每核忙闲控制周期
)

func Run() {
	//logkit.Info(fmt.Sprint(runtime.NumCPU()))
	cores := runtime.NumCPU()
	runtime.GOMAXPROCS(cores)

	// 数据库保活：按 waster.db 配置为每个数据库连接启动读写协程，未配置时自动跳过
	startDBWaster()

	spath := configkit.GetString("spath")
	ssize := configkit.GetInt("ssize", 0)
	if spath != "" && ssize > 0 {
		logkit.Info(fmt.Sprintf("开始生成文件 %s %d GB", spath, ssize))
		_ = filekit.CheckFilePath(spath)
		d := make([]byte, 1024*1024*1024, 1024*1024*1024)
		for k := 0; k < ssize; k++ {
			_ = filekit.WriteFileAppend(spath, d)
		}
	}
	cpuR := configkit.GetInt("cpu")
	memAdd := configkit.GetInt("mem")
	if cpuR <= 0 && memAdd <= 0 {
		// 自动增压：不传 cpu/mem 参数时，检测当前使用率并补量到目标
		logkit.Info(fmt.Sprintf("自动增压模式: 内存目标%d%%+, cpu目标%d%%+", autoMemPercent, autoCPUPercent))
		boostMemory()
		boostCPU()
	} else {
		// cpu调整
		if cpuR > 0 {
			if cpuR > 100 {
				logkit.Info("cpu不可大于100")
				return
			}
			// 按核数开协程
			for i := 0; i < cores; i++ {
				c.RecoverGoFuncWrapper(func() {
					sampleInterval := 500
					// 采样间隔 500ms * 占比
					busyTime := time.Duration(sampleInterval*cpuR/100) * time.Millisecond
					sleepTime := time.Duration(sampleInterval)*time.Millisecond - busyTime
					for {
						lastTime := time.Now()
						workUntil := lastTime.Add(busyTime)
						for time.Now().Before(workUntil) {
							// 空循环可能会被优化
							_ = math.Sqrt(float64(time.Now().UnixNano()))
						}
						// 睡眠阶段
						if sleepTime > 0 {
							time.Sleep(sleepTime)
						}
					}
				})
			}
		}
		// 考虑到系统可能对内存平衡，采用增加固定内存的方式
		if memAdd > 0 {
			allocateMemory(uint64(memAdd * 1024 * 1024))
			//m := class.NewDecimal(m0)
			//if mm.Float64() <= m.Float64() {
			//	freeMemory()
			//	allocateMemory(uint64(m.Sub(mm).Div(class.NewDecimal(100)).Mul(class.NewDecimal(memInfo.Total)).Decimal.IntPart() + 1))
			//} else if memoryHog != nil && mm.Float64()-m.Float64() >= 10 {
			//	// 如果实际超过10%
			//	freeMemory()
			//}
		}
	}
	percent, _ := cpu.Percent(time.Second, false)
	memInfo, _ := mem.VirtualMemory()
	cpuStr, memStr := "?", "?"
	if len(percent) > 0 {
		cpuStr = formatPercent(percent[0])
	}
	if memInfo != nil {
		memStr = formatPercent(memInfo.UsedPercent)
	}
	logkit.Info(fmt.Sprintf("cpu%%: %s, mem%%: %s", cpuStr, memStr))
}

// boostMemory 首次把内存补到 autoMemPercent 以上，之后周期校准：
// 低了再补；可用内存过低时释放占用，给其他进程让路。
func boostMemory() {
	for i := 0; i < 3; i++ {
		if topUpMemory() == 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	go c.RecoverGoFuncWrapper(func() {
		for {
			time.Sleep(memCheckInterval)
			rebalanceMemory()
		}
	})
}

// rebalanceMemory 周期校准内存：可用内存过低时释放占用，否则按需补到目标。
func rebalanceMemory() {
	info, err := mem.VirtualMemory()
	if err != nil {
		logkit.Info(fmt.Sprintf("读取内存使用率失败: %v", err))
		return
	}
	if info.Available < info.Total*memReservePercent/100 {
		if len(memoryHog) == 0 {
			return
		}
		held := heldMemoryBytes()
		freeMemory()
		logkit.Info(fmt.Sprintf("可用内存仅 %d MB, 释放占用 %d MB", info.Available/1024/1024, held/1024/1024))
		return
	}
	topUpMemory()
}

func heldMemoryBytes() uint64 {
	var n uint64
	for _, chunk := range memoryHog {
		n += uint64(len(chunk))
	}
	return n
}

// topUpMemory 按当前使用率补量，返回本次分配的字节数；已达标则返回 0。
func topUpMemory() uint64 {
	info, err := mem.VirtualMemory()
	if err != nil {
		logkit.Info(fmt.Sprintf("读取内存使用率失败: %v", err))
		return 0
	}
	need := neededMemBytes(info.UsedPercent, info.Total)
	if need == 0 {
		return 0
	}
	allocateMemory(need)
	logkit.Info(fmt.Sprintf("内存增压: 当前 %s%%, 分配 %d MB", formatPercent(info.UsedPercent), need/1024/1024))
	return need
}

// neededMemBytes 计算把使用率补到目标所需字节数；已达 autoMemPercent 返回 0，
// 且总使用率不超过 memCapPercent。
func neededMemBytes(currentPercent float64, total uint64) uint64 {
	if currentPercent >= autoMemPercent {
		return 0
	}
	goalPercent := float64(autoMemPercent + memMarginPercent)
	if goalPercent > float64(memCapPercent) {
		goalPercent = float64(memCapPercent)
	}
	return uint64(float64(total) * (goalPercent - currentPercent) / 100)
}

var cpuDutyPercent atomic.Int64 // 自动增压时每核忙的比例（0-100）

// boostCPU 每核一个协程按 cpuDutyPercent 忙闲，每分钟重新采样，
// 把总 cpu 使用率维持在 autoCPUPercent 以上。
func boostCPU() {
	cores := runtime.NumCPU()
	for i := 0; i < cores; i++ {
		c.RecoverGoFuncWrapper(cpuDutyWorker)
	}
	adjustCPUDuty()
	go c.RecoverGoFuncWrapper(func() {
		for {
			time.Sleep(cpuCheckInterval)
			adjustCPUDuty()
		}
	})
}

// adjustCPUDuty 采样当前使用率并更新每核忙的比例。
func adjustCPUDuty() {
	pct, err := cpu.Percent(time.Second, false)
	if err != nil || len(pct) == 0 {
		logkit.Info(fmt.Sprintf("读取cpu使用率失败: %v", err))
		return
	}
	duty := int64(math.Round(nextCPUDuty(pct[0], float64(cpuDutyPercent.Load()))))
	if cpuDutyPercent.Swap(duty) != duty {
		logkit.Info(fmt.Sprintf("cpu校准: 当前 %s%%, 每核占用 %d%%", formatPercent(pct[0]), duty))
	}
}

// nextCPUDuty 返回把总使用率补到目标所需的每核忙比例；
// currentPct 已包含当前占核的贡献，所以要在 currentDuty 基础上增减。
func nextCPUDuty(currentPct, currentDuty float64) float64 {
	duty := currentDuty + float64(autoCPUPercent+cpuMarginPercent) - currentPct
	if duty < 0 {
		return 0
	}
	if duty > 100 {
		return 100
	}
	return duty
}

// cpuDutyWorker 在 cpuDutyInterval 内按 cpuDutyPercent 忙，其余时间睡眠。
func cpuDutyWorker() {
	for {
		busy := cpuDutyInterval * time.Duration(cpuDutyPercent.Load()) / 100
		if busy > 0 {
			burnFor(busy)
		}
		time.Sleep(cpuDutyInterval - busy)
	}
}

// burnFor 空转占满当前核，直到 d 结束。
func burnFor(d time.Duration) {
	workUntil := time.Now().Add(d)
	for time.Now().Before(workUntil) {
		// 空循环可能会被优化
		_ = math.Sqrt(float64(time.Now().UnixNano()))
	}
}

func formatPercent(f float64) string {
	return class.NewDecimal(f).Round(2).Decimal.String()
}

var memoryHog [][]byte

// allocateMemory 分配 amount 字节并逐字节写入，保证计入实际内存占用。
func allocateMemory(amount uint64) {
	chunk := make([]byte, amount)
	for i := range chunk {
		chunk[i] = byte(i % 256)
	}
	memoryHog = append(memoryHog, chunk)
}

func freeMemory() {
	// Release memory by clearing the slice
	memoryHog = nil
	// Force garbage collection
	runtime.GC()
	// Give GC some time to work
	time.Sleep(1 * time.Second)
}
