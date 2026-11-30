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

// Detect returns the first backend that works.
func Detect() Backend {
	var reasons []string
	if g, err := newNVML(); err == nil {
		return g
	} else {
		reasons = append(reasons, "nvml: "+err.Error())
	}
	if g, err := newAMD(); err == nil {
		return g
	} else {
		reasons = append(reasons, "amdsmi: "+err.Error())
	}
	log.Printf("GPU metrics unavailable: %s", strings.Join(reasons, "; "))
	return NewNull("No NVIDIA or AMD GPU driver found. GPU metrics are unavailable on this machine.")
}

func cstr(b []byte) string {
	if i := strings.IndexByte(string(b), 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}
