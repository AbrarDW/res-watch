//go:build linux || windows

package gpu

import (
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"
)

const (
	nvmlSuccess          = 0
	nvmlInsufficientSize = 7
	nvmlValueNA          = ^uint64(0)
)

// NVML is the NVIDIA backend.
type NVML struct {
	lib     *dynlib
	handles []uintptr
	lastTS  []uint64
	driver  string
	mu      sync.Mutex
	fns     map[string]uintptr
	procFns [2]procFn // compute, graphics
	utilFn  uintptr
	// NoPerProcess leaves per-process figures to another source (Windows counters).
	NoPerProcess bool
	enc          map[uintptr]*slowValue

	startOnce sync.Once
	cacheMu   sync.Mutex
	devs      []map[string]any
	procs     map[int32]ProcGPU
}

// slowValue caches a reading whose call is slow: nvmlDeviceGetEncoderUtilization takes
// ~300 ms on some laptops (Windows, Optimus), which would stall every tick. Once a call
// is seen to be slow it is repeated only every slowEvery.
type slowValue struct {
	ok   bool
	val  uint32
	at   time.Time
	slow bool
}

const (
	slowCall  = 50 * time.Millisecond
	slowEvery = 10 * time.Second
)

func (g *NVML) encoder(h uintptr) (uint32, bool) {
	if g.enc == nil {
		g.enc = map[uintptr]*slowValue{}
	}
	sv := g.enc[h]
	if sv == nil {
		sv = &slowValue{}
		g.enc[h] = sv
	}
	if sv.slow && time.Since(sv.at) < slowEvery {
		return sv.val, sv.ok
	}
	var u, period uint32
	start := time.Now()
	sv.ok = g.c("nvmlDeviceGetEncoderUtilization", h, uintptr(unsafe.Pointer(&u)), uintptr(unsafe.Pointer(&period))) == nvmlSuccess
	sv.val, sv.at = u, time.Now()
	sv.slow = sv.slow || time.Since(start) > slowCall // once slow, stays rate-limited
	return sv.val, sv.ok
}

type procFn struct {
	fn   uintptr
	size uintptr // size of one nvmlProcessInfo struct for this version
}

func newNVML() (*NVML, error) {
	lib, err := openNVML()
	if err != nil {
		return nil, err
	}
	g := &NVML{lib: lib, fns: map[string]uintptr{}}
	initFn := lib.sym("nvmlInit_v2")
	if initFn == 0 {
		initFn = lib.sym("nvmlInit")
	}
	if initFn == 0 {
		return nil, errors.New("nvmlInit not found")
	}
	if r := lib.call(initFn); r != nvmlSuccess {
		return nil, fmt.Errorf("nvmlInit failed (%d)", r)
	}
	var count uint32
	if r := g.c("nvmlDeviceGetCount_v2", uintptr(unsafe.Pointer(&count))); r != nvmlSuccess || count == 0 {
		return nil, errors.New("NVML found no devices")
	}
	for i := uint32(0); i < count; i++ {
		var h uintptr
		if r := g.c("nvmlDeviceGetHandleByIndex_v2", uintptr(i), uintptr(unsafe.Pointer(&h))); r != nvmlSuccess {
			return nil, fmt.Errorf("nvmlDeviceGetHandleByIndex failed (%d)", r)
		}
		g.handles = append(g.handles, h)
	}
	g.lastTS = make([]uint64, count)
	buf := make([]byte, 96)
	if g.c("nvmlSystemGetDriverVersion", uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))) == nvmlSuccess {
		g.driver = cstr(buf)
	}
	for i, base := range []string{"nvmlDeviceGetComputeRunningProcesses", "nvmlDeviceGetGraphicsRunningProcesses"} {
		for _, v := range []struct {
			suffix string
			size   uintptr
		}{{"_v3", 24}, {"_v2", 24}, {"", 16}} {
			if fn := lib.sym(base + v.suffix); fn != 0 {
				g.procFns[i] = procFn{fn, v.size}
				break
			}
		}
	}
	g.utilFn = lib.sym("nvmlDeviceGetProcessUtilization")
	return g, nil
}

// c calls an NVML function by name; a missing function returns a non-success code.
// traceCall, when set (tests), receives the duration of every NVML call.
var traceCall func(name string, d time.Duration)

func (g *NVML) c(name string, args ...uintptr) uintptr {
	fn, ok := g.fns[name]
	if !ok {
		fn = g.lib.sym(name)
		g.fns[name] = fn
	}
	if fn == 0 {
		return 999
	}
	if traceCall != nil {
		start := time.Now()
		defer func() { traceCall(name, time.Since(start)) }()
	}
	return g.lib.call(fn, args...)
}

func (g *NVML) Info() map[string]any {
	return map[string]any{"available": true, "backend": "nvml", "reason": "", "driver": g.driver}
}

func (g *NVML) u32(name string, h uintptr, extra ...uintptr) *uint32 {
	var v uint32
	args := append([]uintptr{h}, extra...)
	args = append(args, uintptr(unsafe.Pointer(&v)))
	if g.c(name, args...) != nvmlSuccess {
		return nil
	}
	return &v
}

func numOrNil[T uint32 | uint64](v *T) any {
	if v == nil {
		return nil
	}
	return *v
}

// readDevices queries the driver (slow at times; only the poller calls it).
func (g *NVML) readDevices() []map[string]any {
	out := make([]map[string]any, 0, len(g.handles))
	for i, h := range g.handles {
		name := "GPU"
		buf := make([]byte, 96)
		if g.c("nvmlDeviceGetName", h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))) == nvmlSuccess {
			name = cstr(buf)
		}
		var util struct{ GPU, Memory uint32 }
		utilOK := g.c("nvmlDeviceGetUtilizationRates", h, uintptr(unsafe.Pointer(&util))) == nvmlSuccess
		var mem struct{ Total, Free, Used uint64 }
		memOK := g.c("nvmlDeviceGetMemoryInfo", h, uintptr(unsafe.Pointer(&mem))) == nvmlSuccess
		var decU, decP uint32
		encU, encOK := g.encoder(h)
		decOK := g.c("nvmlDeviceGetDecoderUtilization", h, uintptr(unsafe.Pointer(&decU)), uintptr(unsafe.Pointer(&decP))) == nvmlSuccess
		d := map[string]any{
			"index": i, "name": name, "util": nil, "mem_util": nil, "mem_used": nil, "mem_total": nil,
			"vendor": "NVIDIA", "integrated": false, "source": "nvml",
			"temp":  numOrNil(g.u32("nvmlDeviceGetTemperature", h, 0)),
			"power": nil, "power_limit": nil,
			"clock": numOrNil(g.u32("nvmlDeviceGetClockInfo", h, 0)),
			"fan":   numOrNil(g.u32("nvmlDeviceGetFanSpeed", h)),
			"enc":   nil, "dec": nil,
		}
		if utilOK {
			d["util"], d["mem_util"] = util.GPU, util.Memory
		}
		if memOK {
			d["mem_used"], d["mem_total"] = mem.Used, mem.Total
		}
		if p := g.u32("nvmlDeviceGetPowerUsage", h); p != nil {
			d["power"] = float64(*p) / 1000
		}
		if p := g.u32("nvmlDeviceGetEnforcedPowerLimit", h); p != nil {
			d["power_limit"] = float64(*p) / 1000
		}
		if encOK {
			d["enc"] = encU
		}
		if decOK {
			d["dec"] = decU
		}
		out = append(out, d)
	}
	return out
}

// runningProcs returns (pid, usedGpuMemory) pairs from a *RunningProcesses function.
func (g *NVML) runningProcs(f procFn, h uintptr) [][2]uint64 {
	if f.fn == 0 {
		return nil
	}
	var count uint32
	r := g.lib.call(f.fn, h, uintptr(unsafe.Pointer(&count)), 0)
	if r == nvmlSuccess || r != nvmlInsufficientSize {
		return nil
	}
	for try := 0; try < 3; try++ {
		count += 8 // processes may start between the two calls
		buf := make([]byte, uintptr(count)*f.size)
		n := count
		r = g.lib.call(f.fn, h, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0])))
		if r == nvmlInsufficientSize {
			count = n
			continue
		}
		if r != nvmlSuccess {
			return nil
		}
		out := make([][2]uint64, 0, n)
		for i := uint32(0); i < n; i++ {
			base := uintptr(i) * f.size
			pid := *(*uint32)(unsafe.Pointer(&buf[base]))
			used := *(*uint64)(unsafe.Pointer(&buf[base+8]))
			out = append(out, [2]uint64{uint64(pid), used})
		}
		return out
	}
	return nil
}

type utilSample struct {
	PID       uint32
	TimeStamp uint64
	SmUtil    uint32
	MemUtil   uint32
	EncUtil   uint32
	DecUtil   uint32
}

// readPerProcess queries the driver (only the poller calls it).
func (g *NVML) readPerProcess() map[int32]ProcGPU {
	out := map[int32]ProcGPU{}
	if g.NoPerProcess {
		return out
	}
	for i, h := range g.handles {
		for _, f := range g.procFns {
			for _, p := range g.runningProcs(f, h) {
				d := out[int32(p[0])]
				if p[1] != nvmlValueNA && p[1] > 0 {
					d.Mem += int64(p[1])
				}
				out[int32(p[0])] = d
			}
		}
		if g.utilFn == 0 {
			continue
		}
		var count uint32
		r := g.lib.call(g.utilFn, h, 0, uintptr(unsafe.Pointer(&count)), uintptr(g.lastTS[i]))
		if r != nvmlInsufficientSize || count == 0 {
			continue
		}
		samples := make([]utilSample, count)
		if g.lib.call(g.utilFn, h, uintptr(unsafe.Pointer(&samples[0])), uintptr(unsafe.Pointer(&count)), uintptr(g.lastTS[i])) != nvmlSuccess {
			continue
		}
		samples = samples[:count]
		for _, s := range samples {
			if s.TimeStamp > g.lastTS[i] {
				g.lastTS[i] = s.TimeStamp
			}
		}
		for _, s := range samples {
			d := out[int32(s.PID)]
			v := float64(s.SmUtil)
			if d.Util != nil {
				v += *d.Util
			}
			d.Util = &v
			out[int32(s.PID)] = d
		}
	}
	return out
}

// The NVIDIA driver sometimes takes hundreds of milliseconds per call (seen on laptops
// whose GPU changes power state). So NVML is read on its own goroutine about once a
// second, and Devices / PerProcess return the latest reading without waiting.

const nvmlPoll = time.Second

func (g *NVML) poll() {
	g.mu.Lock()
	devs := g.readDevices()
	var procs map[int32]ProcGPU
	if !g.NoPerProcess {
		procs = g.readPerProcess()
	}
	g.mu.Unlock()
	g.cacheMu.Lock()
	g.devs, g.procs = devs, procs
	g.cacheMu.Unlock()
}

func (g *NVML) start() {
	g.startOnce.Do(func() {
		g.poll() // the first reading is synchronous, so there is data right away
		go func() {
			for {
				time.Sleep(nvmlPoll)
				g.poll()
			}
		}()
	})
}

// Devices returns the latest reading (copies: callers renumber them).
func (g *NVML) Devices() []map[string]any {
	g.start()
	g.cacheMu.Lock()
	defer g.cacheMu.Unlock()
	out := make([]map[string]any, len(g.devs))
	for i, d := range g.devs {
		c := make(map[string]any, len(d))
		for k, v := range d {
			c[k] = v
		}
		out[i] = c
	}
	return out
}

// PerProcess returns the latest reading.
func (g *NVML) PerProcess() map[int32]ProcGPU {
	if g.NoPerProcess {
		return map[int32]ProcGPU{}
	}
	g.start()
	g.cacheMu.Lock()
	defer g.cacheMu.Unlock()
	out := make(map[int32]ProcGPU, len(g.procs))
	for k, v := range g.procs {
		out[k] = v
	}
	return out
}
