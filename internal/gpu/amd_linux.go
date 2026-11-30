//go:build linux

package gpu

// Best-effort AMD support through libamd_smi.so (ROCm 6+). Like the Python version this
// was written from the amdsmi documentation and has not been run on AMD hardware.

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"
)

const (
	amdsmiInitAMDGPUs = 1 << 1
	amdsmiStatusOK    = 0
)

// AMD is the AMD backend.
type AMD struct {
	lib     *dynlib
	handles []uintptr
	mu      sync.Mutex
	fns     map[string]uintptr
}

func newAMD() (Backend, error) {
	lib, err := dlopen("libamd_smi.so", "libamd_smi.so.24", "libamd_smi.so.25", "/opt/rocm/lib/libamd_smi.so")
	if err != nil {
		return nil, errors.New("library libamd_smi.so not found")
	}
	g := &AMD{lib: lib, fns: map[string]uintptr{}}
	if r := g.c("amdsmi_init", amdsmiInitAMDGPUs); r != amdsmiStatusOK {
		return nil, fmt.Errorf("amdsmi_init failed (%d)", r)
	}
	var nsock uint32
	if g.c("amdsmi_get_socket_handles", uintptr(unsafe.Pointer(&nsock)), 0) != amdsmiStatusOK || nsock == 0 {
		return nil, errors.New("amdsmi found no devices")
	}
	socks := make([]uintptr, nsock)
	if g.c("amdsmi_get_socket_handles", uintptr(unsafe.Pointer(&nsock)), uintptr(unsafe.Pointer(&socks[0]))) != amdsmiStatusOK {
		return nil, errors.New("amdsmi_get_socket_handles failed")
	}
	for _, s := range socks[:nsock] {
		var n uint32
		if g.c("amdsmi_get_processor_handles", s, uintptr(unsafe.Pointer(&n)), 0) != amdsmiStatusOK || n == 0 {
			continue
		}
		hs := make([]uintptr, n)
		if g.c("amdsmi_get_processor_handles", s, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&hs[0]))) == amdsmiStatusOK {
			g.handles = append(g.handles, hs[:n]...)
		}
	}
	if len(g.handles) == 0 {
		return nil, errors.New("amdsmi found no devices")
	}
	return g, nil
}

func (g *AMD) c(name string, args ...uintptr) uintptr {
	fn, ok := g.fns[name]
	if !ok {
		fn = g.lib.sym(name)
		g.fns[name] = fn
	}
	if fn == 0 {
		return 999
	}
	return g.lib.call(fn, args...)
}

func (g *AMD) Info() map[string]any {
	return map[string]any{"available": true, "backend": "amdsmi", "reason": ""}
}

func (g *AMD) Devices() []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]map[string]any, 0, len(g.handles))
	const mb = 1024 * 1024
	for i, h := range g.handles {
		d := map[string]any{"index": i, "name": "AMD GPU", "vendor": "AMD", "integrated": false, "source": "amdsmi", "util": nil, "mem_util": nil, "mem_used": nil,
			"mem_total": nil, "temp": nil, "power": nil, "power_limit": nil, "clock": nil, "fan": nil, "enc": nil, "dec": nil}
		var act [16]uint32 // amdsmi_engine_usage_t: gfx, umc, mm, reserved...
		if g.c("amdsmi_get_gpu_activity", h, uintptr(unsafe.Pointer(&act[0]))) == amdsmiStatusOK {
			d["util"], d["mem_util"], d["dec"] = act[0], act[1], act[2]
		}
		var vram [4]uint32 // amdsmi_vram_usage_t: total MB, used MB, reserved
		if g.c("amdsmi_get_gpu_vram_usage", h, uintptr(unsafe.Pointer(&vram[0]))) == amdsmiStatusOK {
			d["mem_total"], d["mem_used"] = uint64(vram[0])*mb, uint64(vram[1])*mb
		}
		asic := make([]byte, 4096) // amdsmi_asic_info_t starts with char market_name[256]
		if g.c("amdsmi_get_gpu_asic_info", h, uintptr(unsafe.Pointer(&asic[0]))) == amdsmiStatusOK {
			if n := cstr(asic[:256]); n != "" {
				d["name"] = n
			}
		}
		out = append(out, d)
	}
	return out
}

// PerProcess reads amdsmi_proc_info_t entries: char name[32]; uint32 pid; uint64 mem; ...
func (g *AMD) PerProcess() map[int32]ProcGPU {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[int32]ProcGPU{}
	const entry = 512 // generous upper bound for one amdsmi_proc_info_t
	for _, h := range g.handles {
		n := uint32(64)
		buf := make([]byte, int(n)*entry)
		if g.c("amdsmi_get_gpu_process_list", h, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0]))) != amdsmiStatusOK {
			continue
		}
		size := g.procInfoSize()
		for i := 0; i < int(n) && (i+1)*size <= len(buf); i++ {
			b := buf[i*size:]
			pid := *(*uint32)(unsafe.Pointer(&b[32]))
			mem := *(*uint64)(unsafe.Pointer(&b[40]))
			d := out[int32(pid)]
			d.Mem += int64(mem)
			out[int32(pid)] = d
		}
	}
	return out
}

// procInfoSize is sizeof(amdsmi_proc_info_t) in ROCm 6.x.
func (g *AMD) procInfoSize() int {
	// name[32] + pid(4) + pad(4) + mem(8) + engine_usage{gfx,enc uint64; reserved[12] uint32}(64)
	// + memory_usage{gtt,cpu,vram uint64; reserved[10] uint32}(64) + container_name[32] + cu_occupancy(4) + reserved[12](48) + pad(4)
	return 32 + 8 + 8 + 64 + 64 + 32 + 4 + 48 + 4
}
