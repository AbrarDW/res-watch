//go:build linux

package monitor

import (
	"bufio"
	"bytes"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// PSS is read from /proc/<pid>/smaps_rollup.
const pssSupported = true

var pageSize = int64(os.Getpagesize())

var linuxStatus = map[string]string{
	"R": "running", "S": "sleeping", "D": "disk-sleep", "T": "stopped", "t": "tracing-stop",
	"Z": "zombie", "X": "dead", "x": "dead", "K": "wake-kill", "W": "waking", "P": "parked", "I": "idle",
}

var (
	bootOnce sync.Once
	bootTime float64
)

func btime() float64 {
	bootOnce.Do(func() {
		b, err := os.ReadFile("/proc/stat")
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "btime ") {
				v, _ := strconv.ParseFloat(strings.TrimSpace(line[6:]), 64)
				bootTime = v
			}
		}
	})
	return bootTime
}

type linuxSampler struct{}

func newSampler() sampler { return linuxSampler{} }

type sampler interface{ sample(c *Collector) []raw }

func listPIDs() []int32 {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []int32
	for _, e := range ents {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, int32(pid))
		}
	}
	return out
}

type statInfo struct {
	comm    string
	state   string
	ppid    int32
	cpu     float64 // seconds
	threads int
	started float64
	rss     int64
	nice    int
}

func readStat(pid int32) (*statInfo, error) {
	b, err := os.ReadFile("/proc/" + itoa(int(pid)) + "/stat")
	if err != nil {
		return nil, err
	}
	text := string(b)
	open := strings.Index(text, "(")
	close := strings.LastIndex(text, ")")
	f, err := statFields(text)
	if err != nil || open < 0 || len(f) < 22 {
		return nil, os.ErrInvalid
	}
	atoi := func(s string) int64 { v, _ := strconv.ParseInt(s, 10, 64); return v }
	// field N is f[N-3]
	return &statInfo{
		comm:    text[open+1 : close],
		state:   f[0],
		ppid:    int32(atoi(f[1])),
		cpu:     float64(atoi(f[11])+atoi(f[12])) / clkTck,
		nice:    int(atoi(f[16])),
		threads: int(atoi(f[17])),
		started: btime() + float64(atoi(f[19]))/clkTck,
		rss:     atoi(f[21]) * pageSize,
	}, nil
}

func readIO(pid int32) *[2]int64 {
	b, err := os.ReadFile("/proc/" + itoa(int(pid)) + "/io")
	if err != nil {
		return nil
	}
	var rd, wr int64
	var got int
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		switch k {
		case "read_bytes":
			rd = n
			got++
		case "write_bytes":
			wr = n
			got++
		}
	}
	if got < 2 {
		return nil
	}
	return &[2]int64{rd, wr}
}

func readCmdline(pid int32) ([]string, error) {
	b, err := os.ReadFile("/proc/" + itoa(int(pid)) + "/cmdline")
	if err != nil {
		return nil, err
	}
	b = bytes.TrimRight(b, "\x00")
	if len(b) == 0 {
		return []string{}, nil
	}
	var parts []string
	if bytes.IndexByte(b, 0) >= 0 {
		for _, p := range bytes.Split(b, []byte{0}) {
			parts = append(parts, string(p))
		}
	} else { // some processes rewrite their title with spaces instead of NULs
		parts = strings.Fields(string(b))
	}
	return parts, nil
}

func realUID(pid int32) *int {
	f, err := os.Open("/proc/" + itoa(int(pid)) + "/status")
	if err != nil {
		return nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "Uid:") {
			fs := strings.Fields(line[4:])
			if len(fs) > 0 {
				if v, err := strconv.Atoi(fs[0]); err == nil {
					return &v
				}
			}
		}
	}
	return nil
}

var (
	userMu    sync.Mutex
	userNames = map[int]*string{}
)

func lookupUser(uid int) *string {
	userMu.Lock()
	defer userMu.Unlock()
	if v, ok := userNames[uid]; ok {
		return v
	}
	var name *string
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		name = &u.Username
	}
	userNames[uid] = name
	return name
}

func readExe(pid int32) *string {
	p, err := os.Readlink("/proc/" + itoa(int(pid)) + "/exe")
	if err != nil || p == "" {
		return nil
	}
	return &p
}

// procName mirrors psutil: comm is cut at 15 characters, so use the command line when it starts with comm.
func procName(comm string, cmdline []string) string {
	if len(comm) >= 15 && len(cmdline) > 0 {
		ext := filepath.Base(cmdline[0])
		if strings.HasPrefix(ext, comm) {
			return ext
		}
	}
	return comm
}

func readStaticLinux(pid int32, st *statInfo) *staticInfo {
	info := &staticInfo{}
	cmd, _ := readCmdline(pid)
	info.name = procName(st.comm, cmd)
	info.exe = readExe(pid)
	info.uid = realUID(pid)
	if info.uid != nil {
		info.user = lookupUser(*info.uid)
	}
	c := strings.Join(cmd, " ")
	info.cmd = truncRunes(c, 400)
	return info
}

func (linuxSampler) sample(c *Collector) []raw {
	var out []raw
	for _, pid := range listPIDs() {
		st, err := readStat(pid)
		if err != nil {
			continue
		}
		info := c.staticFor(pid, st.started, func() *staticInfo { return readStaticLinux(pid, st) })
		if info == nil {
			continue
		}
		status := linuxStatus[st.state]
		if status == "" {
			status = st.state
		}
		cpu, rss, threads := st.cpu, st.rss, st.threads
		out = append(out, raw{
			pid: pid, ppid: st.ppid, started: st.started, static: info, status: &status,
			threads: &threads, cpu: &cpu, rss: &rss, io: readIO(pid), denied: info.denied,
		})
	}
	return out
}

func readPSS(pid int32) (int64, bool) {
	b, err := os.ReadFile("/proc/" + itoa(int(pid)) + "/smaps_rollup")
	if err != nil {
		return 0, false
	}
	var total int64
	found := false
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "Pss:") {
			fs := strings.Fields(line[4:])
			if len(fs) > 0 {
				v, _ := strconv.ParseInt(fs[0], 10, 64)
				total += v * 1024
				found = true
			}
		}
	}
	return total, found
}

func processDetail(pid int32) map[string]any {
	st, err := readStat(pid)
	if err != nil {
		return nil
	}
	cmd, _ := readCmdline(pid)
	d := map[string]any{"pid": pid, "name": procName(st.comm, cmd), "ppid": st.ppid, "started": st.started}
	status := linuxStatus[st.state]
	if status == "" {
		status = st.state
	}
	d["status"] = status
	d["exe"] = readExe(pid)
	if cwd, err := os.Readlink("/proc/" + itoa(int(pid)) + "/cwd"); err == nil {
		d["cwd"] = cwd
	} else {
		d["cwd"] = nil
	}
	d["username"] = nil
	if uid := realUID(pid); uid != nil {
		if u := lookupUser(*uid); u != nil {
			d["username"] = *u
		} else {
			d["username"] = itoa(*uid)
		}
	}
	d["nice"] = st.nice
	if fds, err := os.ReadDir("/proc/" + itoa(int(pid)) + "/fd"); err == nil {
		d["num_fds"] = len(fds)
	} else {
		d["num_fds"] = nil
	}
	d["num_threads"] = st.threads
	if cmd, err := readCmdline(pid); err == nil {
		d["cmdline"] = cmd
	} else {
		d["cmdline"] = nil
	}
	return d
}
