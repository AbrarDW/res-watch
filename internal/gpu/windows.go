//go:build windows

package gpu

// Every GPU on Windows, from any vendor, through the counters Task Manager uses:
//   \GPU Engine(*)\Utilization Percentage      per process × adapter × engine
//   \GPU Adapter Memory(*)\{Dedicated,Shared} Usage
//   \GPU Process Memory(*)\{Dedicated,Shared} Usage
// Adapter names, vendors and memory sizes come from DXGI. NVIDIA cards are left to
// NVML (temperature, power, clocks) but their per-process use still comes from here.

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func platformBackends() ([]Backend, []string) {
	var parts []Backend
	var reasons []string
	nv, nvErr := newNVML()
	if nvErr != nil {
		reasons = append(reasons, "nvml: "+nvErr.Error())
		nv = nil
	}
	w, err := newWindowsGPU(nv != nil)
	if err != nil {
		reasons = append(reasons, "windows counters: "+err.Error())
		w = nil
	}
	if nv != nil {
		nv.NoPerProcess = w != nil // the Windows counters cover every adapter
		parts = append(parts, &nvmlWithCounters{nv, w})
	}
	if w != nil { // kept even with no devices of its own: it supplies every per-process figure
		parts = append(parts, w)
	}
	return parts, reasons
}

// nvmlWithCounters fills NVIDIA readings NVML could not give (it returns no utilization
// while the card changes power state) from the Windows counters for the same adapter.
type nvmlWithCounters struct {
	nv *NVML
	w  *WindowsGPU
}

func (n *nvmlWithCounters) Info() map[string]any          { return n.nv.Info() }
func (n *nvmlWithCounters) PerProcess() map[int32]ProcGPU { return n.nv.PerProcess() }

func (n *nvmlWithCounters) Devices() []map[string]any {
	devs := n.nv.Devices()
	if n.w == nil {
		return devs
	}
	for _, d := range devs {
		name, _ := d["name"].(string)
		util, enc, dec, ok := n.w.engineFigures(name)
		if !ok {
			continue
		}
		for k, v := range map[string]*float64{"util": &util, "enc": enc, "dec": dec} {
			if d[k] == nil && v != nil {
				d[k] = *v
			}
		}
	}
	return devs
}

// ------------------------------------------------------------------ DXGI

type luid struct {
	Low  uint32
	High int32
}

func (l luid) key() string { return fmt.Sprintf("0x%08x_0x%08x", uint32(l.High), l.Low) }

type dxgiAdapterDesc1 struct {
	Description           [128]uint16
	VendorID              uint32
	DeviceID              uint32
	SubSysID              uint32
	Revision              uint32
	DedicatedVideoMemory  uintptr
	DedicatedSystemMemory uintptr
	SharedSystemMemory    uintptr
	AdapterLuid           luid
	Flags                 uint32
}

// Adapter is one GPU from DXGI.
type Adapter struct {
	Name       string
	Vendor     uint32
	Dedicated  uint64
	Shared     uint64
	LUID       string
	Integrated bool
	Software   bool
}

var (
	dxgi                  = windows.NewLazySystemDLL("dxgi.dll")
	procCreateDXGIFactory = dxgi.NewProc("CreateDXGIFactory1")
	iidIDXGIFactory1      = windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
)

// comObject is a COM interface pointer: its first word points at the method table.
type comObject struct{ vtbl *[64]uintptr }

// comCall calls method n of a COM object's vtable.
func comCall(obj *comObject, n int, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(obj.vtbl[n], append([]uintptr{uintptr(unsafe.Pointer(obj))}, args...)...)
	return r
}

const (
	vtRelease       = 2
	vtEnumAdapters1 = 12 // IUnknown(3) + IDXGIObject(4) + IDXGIFactory(5)
	vtGetDesc1      = 10 // IUnknown(3) + IDXGIObject(4) + IDXGIAdapter(3)
	dxgiNotFound    = 0x887A0002
	adapterSoftware = 2
)

// listAdapters enumerates the GPUs DXGI knows.
func listAdapters() ([]Adapter, error) {
	if err := procCreateDXGIFactory.Find(); err != nil {
		return nil, err
	}
	var factory *comObject
	r, _, _ := procCreateDXGIFactory.Call(uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&factory)))
	if r != 0 || factory == nil {
		return nil, fmt.Errorf("CreateDXGIFactory1 failed (0x%x)", r)
	}
	defer comCall(factory, vtRelease)
	var out []Adapter
	for i := 0; i < 32; i++ {
		var ad *comObject
		r := comCall(factory, vtEnumAdapters1, uintptr(i), uintptr(unsafe.Pointer(&ad)))
		if uint32(r) == dxgiNotFound || ad == nil {
			break
		}
		var d dxgiAdapterDesc1
		ok := comCall(ad, vtGetDesc1, uintptr(unsafe.Pointer(&d))) == 0
		comCall(ad, vtRelease)
		if !ok {
			continue
		}
		out = append(out, Adapter{
			Name: windows.UTF16ToString(d.Description[:]), Vendor: d.VendorID,
			Dedicated: uint64(d.DedicatedVideoMemory), Shared: uint64(d.SharedSystemMemory),
			LUID: d.AdapterLuid.key(), Integrated: isIntegrated(uint64(d.DedicatedVideoMemory)),
			Software: d.Flags&adapterSoftware != 0 || d.VendorID == 0x1414, // Microsoft Basic Render Driver
		})
	}
	return out, nil
}

// ------------------------------------------------------------------- PDH

var (
	pdh                             = windows.NewLazySystemDLL("pdh.dll")
	procPdhOpenQuery                = pdh.NewProc("PdhOpenQueryW")
	procPdhAddEnglishCounter        = pdh.NewProc("PdhAddEnglishCounterW")
	procPdhCollectQueryData         = pdh.NewProc("PdhCollectQueryData")
	procPdhGetFormattedCounterArray = pdh.NewProc("PdhGetFormattedCounterArrayW")
)

const (
	pdhFmtDouble   = 0x200
	pdhFmtNoCap100 = 0x8000
	pdhMoreData    = 0x800007D2
)

type pdhItem struct {
	Name   *uint16
	Status uint32
	_      uint32
	Value  float64
}

type pdhQuery struct {
	q        uintptr
	counters map[string]uintptr
}

func newPDH(paths ...string) (*pdhQuery, error) {
	if err := procPdhOpenQuery.Find(); err != nil {
		return nil, err
	}
	p := &pdhQuery{counters: map[string]uintptr{}}
	if r, _, _ := procPdhOpenQuery.Call(0, 0, uintptr(unsafe.Pointer(&p.q))); r != 0 {
		return nil, fmt.Errorf("PdhOpenQuery failed (0x%x)", r)
	}
	for _, path := range paths {
		var c uintptr
		ptr, _ := windows.UTF16PtrFromString(path)
		if r, _, _ := procPdhAddEnglishCounter.Call(p.q, uintptr(unsafe.Pointer(ptr)), 0, uintptr(unsafe.Pointer(&c))); r != 0 {
			return nil, fmt.Errorf("counter %s not available (0x%x)", path, r)
		}
		p.counters[path] = c
	}
	p.collect()
	return p, nil
}

func (p *pdhQuery) collect() { procPdhCollectQueryData.Call(p.q) }

// values returns instance name -> value; several instances may share a name, so values are summed.
func (p *pdhQuery) values(path string) map[string]float64 {
	c := p.counters[path]
	out := map[string]float64{}
	var size, count uint32
	r, _, _ := procPdhGetFormattedCounterArray.Call(c, pdhFmtDouble|pdhFmtNoCap100, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), 0)
	if uint32(r) != pdhMoreData || size == 0 {
		return out
	}
	buf := make([]byte, size)
	r, _, _ = procPdhGetFormattedCounterArray.Call(c, pdhFmtDouble|pdhFmtNoCap100, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&buf[0])))
	if r != 0 {
		return out
	}
	items := unsafe.Slice((*pdhItem)(unsafe.Pointer(&buf[0])), count)
	for _, it := range items {
		if it.Status != 0 && it.Status != 1 { // PDH_CSTATUS_VALID_DATA / NEW_DATA
			continue
		}
		out[windows.UTF16PtrToString(it.Name)] += it.Value
	}
	return out
}

// ------------------------------------------------------------ the source

const (
	cEngine    = `\GPU Engine(*)\Utilization Percentage`
	cAdapDed   = `\GPU Adapter Memory(*)\Dedicated Usage`
	cAdapShr   = `\GPU Adapter Memory(*)\Shared Usage`
	cProcDed   = `\GPU Process Memory(*)\Dedicated Usage`
	cProcShr   = `\GPU Process Memory(*)\Shared Usage`
	vendorNV   = 0x10DE
	vendorAMD  = 0x1002
	vendorAMD2 = 0x1022
	vendorIntl = 0x8086
)

var vendorNames = map[uint32]string{vendorNV: "NVIDIA", vendorAMD: "AMD", vendorAMD2: "AMD", vendorIntl: "Intel",
	0x5143: "Qualcomm", 0x106B: "Apple", 0x15AD: "VMware", 0x80EE: "VirtualBox", 0x1AE0: "Google", 0x1AF4: "Red Hat"}

// WindowsGPU reports every hardware adapter through the Windows GPU counters.
type WindowsGPU struct {
	mu       sync.Mutex
	pdh      *pdhQuery
	adapters []Adapter // the ones this source lists as devices
	all      []Adapter // every hardware adapter (for per-process memory rules)
	last     sample
	lastAt   time.Time
}

type sample struct {
	engines map[string]map[string]float64 // luid -> "eng_N engtype" -> util (summed over processes)
	procs   map[int32]ProcGPU
	adapDed map[string]float64
	adapShr map[string]float64
}

func newWindowsGPU(skipNVIDIA bool) (*WindowsGPU, error) {
	ads, err := listAdapters()
	if err != nil {
		return nil, err
	}
	q, err := newPDH(cEngine, cAdapDed, cAdapShr, cProcDed, cProcShr)
	if err != nil {
		return nil, err
	}
	g := &WindowsGPU{pdh: q}
	q.collect()
	seen := g.read()
	g.all, g.adapters = pickAdapters(ads, seen.engines, skipNVIDIA)
	if len(g.adapters) == 0 && !skipNVIDIA {
		return nil, errors.New("no GPU adapters found")
	}
	if len(g.adapters) == 0 && len(g.all) == 0 {
		return nil, errors.New("no GPU adapters found")
	}
	return g, nil
}

// pickAdapters keeps real GPUs: no software renderers or virtual displays, one entry per
// name (DXGI can list a GPU twice, once for a display-only LUID), and no NVIDIA cards
// when NVML reports them.
func pickAdapters(ads []Adapter, engines map[string]map[string]float64, skipNVIDIA bool) (all, listed []Adapter) {
	byName := map[string]int{}
	for _, a := range ads {
		if a.Software {
			continue
		}
		if _, known := vendorNames[a.Vendor]; !known && a.Dedicated == 0 {
			continue // virtual display adapters (remote desktop, streaming) have no memory of their own
		}
		if i, dup := byName[a.Name]; dup {
			if len(engines[a.LUID]) > len(engines[all[i].LUID]) {
				all[i] = a
			}
			continue
		}
		byName[a.Name] = len(all)
		all = append(all, a)
	}
	for _, a := range all {
		if skipNVIDIA && a.Vendor == vendorNV {
			continue
		}
		listed = append(listed, a)
	}
	// integrated first, then discrete, like Task Manager's numbering on most laptops
	sort.SliceStable(listed, func(i, j int) bool { return listed[i].Integrated && !listed[j].Integrated })
	return all, listed
}

// parseEngine splits "pid_1234_luid_0x00000000_0x00013B5F_phys_0_eng_3_engtype_VideoDecode".
func parseEngine(inst string) (pid int32, luid, engine, engtype string, ok bool) {
	i := strings.Index(inst, "pid_")
	j := strings.Index(inst, "_luid_")
	k := strings.Index(inst, "_phys_")
	e := strings.Index(inst, "_eng_")
	t := strings.Index(inst, "_engtype_")
	if i != 0 || j < 0 || k < j || e < k || t < e {
		return 0, "", "", "", false
	}
	n, err := strconv.Atoi(inst[4:j])
	if err != nil {
		return 0, "", "", "", false
	}
	return int32(n), strings.ToLower(inst[j+6 : k]), inst[e+5 : t], strings.ToLower(inst[t+9:]), true
}

// parsePIDLUID splits "pid_1234_luid_0x00000000_0x00013B5F_phys_0".
func parsePIDLUID(inst string) (int32, string, bool) {
	j := strings.Index(inst, "_luid_")
	k := strings.Index(inst, "_phys_")
	if !strings.HasPrefix(inst, "pid_") || j < 0 || k < j {
		return 0, "", false
	}
	n, err := strconv.Atoi(inst[4:j])
	if err != nil {
		return 0, "", false
	}
	return int32(n), strings.ToLower(inst[j+6 : k]), true
}

// adapterLUID turns "luid_0x00000000_0x00013B5F_phys_0" into "0x00000000_0x00013b5f".
func adapterLUID(inst string) string {
	inst = strings.TrimPrefix(strings.ToLower(inst), "luid_")
	if k := strings.Index(inst, "_phys_"); k >= 0 {
		inst = inst[:k]
	}
	return inst
}

// read collects the counters once and aggregates them.
func (g *WindowsGPU) read() sample {
	s := sample{engines: map[string]map[string]float64{}, procs: map[int32]ProcGPU{},
		adapDed: map[string]float64{}, adapShr: map[string]float64{}}
	procMax := map[int32]float64{}
	for inst, v := range g.pdh.values(cEngine) {
		pid, l, eng, typ, ok := parseEngine(inst)
		if !ok {
			continue
		}
		key := eng + " " + typ
		if s.engines[l] == nil {
			s.engines[l] = map[string]float64{}
		}
		s.engines[l][key] += v
		if cur, seen := procMax[pid]; !seen || v > cur {
			procMax[pid] = v
		}
	}
	integrated := map[string]bool{}
	for _, a := range g.all {
		integrated[a.LUID] = a.Integrated
	}
	mem := map[int32]float64{}
	// a process's GPU memory: dedicated memory on discrete cards, shared memory on integrated GPUs
	for inst, v := range g.pdh.values(cProcDed) {
		if pid, l, ok := parsePIDLUID(inst); ok && !integrated[l] {
			mem[pid] += v
		}
	}
	for inst, v := range g.pdh.values(cProcShr) {
		if pid, l, ok := parsePIDLUID(inst); ok && integrated[l] {
			mem[pid] += v
		}
	}
	for pid, u := range procMax {
		u := math.Min(100, math.Round(u*10)/10)
		s.procs[pid] = ProcGPU{Util: &u, Mem: int64(mem[pid])}
	}
	for pid, m := range mem {
		if _, ok := s.procs[pid]; !ok && m > 0 {
			s.procs[pid] = ProcGPU{Mem: int64(m)}
		}
	}
	for inst, v := range g.pdh.values(cAdapDed) {
		s.adapDed[adapterLUID(inst)] += v
	}
	for inst, v := range g.pdh.values(cAdapShr) {
		s.adapShr[adapterLUID(inst)] += v
	}
	return s
}

func (g *WindowsGPU) Info() map[string]any {
	return map[string]any{"available": true, "backend": "windows", "reason": ""}
}

// fresh collects the counters at most once per tick: PerProcess and Devices share one reading.
func (g *WindowsGPU) fresh() {
	if time.Since(g.lastAt) < 300*time.Millisecond && g.last.procs != nil {
		return
	}
	g.pdh.collect()
	g.last = g.read()
	g.lastAt = time.Now()
}

// engineSummary turns per-engine busy % into the GPU's figures: the busiest engine
// (what Task Manager shows), and the busiest video encode / decode engines.
func engineSummary(eng map[string]float64) (util float64, enc, dec *float64) {
	for key, v := range eng {
		v = math.Round(math.Min(100, v))
		util = math.Max(util, v)
		typ := key[strings.Index(key, " ")+1:]
		switch {
		case strings.Contains(typ, "encode"):
			if enc == nil || v > *enc {
				enc = &v
			}
		case strings.Contains(typ, "decode"):
			if dec == nil || v > *dec {
				dec = &v
			}
		}
	}
	return util, enc, dec
}

// engineFigures returns the counters' figures for the adapter with this name.
func (g *WindowsGPU) engineFigures(name string) (util float64, enc, dec *float64, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fresh()
	for _, a := range g.all {
		if a.Name == name {
			util, enc, dec = engineSummary(g.last.engines[a.LUID])
			return util, enc, dec, true
		}
	}
	return 0, nil, nil, false
}

func (g *WindowsGPU) Devices() []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fresh()
	out := make([]map[string]any, 0, len(g.adapters))
	for i, a := range g.adapters {
		eng := g.last.engines[a.LUID]
		d := map[string]any{"index": i, "name": a.Name, "vendor": vendorNames[a.Vendor], "integrated": a.Integrated,
			"source": "windows", "util": nil, "mem_util": nil, "mem_used": nil, "mem_total": nil, "temp": nil,
			"power": nil, "power_limit": nil, "clock": nil, "fan": nil, "enc": nil, "dec": nil, "asleep": len(eng) == 0}
		util, enc, dec := engineSummary(eng)
		d["util"] = util
		if enc != nil {
			d["enc"] = *enc
		}
		if dec != nil {
			d["dec"] = *dec
		}
		if a.Integrated {
			d["mem_used"], d["mem_total"] = uint64(g.last.adapShr[a.LUID]), a.Shared
		} else {
			d["mem_used"], d["mem_total"] = uint64(g.last.adapDed[a.LUID]), a.Dedicated
		}
		out = append(out, d)
	}
	return out
}

func (g *WindowsGPU) PerProcess() map[int32]ProcGPU {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fresh()
	return g.last.procs
}
