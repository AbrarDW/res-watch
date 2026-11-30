//go:build !linux && !windows

package monitor

import "github.com/shirou/gopsutil/v4/process"

// otherSample reads processes one at a time with gopsutil: the sampler on systems
// without a faster path, and macOS's fallback if its sysctl fails.
func otherSample(c *Collector) []raw {
	pids, err := process.Pids()
	if err != nil {
		return nil
	}
	var out []raw
	for _, pid := range pids {
		p, err := process.NewProcess(pid)
		if err != nil {
			continue
		}
		ct, err := p.CreateTime()
		if err != nil {
			continue
		}
		started := float64(ct) / 1000
		ppid, err := p.Ppid()
		if err != nil && gone(err) {
			continue
		}
		st := c.staticFor(pid, started, func() *staticInfo { return readStaticOther(p) })
		r := raw{pid: pid, ppid: ppid, started: started, static: st, status: statusOf(p), denied: st.denied}
		counters(p, &r)
		out = append(out, r)
	}
	return out
}
