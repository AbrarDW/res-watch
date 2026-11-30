//go:build !linux && !windows

package monitor

// macOS and other systems: gopsutil, one process at a time (psutil did the same).

import (
	"errors"
	"os"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/process"
)

const pssSupported = false

func readPSS(int32) (int64, bool) { return 0, false }

type sampler interface{ sample(c *Collector) []raw }

type otherSampler struct{}

func newSampler() sampler { return otherSampler{} }

var otherStatus = map[string]string{
	process.Running: "running", process.Sleep: "sleeping", process.Stop: "stopped", process.Idle: "idle",
	process.Zombie: "zombie", process.Wait: "waiting", process.Lock: "locked",
}

func statusOf(p *process.Process) *string {
	st, err := p.Status()
	if err != nil || len(st) == 0 {
		return nil
	}
	s := otherStatus[st[0]]
	if s == "" {
		s = st[0]
	}
	return &s
}

func gone(err error) bool {
	return errors.Is(err, process.ErrorProcessNotRunning) || errors.Is(err, os.ErrNotExist)
}

func readStaticOther(p *process.Process) *staticInfo {
	info := &staticInfo{}
	if n, err := p.Name(); err == nil {
		info.name = n
	} else {
		info.denied = true
	}
	if e, err := p.Exe(); err == nil && e != "" {
		info.exe = &e
	}
	if u, err := p.Username(); err == nil && u != "" {
		info.user = &u
	}
	if c, err := p.CmdlineSlice(); err == nil {
		info.cmd = truncRunes(strings.Join(c, " "), 400)
	}
	if uids, err := p.Uids(); err == nil && len(uids) > 0 {
		v := int(uids[0])
		info.uid = &v
	}
	return info
}

func (otherSampler) sample(c *Collector) []raw {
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
		if t, err := p.Times(); err == nil {
			v := t.User + t.System
			r.cpu = &v
		} else if !gone(err) {
			r.denied = true
		}
		if m, err := p.MemoryInfo(); err == nil {
			v := int64(m.RSS)
			r.rss = &v
		} else if !gone(err) {
			r.denied = true
		}
		if n, err := p.NumThreads(); err == nil {
			v := int(n)
			r.threads = &v
		}
		if io, err := p.IOCounters(); err == nil {
			r.io = &[2]int64{int64(io.ReadBytes), int64(io.WriteBytes)}
		}
		out = append(out, r)
	}
	return out
}

func processDetail(pid int32) map[string]any {
	p, err := process.NewProcess(pid)
	if err != nil {
		return nil
	}
	ct, err := p.CreateTime()
	if err != nil {
		return nil
	}
	name, _ := p.Name()
	ppid, _ := p.Ppid()
	d := map[string]any{"pid": pid, "name": name, "ppid": ppid, "started": float64(ct) / 1000, "status": statusOf(p)}
	set := func(k string, v any, err error) {
		if err != nil {
			d[k] = nil
		} else {
			d[k] = v
		}
	}
	exe, err := p.Exe()
	set("exe", exe, err)
	cwd, err := p.Cwd()
	set("cwd", cwd, err)
	user, err := p.Username()
	set("username", user, err)
	nice, err := p.Nice()
	set("nice", nice, err)
	fds, err := p.NumFDs()
	set("num_fds", fds, err)
	th, err := p.NumThreads()
	set("num_threads", th, err)
	cmd, err := p.CmdlineSlice()
	set("cmdline", cmd, err)
	return d
}

func platformName() string {
	k, err := host.KernelVersion()
	name := "Darwin"
	if h, err2 := host.Info(); err2 == nil && h.OS != "" && h.OS != "darwin" {
		name = strings.ToUpper(h.OS[:1]) + h.OS[1:]
	}
	if err != nil {
		return name
	}
	return name + " " + k
}

var (
	freqAt  time.Time
	freqVal any
)

// cpuFreq is the nominal frequency in MHz (what psutil reports on macOS); nil when unknown (Apple silicon).
func cpuFreq() any {
	if time.Since(freqAt) < time.Minute {
		return freqVal
	}
	freqAt, freqVal = time.Now(), nil
	if info, err := cpu.Info(); err == nil && len(info) > 0 && info[0].Mhz > 0 {
		freqVal = int(info[0].Mhz)
	}
	return freqVal
}
