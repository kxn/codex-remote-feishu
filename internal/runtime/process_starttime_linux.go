//go:build linux

package relayruntime

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// linuxClockTicksPerSecond 是 /proc/<pid>/stat 中 starttime 的计数频率（USER_HZ）。
// Linux 上该值固定为 100，且 Go 在不引入 cgo 的前提下无法查询 sysconf。
const linuxClockTicksPerSecond = 100

var (
	linuxBootOnce sync.Once
	linuxBootSec  int64
	linuxBootOK   bool
)

// processStartTime 返回 pid 对应进程的启动时间。
// 平台不支持或进程不存在时返回 ok=false。
func processStartTime(pid int) (time.Time, bool) {
	if pid <= 0 {
		return time.Time{}, false
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return time.Time{}, false
	}
	_, _, ticks, ok := parseLinuxProcStat(raw)
	if !ok {
		return time.Time{}, false
	}
	return linuxStartTimeFromTicks(ticks)
}

func parseLinuxProcStat(raw []byte) (state byte, ppid int, startTicks int64, ok bool) {
	// comm 字段（字段 2）可能包含空格和括号，因此从最后一个 ')' 之后开始切分。
	text := string(raw)
	cut := strings.LastIndex(text, ")")
	if cut < 0 || cut+2 > len(text) {
		return 0, 0, 0, false
	}
	fields := strings.Fields(text[cut+2:])
	// ')' 之后 fields[0] 是 state（字段 3），fields[1] 是 ppid（字段 4），starttime 是字段 22。
	const startTimeField = 22 - 3
	if len(fields) <= startTimeField || len(fields[0]) == 0 {
		return 0, 0, 0, false
	}
	ppidVal, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0, 0, false
	}
	ticks, err := strconv.ParseInt(fields[startTimeField], 10, 64)
	if err != nil || ticks < 0 {
		return 0, 0, 0, false
	}
	return fields[0][0], ppidVal, ticks, true
}

func linuxStartTimeFromTicks(ticks int64) (time.Time, bool) {
	if ticks < 0 {
		return time.Time{}, false
	}
	bootSec, ok := linuxBootTimeUnixSeconds()
	if !ok {
		return time.Time{}, false
	}
	sec := ticks / linuxClockTicksPerSecond
	rem := ticks % linuxClockTicksPerSecond
	nsec := rem * (int64(time.Second) / linuxClockTicksPerSecond)
	return time.Unix(bootSec+sec, nsec), true
}

// linuxBootTimeUnixSeconds 读取并缓存系统启动时刻（/proc/stat 的 btime Unix 秒）。
func linuxBootTimeUnixSeconds() (int64, bool) {
	linuxBootOnce.Do(func() {
		raw, err := os.ReadFile("/proc/stat")
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(raw), "\n") {
			value, found := strings.CutPrefix(line, "btime ")
			if !found {
				continue
			}
			seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return
			}
			linuxBootSec = seconds
			linuxBootOK = true
			return
		}
	})
	return linuxBootSec, linuxBootOK
}

func isZombieProcess(pid int) bool {
	if pid <= 0 {
		return false
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	state, _, _, ok := parseLinuxProcStat(raw)
	return ok && (state == 'Z' || state == 'X')
}
