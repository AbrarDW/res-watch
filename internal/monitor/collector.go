// Package monitor samples every process and the whole system once per tick.
//
// CPU % and I/O rates are computed from deltas against the previous tick, so the
// collector is the only thing that keeps state. Per-core attribution (expensive:
// it reads every thread) and PSS are only sampled for the processes someone watches.
package monitor

import (
	"math"
	"os"
	"os/user"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AbrarDW/res-watch/internal/gpu"
)

const (
	MaxMembers = 200
	MaxPSS     = 400 // cap on processes whose PSS is sampled per tick
	History    = 60  // samples kept per process for backfilling new selections
)

var HistFields = []string{"cpu", "rss", "ior", "iow", "gpu", "gmem"}

var systemUsers = map[string]bool{
	"root": true, "system": true, `nt authority\system`: true, "local service": true, "network service": true,
	`nt authority\local service`: true, `nt authority\network service`: true,
}

// GroupFields: the group kinds a client can subscribe to, and the process field each one matches on.
var GroupFields = map[string]string{"app": "app", "exe": "exe_key", "user": "user"}

// Proc is one process in a snapshot. Pointer fields are null in JSON when unknown.
type Proc struct {
	PID     int32    `json:"pid"`
	PPID    int32    `json:"ppid"`
	Name    string   `json:"name"`
	Exe     *string  `json:"exe"`
	User    *string  `json:"user"`
	UID     *int     `json:"uid"`
	Cmd     string   `json:"cmd"`
	Started float64  `json:"started"`
	CPU     *float64 `json:"cpu"`
	RSS     *int64   `json:"rss"`
	Mem     *float64 `json:"mem"`
	Threads *int     `json:"threads"`
	Status  *string  `json:"status"`
	IOR     *int64   `json:"ior"`
	IOW     *int64   `json:"iow"`
	GPU     *float64 `json:"gpu"`
	GMem    *int64   `json:"gmem"`
	PSS     *int64   `json:"pss,omitempty"`
	Denied  bool     `json:"denied"`
	Kernel  bool     `json:"kernel"`
	System  bool     `json:"system"`
	ExeKey  string   `json:"exe_key"`
	App     string   `json:"app"`
	AppName string   `json:"app_name"`
}

// field returns a group field ("app", "exe_key", "user") as a string; "" when unset.
func (p *Proc) field(name string) string {
	switch name {
	case "app":
		return p.App
	case "exe_key":
		return p.ExeKey
	case "user":
		if p.User != nil {
			return *p.User
		}
	}
	return ""
}

// num returns a numeric field for totals and history; ok is false when it is null.
func (p *Proc) num(name string) (float64, bool) {
	switch name {
	case "cpu":
		return fptr(p.CPU)
	case "rss":
		return iptr(p.RSS)
	case "mem":
		return fptr(p.Mem)
	case "threads":
		if p.Threads != nil {
			return float64(*p.Threads), true
		}
	case "ior":
		return iptr(p.IOR)
	case "iow":
		return iptr(p.IOW)
	case "gpu":
		return fptr(p.GPU)
	case "gmem":
		return iptr(p.GMem)
	case "pss":
		return iptr(p.PSS)
	}
	return 0, false
}

func fptr(v *float64) (float64, bool) {
	if v == nil {
		return 0, false
	}
	return *v, true
}

func iptr(v *int64) (float64, bool) {
	if v == nil {
		return 0, false
	}
	return float64(*v), true
}

func round(v float64, digits int) float64 {
	p := math.Pow(10, float64(digits))
	return math.RoundToEven(v*p) / p
}

// Snapshot is one tick. It is never modified after it is published.
type Snapshot struct {
	TS      float64
	System  map[string]any
	Procs   map[int32]*Proc
	Order   []int32 // pids in ascending order (the order Python's process_iter gave)
	PerCore map[int32][]float64
}

// Spec is one watched entity: kind is pid/app/exe/user; ID is the pid or the group key.
type Spec struct {
	Kind     string
	ID       string
	PID      int32
	Children bool
}

// raw is what a platform sampler reports for one process.
type raw struct {
	pid, ppid int32
	started   float64
	static    *staticInfo
	status    *string
	threads   *int
	cpu       *float64 // user + system seconds
	rss       *int64
	io        *[2]int64 // read, write bytes
	denied    bool
}

type staticInfo struct {
	name   string
	exe    *string
	user   *string
	uid    *int
	cmd    string
	denied bool
}

type staticKey struct {
	pid     int32
	started float64
}

type prevVals struct {
	started float64
	at      float64
	cpu     *float64
	io      *[2]int64
}

type histRow struct {
	tick int
	vals [6]*float64
}

type histEntry struct {
	started float64
	rows    []histRow
}

type histTS struct {
	tick int
	ts   float64
}

// Collector takes snapshots. Safe for concurrent use.
type Collector struct {
	mu          sync.Mutex
	snapMu      sync.RWMutex
	GPU         gpu.Backend
	NCPU        int
	NCPUPhys    int
	PerCore     *PerCoreTracker
	Resolver    *AppResolver
	User        string
	static      map[staticKey]*staticInfo
	prev        map[int32]prevVals
	snapshot    *Snapshot
	tickNo      int
	histTS      []histTS
	hist        map[int32]*histEntry
	totalMem    uint64
	sampler     sampler
	start       time.Time
	systemState systemState
}

// New makes a collector. g may be nil to detect the GPU backend.
func New(g gpu.Backend) *Collector {
	if g == nil {
		g = gpu.Detect()
	}
	c := &Collector{
		GPU: g, User: currentUser(), static: map[staticKey]*staticInfo{}, prev: map[int32]prevVals{},
		hist: map[int32]*histEntry{}, start: time.Now(),
		snapshot: &Snapshot{System: map[string]any{}, Procs: map[int32]*Proc{}, PerCore: map[int32][]float64{}},
	}
	c.NCPU, c.NCPUPhys = cpuCounts()
	c.PerCore = NewPerCoreTracker(c.NCPU)
	c.Resolver = NewAppResolver(readCgroup)
	c.totalMem = totalMemory()
	c.sampler = newSampler()
	c.systemState.prime()
	return c
}

// currentUser mirrors Python's getpass.getuser(): LOGNAME, USER, LNAME, USERNAME, then the account name.
//
// On Windows it is DOMAIN\user, the form process owners have, so the UI's "Mine"
// filter (process user == meta.user) matches your own processes.
func currentUser() string {
	if runtime.GOOS == "windows" {
		if u, err := user.Current(); err == nil && strings.Contains(u.Username, `\`) {
			return u.Username
		}
	}
	for _, k := range []string{"LOGNAME", "USER", "LNAME", "USERNAME"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return "?"
}

func (c *Collector) monotonic() float64 { return time.Since(c.start).Seconds() }

func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func (c *Collector) isSystem(p *Proc) bool {
	if p.Kernel {
		return true
	}
	u := ""
	if p.User != nil {
		u = strings.ToLower(*p.User)
	}
	if u == strings.ToLower(c.User) {
		return false
	}
	if systemUsers[u] {
		return true
	}
	return p.UID != nil && *p.UID < 1000
}

// Snapshot returns the latest snapshot.
func (c *Collector) Snapshot() *Snapshot {
	c.snapMu.RLock()
	defer c.snapMu.RUnlock()
	return c.snapshot
}

// HasSnapshot reports whether at least one tick ran.
func (c *Collector) HasSnapshot() bool { return len(c.Snapshot().Procs) > 0 }

// Tick takes a snapshot; specs are the entities being watched.
func (c *Collector) Tick(specs []Spec) *Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tick(specs)
}

func (c *Collector) staticFor(pid int32, started float64, read func() *staticInfo) *staticInfo {
	k := staticKey{pid, started}
	if st := c.static[k]; st != nil {
		return st
	}
	st := read()
	if st == nil {
		return nil
	}
	if st.user == nil && st.uid != nil {
		u := itoa(*st.uid)
		st.user = &u
	}
	c.static[k] = st
	return st
}

func (c *Collector) tick(specs []Spec) *Snapshot {
	t := c.monotonic()
	procs := map[int32]*Proc{}
	curPrev := map[int32]prevVals{}
	live := map[staticKey]bool{}
	for _, r := range c.sampler.sample(c) {
		live[staticKey{r.pid, r.started}] = true
		st := r.static
		p := &Proc{
			PID: r.pid, PPID: r.ppid, Name: st.name, Exe: st.exe, User: st.user, UID: st.uid, Cmd: st.cmd,
			Started: r.started, RSS: r.rss, Threads: r.threads, Status: r.status, Denied: r.denied,
			Kernel: runtime.GOOS == "linux" && (r.pid == 2 || r.ppid == 2),
		}
		if r.rss != nil && c.totalMem > 0 {
			m := round(float64(*r.rss)/float64(c.totalMem)*100, 2)
			p.Mem = &m
		}
		pv, ok := c.prev[r.pid]
		if ok && pv.started == r.started {
			if dt := t - pv.at; dt > 0 {
				if r.cpu != nil && pv.cpu != nil {
					v := round(math.Max(0, (*r.cpu-*pv.cpu)/dt*100), 2)
					p.CPU = &v
				}
				if r.io != nil && pv.io != nil {
					rd := int64(math.Max(0, float64(r.io[0]-pv.io[0])/dt))
					wr := int64(math.Max(0, float64(r.io[1]-pv.io[1])/dt))
					p.IOR, p.IOW = &rd, &wr
				}
			}
		} else if r.cpu != nil {
			z := 0.0
			p.CPU = &z
		}
		curPrev[r.pid] = prevVals{r.started, t, r.cpu, r.io}
		procs[r.pid] = p
	}
	dropReusedParents(procs)
	c.prev = curPrev
	for k := range c.static {
		if !live[k] {
			delete(c.static, k)
		}
	}
	order := make([]int32, 0, len(procs))
	for pid := range procs {
		order = append(order, pid)
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })

	for _, pid := range order {
		p := procs[pid]
		p.System = c.isSystem(p)
		if p.Kernel {
			p.ExeKey = "kernel"
		} else {
			p.ExeKey = BaseKey(p.Exe, p.Name)
		}
	}
	c.Resolver.Assign(procs, order)

	for pid, g := range c.GPU.PerProcess() {
		if p := procs[pid]; p != nil {
			p.GPU = g.Util
			m := g.Mem
			p.GMem = &m
		}
	}

	snap := &Snapshot{Procs: procs, Order: order}
	watched := map[int32]bool{}
	for _, s := range specs {
		for _, pid := range resolvePIDs(snap, s) {
			watched[pid] = true
		}
	}
	wl := make([]int32, 0, len(watched))
	for pid := range watched {
		wl = append(wl, pid)
	}
	sort.Slice(wl, func(i, j int) bool { return wl[i] < wl[j] })
	snap.PerCore = map[int32][]float64{}
	if len(wl) > 0 {
		snap.PerCore = c.PerCore.Sample(wl, t)
	}
	if pssSupported {
		samplePSS(procs, wl)
	}
	snap.System = c.system(procs)
	snap.TS = now()
	c.record(procs, order, snap.TS)
	c.snapMu.Lock()
	c.snapshot = snap
	c.snapMu.Unlock()
	return snap
}

func samplePSS(procs map[int32]*Proc, pids []int32) {
	if len(pids) > MaxPSS {
		pids = pids[:MaxPSS]
	}
	for _, pid := range pids {
		if p := procs[pid]; p != nil {
			if v, ok := readPSS(pid); ok {
				p.PSS = &v
			}
		}
	}
}

// record remembers this tick's values for every process.
func (c *Collector) record(procs map[int32]*Proc, order []int32, ts float64) {
	c.tickNo++
	c.histTS = append(c.histTS, histTS{c.tickNo, ts})
	if len(c.histTS) > History {
		c.histTS = c.histTS[len(c.histTS)-History:]
	}
	hist := make(map[int32]*histEntry, len(procs))
	for _, pid := range order {
		p := procs[pid]
		e := c.hist[pid]
		if e == nil || e.started != p.Started {
			e = &histEntry{started: p.Started}
		}
		row := histRow{tick: c.tickNo}
		for i, f := range HistFields {
			if v, ok := p.num(f); ok {
				vv := v
				row.vals[i] = &vv
			}
		}
		e.rows = append(e.rows, row)
		if len(e.rows) > History {
			e.rows = e.rows[len(e.rows)-History:]
		}
		hist[pid] = e
	}
	c.hist = hist
}

// Backfill is the history of an entity over the retained ticks, summed over its current members.
func (c *Collector) Backfill(s Spec) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := c.Snapshot()
	pids := resolvePIDs(snap, s)
	index := map[int]int{}
	ts := make([]float64, len(c.histTS))
	for i, h := range c.histTS {
		index[h.tick] = i
		ts[i] = h.ts
	}
	out := map[string]any{"id": s.Kind + ":" + s.ID, "ts": ts}
	cols := make([][]*float64, len(HistFields))
	for i := range cols {
		cols[i] = make([]*float64, len(ts))
	}
	for _, pid := range pids {
		e := c.hist[pid]
		if e == nil {
			continue
		}
		for _, row := range e.rows {
			i, ok := index[row.tick]
			if !ok {
				continue
			}
			for f, v := range row.vals {
				if v == nil {
					continue
				}
				sum := *v
				if cols[f][i] != nil {
					sum += *cols[f][i]
				}
				cols[f][i] = &sum
			}
		}
	}
	for i, f := range HistFields {
		out[f] = cols[i]
	}
	return out
}

// Meta describes the machine and what is supported.
func (c *Collector) Meta() map[string]any {
	host, _ := os.Hostname()
	return map[string]any{
		"hostname": host, "platform": platformName(), "os": pyPlatform(), "user": c.User,
		"cores": c.NCPU, "cores_physical": c.NCPUPhys, "percore_supported": c.PerCore.Supported(),
		"pss_supported": pssSupported, "gpu": c.GPU.Info(),
	}
}

// pyPlatform is the value of Python's sys.platform, which the web UI receives as meta.os.
func pyPlatform() string {
	switch runtime.GOOS {
	case "windows":
		return "win32"
	case "linux":
		return "linux"
	}
	return runtime.GOOS
}

// dropReusedParents sets PPID to -1 where the process that has that PID started after the child.
//
// Windows never updates the parent PID of an orphan and soon gives the PID to another process,
// which would then "adopt" the orphan and everything below it.
func dropReusedParents(procs map[int32]*Proc) {
	for _, p := range procs {
		if parent := procs[p.PPID]; parent != nil && parent.Started > p.Started {
			p.PPID = -1
		}
	}
}

// Descendants lists every process below pid in the snapshot.
func Descendants(snap *Snapshot, pid int32) []int32 {
	kids := map[int32][]int32{}
	for _, q := range snap.Order {
		p := snap.Procs[q]
		kids[p.PPID] = append(kids[p.PPID], p.PID)
	}
	var out []int32
	seen := map[int32]bool{}
	stack := []int32{pid}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, k := range kids[cur] {
			if !seen[k] && k != pid {
				seen[k] = true
				out = append(out, k)
				stack = append(stack, k)
			}
		}
	}
	return out
}

func resolvePIDs(snap *Snapshot, s Spec) []int32 {
	if field, ok := GroupFields[s.Kind]; ok {
		var out []int32
		for _, pid := range snap.Order {
			v := snap.Procs[pid].field(field)
			if v == "" {
				v = "?"
			}
			if v == s.ID {
				out = append(out, pid)
			}
		}
		return out
	}
	if snap.Procs[s.PID] == nil {
		return nil
	}
	out := []int32{s.PID}
	if s.Children {
		out = append(out, Descendants(snap, s.PID)...)
	}
	return out
}

// ResolvePIDs returns the pids an entity covers in snap.
func (c *Collector) ResolvePIDs(snap *Snapshot, s Spec) []int32 { return resolvePIDs(snap, s) }

// Entity is the aggregate an entity sends every tick.
func (c *Collector) Entity(snap *Snapshot, s Spec) map[string]any {
	pids := resolvePIDs(snap, s)
	var key any = s.ID
	if s.Kind == "pid" {
		key = s.PID
	}
	ent := map[string]any{"id": s.Kind + ":" + s.ID, "kind": s.Kind, "key": key, "count": len(pids)}
	if len(pids) == 0 {
		ent["gone"] = true
		return ent
	}
	total := func(f string) any {
		sum, any_ := 0.0, false
		for _, pid := range pids {
			if v, ok := snap.Procs[pid].num(f); ok {
				sum += v
				any_ = true
			}
		}
		if !any_ {
			return nil
		}
		return round(sum, 2)
	}
	ent["gone"] = false
	for _, f := range []string{"cpu", "rss", "mem", "threads", "ior", "iow", "gpu", "gmem", "pss"} {
		ent[f] = total(f)
	}
	if c.PerCore.Supported() {
		cores := make([]float64, c.NCPU)
		for _, pid := range pids {
			for i, v := range snap.PerCore[pid] {
				if i < len(cores) {
					cores[i] += v
				}
			}
		}
		for i := range cores {
			cores[i] = round(cores[i], 2)
		}
		ent["per_core"] = cores
	} else {
		ent["per_core"] = nil
	}
	if s.Kind == "pid" {
		p := snap.Procs[s.PID]
		ent["name"], ent["user"], ent["cmd"], ent["status"] = p.Name, p.User, p.Cmd, p.Status
		ent["started"], ent["ppid"], ent["app"], ent["exe"] = p.Started, p.PPID, p.App, p.Exe
		ent["pid"], ent["denied"] = p.PID, p.Denied
	} else {
		first := snap.Procs[pids[0]]
		if s.Kind == "app" {
			name := first.AppName
			if name == "" {
				name = s.ID
			}
			ent["name"] = name
		} else {
			ent["name"] = s.ID
		}
		users := map[string]bool{}
		started := math.Inf(1)
		for _, pid := range pids {
			p := snap.Procs[pid]
			u := "?"
			if p.User != nil && *p.User != "" {
				u = *p.User
			}
			users[u] = true
			started = math.Min(started, p.Started)
		}
		ent["users"] = sortedKeys(users)
		ent["started"] = started
	}
	members := append([]int32(nil), pids...)
	sort.SliceStable(members, func(i, j int) bool {
		a, b := snap.Procs[members[i]], snap.Procs[members[j]]
		ac, _ := fptr(a.CPU)
		bc, _ := fptr(b.CPU)
		if ac != bc {
			return ac > bc
		}
		ar, _ := iptr(a.RSS)
		br, _ := iptr(b.RSS)
		return ar > br
	})
	if len(members) > MaxMembers {
		members = members[:MaxMembers]
	}
	list := make([]map[string]any, 0, len(members))
	for _, pid := range members {
		p := snap.Procs[pid]
		list = append(list, map[string]any{"pid": p.PID, "name": p.Name, "cpu": p.CPU, "rss": p.RSS,
			"gpu": p.GPU, "gmem": p.GMem, "cmd": truncRunes(p.Cmd, 120)})
	}
	ent["members"] = list
	return ent
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ListedProc is one row of /api/processes.
type ListedProc struct {
	PID     int32    `json:"pid"`
	PPID    int32    `json:"ppid"`
	Name    string   `json:"name"`
	User    *string  `json:"user"`
	CPU     *float64 `json:"cpu"`
	RSS     *int64   `json:"rss"`
	Mem     *float64 `json:"mem"`
	Threads *int     `json:"threads"`
	Status  *string  `json:"status"`
	GPU     *float64 `json:"gpu"`
	GMem    *int64   `json:"gmem"`
	App     string   `json:"app"`
	AppName string   `json:"app_name"`
	ExeKey  string   `json:"exe_key"`
	Kernel  bool     `json:"kernel"`
	System  bool     `json:"system"`
	Denied  bool     `json:"denied"`
	Cmd     string   `json:"cmd"`
}

func (c *Collector) ProcessList(snap *Snapshot) []ListedProc {
	if snap == nil {
		snap = c.Snapshot()
	}
	out := make([]ListedProc, 0, len(snap.Order))
	for _, pid := range snap.Order {
		p := snap.Procs[pid]
		out = append(out, ListedProc{p.PID, p.PPID, p.Name, p.User, p.CPU, p.RSS, p.Mem, p.Threads, p.Status,
			p.GPU, p.GMem, p.App, p.AppName, p.ExeKey, p.Kernel, p.System, p.Denied, p.Cmd})
	}
	return out
}

// AppRow is one row of /api/apps.
type AppRow struct {
	Key    string   `json:"key"`
	Name   string   `json:"name"`
	Count  int      `json:"count"`
	CPU    float64  `json:"cpu"`
	RSS    int64    `json:"rss"`
	GPU    *float64 `json:"gpu"`
	GMem   *int64   `json:"gmem"`
	Users  []string `json:"users"`
	PIDs   []int32  `json:"pids"`
	System bool     `json:"system"`
	Kernel bool     `json:"kernel"`
	users  map[string]bool
}

func (c *Collector) AppList(snap *Snapshot) []*AppRow {
	if snap == nil {
		snap = c.Snapshot()
	}
	apps := map[string]*AppRow{}
	var order []*AppRow
	for _, pid := range snap.Order {
		p := snap.Procs[pid]
		a := apps[p.App]
		if a == nil {
			name := p.AppName
			if name == "" {
				name = p.App
			}
			a = &AppRow{Key: p.App, Name: name, System: true, Kernel: p.Kernel, users: map[string]bool{}, PIDs: []int32{}}
			apps[p.App] = a
			order = append(order, a)
		}
		a.Count++
		if v, ok := fptr(p.CPU); ok {
			a.CPU += v
		}
		if p.RSS != nil {
			a.RSS += *p.RSS
		}
		if p.GPU != nil {
			v := *p.GPU
			if a.GPU != nil {
				v += *a.GPU
			}
			a.GPU = &v
		}
		if p.GMem != nil {
			v := *p.GMem
			if a.GMem != nil {
				v += *a.GMem
			}
			a.GMem = &v
		}
		u := "?"
		if p.User != nil && *p.User != "" {
			u = *p.User
		}
		a.users[u] = true
		a.PIDs = append(a.PIDs, p.PID)
		a.System = a.System && p.System
	}
	for _, a := range order {
		a.Users = sortedKeys(a.users)
		a.CPU = round(a.CPU, 2)
	}
	sort.SliceStable(order, func(i, j int) bool { return order[i].CPU > order[j].CPU })
	return order
}

// ProcessDetail reads the fields the Details tab shows; nil when the process does not exist.
func (c *Collector) ProcessDetail(pid int32) map[string]any {
	d := processDetail(pid)
	if d == nil {
		return nil
	}
	if p := c.Snapshot().Procs[pid]; p != nil {
		d["app"], d["app_name"] = p.App, p.AppName
	}
	return d
}

func itoa(i int) string {
	neg := i < 0
	if neg {
		i = -i
	}
	var b [20]byte
	n := len(b)
	for {
		n--
		b[n] = byte('0' + i%10)
		i /= 10
		if i == 0 {
			break
		}
	}
	if neg {
		n--
		b[n] = '-'
	}
	return string(b[n:])
}

func ptr[T any](v T) *T { return &v }
