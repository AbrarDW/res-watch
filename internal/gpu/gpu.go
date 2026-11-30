// Package gpu reads GPU metrics: NVIDIA (NVML) -> AMD (amdsmi, best effort) -> none.
//
// Every backend exposes:
//
//	Info()        -> {"available", "backend", "reason"}
//	Devices()     -> [{index, name, util, mem_util, mem_used, mem_total, temp, power, power_limit, clock, fan, enc, dec}]
//	PerProcess()  -> {pid: {Util, Mem}}
//
// Values a driver does not report are null. Nothing here panics or returns errors.
// The vendor libraries are loaded at run time, so the binary needs no GPU libraries to start.
package gpu

import (
	"log"
	"strings"
)

// ProcGPU is one process's GPU use.
type ProcGPU struct {
	Util *float64
	Mem  int64
}

// Backend is a GPU metrics source.
type Backend interface {
	Info() map[string]any
	Devices() []map[string]any
	PerProcess() map[int32]ProcGPU
}

// Null is the backend when no GPU driver is found.
type Null struct{ Reason string }

func NewNull(reason string) *Null {
	if reason == "" {
		reason = "No supported GPU driver found (NVIDIA NVML or AMD SMI)."
	}
	return &Null{Reason: reason}
}

func (n *Null) Info() map[string]any {
	return map[string]any{"available": false, "backend": "none", "reason": n.Reason}
}
func (n *Null) Devices() []map[string]any     { return []map[string]any{} }
func (n *Null) PerProcess() map[int32]ProcGPU { return map[int32]ProcGPU{} }

// Detect combines every GPU source that works on this machine (see platformBackends):
// vendor libraries for discrete cards, plus the OS's own counters for the rest,
// including integrated GPUs.
func Detect() Backend {
	parts, reasons := platformBackends()
	if len(parts) == 0 {
		log.Printf("GPU metrics unavailable: %s", strings.Join(reasons, "; "))
		return NewNull("No GPU found. GPU metrics are unavailable on this machine.")
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return &Multi{Parts: parts}
}

// Multi merges several backends: devices are listed in order and renumbered,
// per-process figures from different backends are added up.
type Multi struct{ Parts []Backend }

func (m *Multi) Info() map[string]any {
	var names []string
	info := map[string]any{"available": true, "reason": ""}
	for _, p := range m.Parts {
		i := p.Info()
		names = append(names, i["backend"].(string))
		if d, ok := i["driver"]; ok && info["driver"] == nil {
			info["driver"] = d
		}
	}
	info["backend"] = strings.Join(names, " + ")
	return info
}

func (m *Multi) Devices() []map[string]any {
	out := []map[string]any{}
	for _, p := range m.Parts {
		for _, d := range p.Devices() {
			d["index"] = len(out)
			out = append(out, d)
		}
	}
	return out
}

func (m *Multi) PerProcess() map[int32]ProcGPU {
	out := map[int32]ProcGPU{}
	for _, p := range m.Parts {
		for pid, g := range p.PerProcess() {
			cur, ok := out[pid]
			if !ok {
				out[pid] = g
				continue
			}
			cur.Mem += g.Mem
			if g.Util != nil {
				v := *g.Util
				if cur.Util != nil {
					v += *cur.Util
				}
				cur.Util = &v
			}
			out[pid] = cur
		}
	}
	return out
}

// isIntegrated: integrated GPUs reserve little or no memory of their own.
func isIntegrated(dedicated uint64) bool { return dedicated < 512<<20 }

func cstr(b []byte) string {
	if i := strings.IndexByte(string(b), 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}
