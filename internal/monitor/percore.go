package monitor

// Per-process CPU usage split by logical core (Linux only).
//
// There is no per-process/per-core counter, so we read every thread's
// /proc/<pid>/task/<tid>/stat: utime+stime (fields 14-15) and `processor`
// (field 39, the CPU the thread last ran on). The CPU-time delta of each thread
// between two samples is credited to that core. A thread that migrated mid
// interval is credited to its last core, so this is an approximation, but the
// per-core values always sum to the process's total CPU %.

import (
	"errors"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// PerCoreSupported is true on Linux.
var PerCoreSupported = runtime.GOOS == "linux"

// clkTck is USER_HZ; 100 on every Linux architecture Go supports.
const clkTck = 100.0

// statFields returns the fields after the command name: index 0 is field 3 (state),
// so field N is at index N-3. The name (field 2) may contain spaces or ')'.
func statFields(text string) ([]string, error) {
	i := strings.LastIndex(text, ")")
	if i < 0 || i+2 > len(text) {
		return nil, errors.New("bad stat line")
	}
	return strings.Fields(text[i+2:]), nil
}

// ParseStat returns (utime+stime ticks, last cpu) from a /proc/.../stat line.
func ParseStat(text string) (int64, int, error) {
	f, err := statFields(text)
	if err != nil || len(f) < 37 {
		return 0, 0, errors.New("bad stat line")
	}
	u, e1 := strconv.ParseInt(f[11], 10, 64)
	s, e2 := strconv.ParseInt(f[12], 10, 64)
	cpu, e3 := strconv.Atoi(f[36])
	if e1 != nil || e2 != nil || e3 != nil {
		return 0, 0, errors.New("bad stat line")
	}
	return u + s, cpu, nil
}

type tidKey struct{ pid, tid int32 }

type tidVal struct {
	ticks int64
	at    float64
}

// PerCoreTracker turns thread CPU-time deltas into per-core percentages.
type PerCoreTracker struct {
	NCPU int
	Root string
	prev map[tidKey]tidVal
}

func NewPerCoreTracker(ncpu int) *PerCoreTracker {
	if ncpu <= 0 {
		ncpu = runtime.NumCPU()
	}
	return &PerCoreTracker{NCPU: ncpu, Root: "/proc", prev: map[tidKey]tidVal{}}
}

func (t *PerCoreTracker) Supported() bool { return PerCoreSupported }

type threadStat struct {
	tid   int32
	ticks int64
	cpu   int
}

func (t *PerCoreTracker) threads(pid int32) []threadStat {
	base := t.Root + "/" + itoa(int(pid)) + "/task"
	ents, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var out []threadStat
	for _, e := range ents {
		tid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(base + "/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		ticks, cpu, err := ParseStat(string(b))
		if err != nil {
			continue
		}
		out = append(out, threadStat{int32(tid), ticks, cpu})
	}
	return out
}

// Sample returns per-core % for each pid since the previous call that included it.
func (t *PerCoreTracker) Sample(pids []int32, now float64) map[int32][]float64 {
	out := map[int32][]float64{}
	if !PerCoreSupported {
		return out
	}
	seen := map[tidKey]tidVal{}
	for _, pid := range pids {
		cores := make([]float64, t.NCPU)
		for _, th := range t.threads(pid) {
			k := tidKey{pid, th.tid}
			seen[k] = tidVal{th.ticks, now}
			prev, ok := t.prev[k]
			if !ok {
				continue
			}
			dt := now - prev.at
			d := th.ticks - prev.ticks
			if dt <= 0 || d <= 0 {
				continue
			}
			if th.cpu >= 0 && th.cpu < t.NCPU {
				cores[th.cpu] += float64(d) / clkTck / dt * 100
			}
		}
		for i, c := range cores {
			cores[i] = round(math.Min(c, 100), 2)
		}
		out[pid] = cores
	}
	t.prev = seen // forget threads of pids no longer watched
	return out
}
