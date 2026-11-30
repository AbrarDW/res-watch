//go:build darwin

package monitor

// macOS: the process list, parents, start times and states come from ONE
// sysctl(kern.proc.all) per tick. gopsutil's Status() runs `ps` for every process,
// which made a tick take seconds with ~500 processes. CPU, memory and threads are
// per-process proc_pidinfo calls (cheap, no subprocess).

import (
	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/unix"
)

type darwinSampler struct{}

func newSampler() sampler { return darwinSampler{} }

// darwinStatus maps kinfo_proc p_stat (SIDL..SZOMB) to psutil's names.
var darwinStatus = map[int8]string{1: "idle", 2: "running", 3: "sleeping", 4: "stopped", 5: "zombie"}

func (darwinSampler) sample(c *Collector) []raw {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return otherSample(c) // fall back to one process at a time
	}
	out := make([]raw, 0, len(kps))
	for i := range kps {
		k := &kps[i]
		pid := k.Proc.P_pid
		// psutil's create_time on macOS: p_starttime seconds + microseconds
		started := float64(k.Proc.P_starttime.Sec) + float64(k.Proc.P_starttime.Usec)/1e6
		p := &process.Process{Pid: pid}
		st := c.staticFor(pid, started, func() *staticInfo { return readStaticOther(p) })
		r := raw{pid: pid, ppid: k.Eproc.Ppid, started: started, static: st, denied: st.denied}
		if s, ok := darwinStatus[k.Proc.P_stat]; ok {
			r.status = &s
		}
		counters(p, &r)
		out = append(out, r)
	}
	return out
}
