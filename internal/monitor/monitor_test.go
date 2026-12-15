package monitor

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AbrarDW/res-watch/internal/gpu"
)

// TestMain lets the test binary act as a child process:
//
//	RESWATCH_TEST_CHILD=sleep   sleeps
//	RESWATCH_TEST_CHILD=burn    busy loop (optionally pinned to RESWATCH_TEST_CORE on Linux)
//	RESWATCH_TEST_CHILD=spawn3  starts three burn children, then sleeps
func TestMain(m *testing.M) {
	switch os.Getenv("RESWATCH_TEST_CHILD") {
	case "sleep":
		time.Sleep(60 * time.Second)
		os.Exit(0)
	case "burn":
		pinToCore()
		burn()
	case "spawn3":
		var kids []*exec.Cmd
		for i := 0; i < 3; i++ {
			c := exec.Command(os.Args[0])
			c.Env = append(os.Environ(), "RESWATCH_TEST_CHILD=burn")
			if err := c.Start(); err == nil {
				kids = append(kids, c)
			}
		}
		go func() { // die with the parent test process
			for {
				time.Sleep(200 * time.Millisecond)
				if os.Getppid() == 1 {
					break
				}
			}
			for _, k := range kids {
				_ = k.Process.Kill()
			}
			os.Exit(0)
		}()
		time.Sleep(60 * time.Second)
		for _, k := range kids {
			_ = k.Process.Kill()
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

var sink int

func burn() {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		for i := 0; i < 1e6; i++ {
			sink += i
		}
	}
	os.Exit(0)
}

func child(t *testing.T, kind string, env ...string) *exec.Cmd {
	t.Helper()
	c := exec.Command(os.Args[0])
	c.Env = append(append(os.Environ(), "RESWATCH_TEST_CHILD="+kind), env...)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Process.Kill(); _, _ = c.Process.Wait() })
	return c
}

func make_() *Collector { return New(gpu.NewNull("")) }

// selfKey is the exe key of the running test binary ("monitor.test").
func selfKey() string {
	exe, _ := os.Executable()
	return NormalizeName(filepath.Base(exe))
}

func me() int32 { return int32(os.Getpid()) }

func TestSnapshotContainsOwnProcess(t *testing.T) {
	c := make_()
	c.Tick(nil)
	snap := c.Tick(nil)
	p := snap.Procs[me()]
	if p == nil || p.RSS == nil || *p.RSS <= 0 || p.CPU == nil {
		t.Fatalf("own process: %+v", p)
	}
	if p.App != selfKey() || p.ExeKey != selfKey() {
		t.Fatalf("app %q exe_key %q, want %q", p.App, p.ExeKey, selfKey())
	}
	if p.Threads == nil || *p.Threads < 1 || p.Status == nil || *p.Status != "running" && *p.Status != "sleeping" {
		t.Fatalf("threads/status: %v %v", p.Threads, p.Status)
	}
	if p.User == nil || *p.User == "" {
		t.Fatal("own user unknown")
	}
	// the UI's "Mine" filter compares process users with meta.user
	if c.Meta()["user"] != *p.User {
		t.Fatalf("meta.user %q != own process user %q", c.Meta()["user"], *p.User)
	}
	if p.System {
		t.Fatal("own process must not be a system process")
	}
	sys := snap.System
	if len(sys["per_core"].([]float64)) != c.NCPU {
		t.Fatalf("per_core: %v", sys["per_core"])
	}
	if sys["ram_total"].(uint64) == 0 || len(sys["gpus"].([]map[string]any)) != 0 {
		t.Fatal(sys)
	}
	if sys["proc_count"].(int) != len(snap.Procs) || len(snap.Procs) < 5 {
		t.Fatal("proc count")
	}
}

func TestEntityFieldsAndGonePID(t *testing.T) {
	c := make_()
	snap := c.Tick(nil)
	e := c.Entity(snap, Spec{Kind: "pid", ID: strconv.Itoa(os.Getpid()), PID: me()})
	for _, k := range []string{"cpu", "rss", "threads", "per_core", "name", "members", "gone", "pid", "status", "cmd"} {
		if _, ok := e[k]; !ok {
			t.Fatalf("missing %s in %v", k, e)
		}
	}
	if e["gone"] != false || e["id"] != "pid:"+strconv.Itoa(os.Getpid()) {
		t.Fatal(e)
	}
	g := c.Entity(snap, Spec{Kind: "pid", ID: "4206649", PID: 4206649})
	if g["gone"] != true {
		t.Fatal(g)
	}
}

func TestChildrenAndAppAggregation(t *testing.T) {
	kid := child(t, "sleep")
	c := make_()
	time.Sleep(300 * time.Millisecond)
	snap := c.Tick(nil)
	solo := c.Entity(snap, Spec{Kind: "pid", ID: strconv.Itoa(os.Getpid()), PID: me()})
	fam := c.Entity(snap, Spec{Kind: "pid", ID: strconv.Itoa(os.Getpid()), PID: me(), Children: true})
	if fam["count"].(int) != solo["count"].(int)+1 {
		t.Fatalf("family %v solo %v", fam["count"], solo["count"])
	}
	if fam["rss"].(float64) <= solo["rss"].(float64) {
		t.Fatal("family rss")
	}
	var app *AppRow
	for _, a := range c.AppList(snap) {
		if a.Key == selfKey() {
			app = a
		}
	}
	if app == nil || !containsPID(app.PIDs, int32(kid.Process.Pid)) {
		t.Fatalf("child not in app %q: %+v", selfKey(), app)
	}
}

func containsPID(list []int32, pid int32) bool {
	for _, p := range list {
		if p == pid {
			return true
		}
	}
	return false
}

func TestProcessDetail(t *testing.T) {
	c := make_()
	c.Tick(nil)
	d := c.ProcessDetail(me())
	if d == nil || d["pid"] != me() {
		t.Fatal(d)
	}
	cmd, _ := d["cmdline"].([]string)
	if len(cmd) == 0 {
		t.Fatalf("cmdline: %v", d["cmdline"])
	}
	for _, k := range []string{"name", "ppid", "started", "status", "exe", "cwd", "username", "nice", "num_threads", "app", "app_name"} {
		if _, ok := d[k]; !ok {
			t.Errorf("missing %s", k)
		}
	}
	if d["cwd"] == nil {
		t.Error("own cwd should be readable")
	}
	if c.ProcessDetail(4206649) != nil {
		t.Fatal("unknown pid must be nil")
	}
}

func TestGroupKindsExeAndUser(t *testing.T) {
	kid := child(t, "sleep")
	c := make_()
	time.Sleep(300 * time.Millisecond)
	snap := c.Tick(nil)
	p := snap.Procs[me()]
	byExe := c.Entity(snap, Spec{Kind: "exe", ID: selfKey()})
	if byExe["count"].(int) < 2 || byExe["name"] != selfKey() {
		t.Fatal(byExe)
	}
	found := false
	for _, m := range byExe["members"].([]map[string]any) {
		if m["pid"] == int32(kid.Process.Pid) {
			found = true
		}
	}
	if !found {
		t.Fatal("child not a member")
	}
	byUser := c.Entity(snap, Spec{Kind: "user", ID: *p.User})
	if byUser["count"].(int) < byExe["count"].(int)-1 || byUser["name"] != *p.User {
		t.Fatal(byUser)
	}
	if c.Entity(snap, Spec{Kind: "user", ID: "no-such-user-xyz"})["gone"] != true {
		t.Fatal("unknown user")
	}
	for _, lp := range c.ProcessList(snap) {
		if lp.PID == me() && lp.ExeKey != selfKey() {
			t.Fatal(lp.ExeKey)
		}
	}
}

func TestBackfillReturnsRecentHistory(t *testing.T) {
	c := make_()
	for i := 0; i < 4; i++ {
		c.Tick(nil)
		time.Sleep(50 * time.Millisecond)
	}
	bf := c.Backfill(Spec{Kind: "pid", ID: strconv.Itoa(os.Getpid()), PID: me()})
	ts := bf["ts"].([]float64)
	if bf["id"] != "pid:"+strconv.Itoa(os.Getpid()) || len(ts) != 4 {
		t.Fatal(bf)
	}
	for i := 1; i < len(ts); i++ {
		if ts[i] < ts[i-1] {
			t.Fatal("ts not sorted")
		}
	}
	rss := bf["rss"].([]*float64)
	for _, v := range rss {
		if v == nil || *v <= 0 {
			t.Fatal("rss gap")
		}
	}
	app := c.Backfill(Spec{Kind: "app", ID: selfKey()})["rss"].([]*float64)
	for i := range app {
		if *app[i] < *rss[i] {
			t.Fatal("app sum < member")
		}
	}
	for _, v := range c.Backfill(Spec{Kind: "pid", ID: "4206593", PID: 4206593})["rss"].([]*float64) {
		if v != nil {
			t.Fatal("unknown pid must be all gaps")
		}
	}
	for _, f := range HistFields {
		if _, ok := bf[f]; !ok {
			t.Fatal("missing", f)
		}
	}
}

func TestHistoryIsBounded(t *testing.T) {
	c := make_()
	one, two := 1.0, int64(2)
	for i := 0; i < History+5; i++ {
		c.record(map[int32]*Proc{1: {PID: 1, Started: 1, CPU: &one, RSS: &two}}, []int32{1}, float64(i))
	}
	if len(c.histTS) != History || len(c.hist[1].rows) != History {
		t.Fatal(len(c.histTS), len(c.hist[1].rows))
	}
	c.record(map[int32]*Proc{}, nil, 0) // process gone -> its history is dropped
	if len(c.hist) != 0 {
		t.Fatal("history kept for a gone process")
	}
}

// fakeSampler reports a fixed process list.
type fakeSampler []raw

func (f fakeSampler) sample(*Collector) []raw { return f }

func TestReusedParentPIDAdoptsNothing(t *testing.T) {
	proc := func(pid, ppid int32, started float64) raw {
		return raw{pid: pid, ppid: ppid, started: started, static: &staticInfo{name: "tool.exe"}}
	}
	c := make_()
	c.sampler = fakeSampler{
		proc(100, 50, 10),  // orphan whose parent's PID is free
		proc(101, 900, 11), // orphan whose parent's PID was reused
		proc(102, 101, 12),
		proc(900, 50, 20), // started after 101, so it can't be its parent
		proc(901, 900, 20),
		proc(902, 900, 21),
	}
	snap := c.Tick(nil)
	if got := Descendants(snap, 900); len(got) != 2 || !containsPID(got, 901) || !containsPID(got, 902) {
		t.Fatalf("descendants of 900: %v", got)
	}
	if got := Descendants(snap, 101); len(got) != 1 || got[0] != 102 {
		t.Fatalf("descendants of 101: %v", got)
	}
	if snap.Procs[101].PPID != -1 || snap.Procs[100].PPID != 50 || snap.Procs[902].PPID != 900 {
		t.Fatal("wrong parents", snap.Procs[101].PPID, snap.Procs[100].PPID, snap.Procs[902].PPID)
	}
}

func TestSpawnedChildrenFormOneApp(t *testing.T) {
	parent := child(t, "spawn3")
	ppid := int32(parent.Process.Pid)
	c := make_()
	// wait until all three children run: starting processes is slow on Windows runners
	deadline := time.Now().Add(20 * time.Second)
	var snap *Snapshot
	for time.Now().Before(deadline) {
		snap = c.Tick(nil)
		if len(kidsOf(snap, ppid)) == 3 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	c.Tick(nil)
	time.Sleep(time.Second)
	snap = c.Tick(nil)
	kids := kidsOf(snap, ppid)
	t.Cleanup(func() {
		for _, k := range kidsOf(c.Tick(nil), ppid) {
			if p, err := os.FindProcess(int(k)); err == nil {
				_ = p.Kill()
			}
		}
	})
	if len(kids) != 3 {
		t.Fatalf("%d children", len(kids))
	}
	for _, k := range kids {
		if snap.Procs[k].App != selfKey() {
			t.Fatalf("child app %q", snap.Procs[k].App)
		}
	}
	ent := c.Entity(snap, Spec{Kind: "pid", ID: strconv.Itoa(int(ppid)), PID: ppid, Children: true})
	if ent["count"].(int) != 4 {
		t.Fatal(ent["count"])
	}
	// the family total is exactly the sum of its members ...
	sum := 0.0
	for _, m := range append([]int32{ppid}, kids...) {
		if v := snap.Procs[m].CPU; v != nil {
			sum += *v
		}
	}
	if d := ent["cpu"].(float64) - sum; d > 0.05 || d < -0.05 {
		t.Fatalf("family cpu %v, members %v", ent["cpu"], sum)
	}
	// ... and the three busy loops are clearly busy (loose floor: CI runners share their cores)
	if ent["cpu"].(float64) <= 100 {
		t.Fatalf("busy family only %v%%", ent["cpu"])
	}
}

func kidsOf(snap *Snapshot, ppid int32) []int32 {
	var out []int32
	for _, pid := range snap.Order {
		if snap.Procs[pid].PPID == ppid {
			out = append(out, pid)
		}
	}
	return out
}

func TestPSSSampledForWatchedProcessesOnly(t *testing.T) {
	if !pssSupported {
		t.Skip("PSS is Linux only")
	}
	c := make_()
	snap := c.Tick([]Spec{{Kind: "pid", ID: strconv.Itoa(os.Getpid()), PID: me()}})
	p := snap.Procs[me()]
	if p.PSS == nil || *p.PSS <= 0 || float64(*p.PSS) > float64(*p.RSS)*1.05 {
		t.Fatalf("pss %v rss %v", p.PSS, p.RSS)
	}
	e := c.Entity(snap, Spec{Kind: "pid", ID: strconv.Itoa(os.Getpid()), PID: me()})
	if e["pss"].(float64) != float64(*p.PSS) {
		t.Fatal(e["pss"])
	}
	for pid, q := range snap.Procs {
		if pid != me() && q.PPID != me() && q.PSS != nil {
			t.Fatal("unwatched process sampled")
		}
	}
}

func TestMetaAndLists(t *testing.T) {
	c := make_()
	snap := c.Tick(nil)
	m := c.Meta()
	for _, k := range []string{"hostname", "platform", "os", "user", "cores", "cores_physical", "percore_supported", "pss_supported", "gpu"} {
		if _, ok := m[k]; !ok {
			t.Fatal("meta missing", k)
		}
	}
	wantOS := map[string]string{"windows": "win32", "linux": "linux", "darwin": "darwin"}[runtime.GOOS]
	if m["os"] != wantOS {
		t.Fatal(m["os"])
	}
	apps := c.AppList(snap)
	for i := 1; i < len(apps); i++ {
		if apps[i].CPU > apps[i-1].CPU {
			t.Fatal("apps not sorted by cpu")
		}
	}
	total := 0
	for _, a := range apps {
		total += a.Count
	}
	if total != len(snap.Procs) || len(c.ProcessList(snap)) != len(snap.Procs) {
		t.Fatal("every process is in exactly one app")
	}
	if !strings.Contains(platformName(), " ") && runtime.GOOS != "darwin" {
		t.Fatal(platformName())
	}
}

// A steady-state tick must stay cheap (the Python version took seconds on Windows).
func TestTickIsFast(t *testing.T) {
	c := make_()
	c.Tick(nil)
	start := time.Now()
	const n = 5
	for i := 0; i < n; i++ {
		c.Tick(nil)
	}
	per := time.Since(start) / n
	t.Logf("tick: %v for %d processes", per, len(c.Snapshot().Procs))
	if per > 750*time.Millisecond {
		t.Fatalf("tick takes %v", per)
	}
}
