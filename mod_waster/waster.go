package mod_waster

import (
	"log"
	"math"
	"math/rand/v2"
	"runtime"
	"time"

	"github.com/example/go-ai-scaffold/pkg/class"
	"github.com/example/go-ai-scaffold/pkg/library/c"
	"github.com/example/go-ai-scaffold/pkg/library/filekit"
	"github.com/example/go-ai-scaffold/pkg/service/configkit"
	"github.com/shirou/gopsutil/cpu"
	"github.com/shirou/gopsutil/mem"
)

// 自动增压目标：内存使用率不低于 autoMemPercent，cpu 使用率不低于 autoCPUPercent。
const (
	autoMemPercent   = 62
	autoCPUPercent   = 50
	memMarginPercent = 2  // 分配时多补的比例，避免测量波动导致压不到目标
	memCapPercent    = 70 // 总使用率上限，防止把机器压到 OOM
	memCheckInterval = 2 * time.Minute

	cpuWorkerDutyPercent = 45 // 每个占核协程平均占用比例，留出高于 50% 目标的余量

	cpuBusyMin = 5
	cpuBusyMax = 15
	cpuIdleMin = 5
	cpuIdleMax = 15
)

func Run() {
	//log.Println(runtime.NumCPU())
	cores := runtime.NumCPU()
	runtime.GOMAXPROCS(cores)

	spath := configkit.GetString("spath")
	ssize := configkit.GetInt("ssize", 0)
	if spath != "" && ssize > 0 {
		log.Println("开始生成文件", spath, ssize, "GB")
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
		log.Println("自动增压模式: 内存目标", autoMemPercent, "%+, cpu目标", autoCPUPercent, "%+")
		boostMemory()
		boostCPU()
	} else {
		// cpu调整
		if cpuR > 0 {
			if cpuR > 100 {
				log.Println("cpu不可大于100")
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
	log.Println("cpu%:", cpuStr, ", mem%: ", memStr)
}

// boostMemory 将内存使用率补到 autoMemPercent 以上，之后周期校准：低了再补，不释放。
func boostMemory() {
	for i := 0; i < 3; i++ {
		if topUpMemory() == 0 {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	go c.RecoverGoFuncWrapper(func() {
		for {
			time.Sleep(memCheckInterval)
			topUpMemory()
		}
	})
}

// topUpMemory 按当前使用率补量，返回本次分配的字节数；已达标则返回 0。
func topUpMemory() uint64 {
	info, err := mem.VirtualMemory()
	if err != nil {
		log.Println("读取内存使用率失败:", err)
		return 0
	}
	need := neededMemBytes(info.UsedPercent, info.Total)
	if need == 0 {
		return 0
	}
	allocateMemory(need)
	log.Println("内存增压: 当前", formatPercent(info.UsedPercent), "%, 分配", need/1024/1024, "MB")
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

// boostCPU 将总 cpu 使用率抬到 autoCPUPercent 以上：每个占核协程随机忙/闲 5-15s 轮换。
func boostCPU() {
	pct, err := cpu.Percent(time.Second, false)
	if err != nil || len(pct) == 0 {
		log.Println("读取cpu使用率失败，按当前0%计算:", err)
		pct = []float64{0}
	}
	need := autoCPUPercent - pct[0]
	if need <= 0 {
		log.Println("cpu已超过目标", formatPercent(pct[0]), "%, 不再增压")
		return
	}
	workers := cpuWorkerCount(need, runtime.NumCPU())
	log.Println("cpu增压: 当前", formatPercent(pct[0]), "%, 占用", workers, "/", runtime.NumCPU(), "核, 随机忙/闲", cpuBusyMin, "-", cpuBusyMax, "s")
	for i := 0; i < workers; i++ {
		c.RecoverGoFuncWrapper(cpuRandomCycle)
	}
}

// cpuWorkerCount 返回把总 cpu 使用率提高 needPct 个百分点所需的占核协程数；
// 每个协程平均占用 cpuWorkerDutyPercent% 的核，留出高于目标的余量。
func cpuWorkerCount(needPct float64, cores int) int {
	n := int(math.Ceil(needPct * float64(cores) / cpuWorkerDutyPercent))
	if n > cores {
		n = cores
	}
	if n < 1 {
		n = 1
	}
	return n
}

// cpuRandomCycle 占满一核忙 cpuBusyMin~cpuBusyMax 秒，再闲 cpuIdleMin~cpuIdleMax 秒，循环往复。
func cpuRandomCycle() {
	for {
		burnFor(randomDuration(cpuBusyMin, cpuBusyMax))
		time.Sleep(randomDuration(cpuIdleMin, cpuIdleMax))
	}
}

func randomDuration(minSec, maxSec int) time.Duration {
	return time.Duration(minSec+rand.IntN(maxSec-minSec+1)) * time.Second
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
