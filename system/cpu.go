package system

import (
	"math"
	"sync/atomic"
	"time"

	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/util"
)

//////////////////////////////////////////////////////////////
// Global Variable
//////////////////////////////////////////////////////////////

// memTotal, memFree account for cgroups if they are supported. See systemStats.go.
var cpuPercent atomic.Uint64    // (holds a float64) [0,GOMAXPROCS]*100% percent CPU this Go runtime is using
var cpuTime atomic.Uint64       // cpuTime utime+stime
var cpuLastTime atomic.Uint64   // last collection time
var rss atomic.Uint64           // size in bytes of the memory-resident portion of this Go runtime
var memTotal atomic.Uint64      // total memory in bytes available to this Go runtime
var memFree atomic.Uint64       // free mem in bytes (EXCLUDING inactive OS kernel pages in bare node case)
var memActualFree atomic.Uint64 // free mem in bytes (INCLUDING inactive OS kernel pages in bare node case)

var _MIN_DURATION = uint64(time.Second.Milliseconds())

func GetSystemStats(stats *SystemStats, refresh, log bool) (cpu float64, rss, total, free, act uint64, err error) {
	if !refresh {
		return getCpuPercent(), getRSS(), GetMemTotal(), GetMemFree(), GetMemActualFree(), nil
	}

	if stats == nil {
		// open sigar for stats
		stats, err = NewSystemStats()
		if err != nil {
			return
		}
		defer stats.Close()
	}

	pid, total, now, err1 := stats.ProcessCpuStats()
	if err1 != nil {
		return getCpuPercent(), getRSS(), GetMemTotal(), GetMemFree(), GetMemActualFree(), nil
	}
	lastTotal, lastNow, cpuPercent := getCpuStats()
	dur := now - lastNow
	if dur > _MIN_DURATION {
		cpu = 100 * (float64(total-lastTotal) / float64(dur))
		updateCpuStats(total, now, cpu)
	} else {
		cpu = cpuPercent
	}

	if _, rss, err = stats.ProcessRSS(); err != nil {
		return
	}
	updateRSS(rss)

	var cGroupValues bool
	if total, free, act, cGroupValues, err = stats.GetTotalAndFreeMem(); err != nil {
		return
	}
	updateMemTotal(total)
	updateMemFree(free)
	updateMemActualFree(act)

	if log {
		s := "system"
		if cGroupValues {
			s = "cGroup"
		}
		logging.Debugf("cpuCollector: cpu percent %.2f, RSS %v for pid %v", cpu, rss, pid)
		logging.Debugf("cpuCollector[%s]: memory free %v, memory total %v", s, free, total)
	}
	return
}

//////////////////////////////////////////////////////////////
// Global Function
//////////////////////////////////////////////////////////////

func updateCpuStats(total, lastTime uint64, cpu float64) {
	cpuTime.Store(total)
	cpuLastTime.Store(lastTime)
	cpuPercent.Store(math.Float64bits(cpu))
}

func getCpuStats() (uint64, uint64, float64) {
	return cpuTime.Load(), cpuLastTime.Load(), getCpuPercent()
}

func getCpuPercent() float64 {
	bits := cpuPercent.Load()
	return math.Float64frombits(bits)
}

func updateRSS(mem uint64) {
	rss.Store(mem)
}

func getRSS() uint64 {
	return rss.Load()
}

func updateMemTotal(mem uint64) {
	memTotal.Store(mem)
}

func GetMemTotal() uint64 {
	return memTotal.Load()
}

func updateMemFree(mem uint64) {
	memFree.Store(mem)
}

var lastFreeRefresh util.Time
var freeRefresher atomic.Int32

func updateMemActualFree(mem uint64) {
	memActualFree.Store(mem)
	lastFreeRefresh = util.Now()
}

func GetMemFree() uint64 {
	return memFree.Load()
}

func GetMemActualFree() uint64 {
	return memActualFree.Load()
}

func GetMemActualFreePercent() float64 {
	var f uint64
	if util.Now().Sub(lastFreeRefresh) > time.Second && freeRefresher.Add(1) == 1 {
		stats, err := NewSystemStats()
		if err == nil {
			if f, err = stats.SystemActualFreeMem(); err == nil {
				updateMemActualFree(f)
			} else {
				f = 0
			}
			stats.Close()
		}
		freeRefresher.Store(0)
	}
	t := GetMemTotal()
	if f == 0 {
		f = GetMemActualFree()
	}
	if t > 0 {
		return float64(f) / float64(t)
	}
	return 0
}
