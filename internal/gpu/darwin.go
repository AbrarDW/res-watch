//go:build darwin

package gpu

// macOS GPUs through IOKit's accelerator statistics (Apple silicon, Intel and AMD).
// macOS has no public per-process GPU figure, so PerProcess is empty (as in Activity
// Monitor's default columns).

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
)

func platformBackends() ([]Backend, []string) {
	g, err := newIORegGPU()
	if err != nil {
		return nil, []string{"ioreg: " + err.Error()}
	}
	return []Backend{g}, nil
}

// IORegGPU reads `ioreg` at most once per tick.
type IORegGPU struct {
	mu     sync.Mutex
	names  []string // from system_profiler, in the order the accelerators are listed
	last   []map[string]any
	lastAt time.Time
}

func runIOReg() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-r", "-d", "1", "-w", "0", "-c", "IOAccelerator").Output()
	return string(out), err
}

// gpuNames asks system_profiler once for the marketing names ("Intel UHD Graphics 630").
func gpuNames() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/system_profiler", "-json", "SPDisplaysDataType").Output()
	if err != nil {
		return nil
	}
	var data struct {
		SPDisplaysDataType []struct {
			Model string `json:"sppci_model"`
		} `json:"SPDisplaysDataType"`
	}
	if json.Unmarshal(out, &data) != nil {
		return nil
	}
	var names []string
	for _, d := range data.SPDisplaysDataType {
		names = append(names, d.Model)
	}
	return names
}

func newIORegGPU() (*IORegGPU, error) {
	text, err := runIOReg()
	if err != nil {
		return nil, err
	}
	if len(parseIOReg(text)) == 0 {
		return nil, errors.New("no IOAccelerator found")
	}
	return &IORegGPU{names: gpuNames()}, nil
}

func (g *IORegGPU) Info() map[string]any {
	return map[string]any{"available": true, "backend": "ioreg", "reason": ""}
}

func (g *IORegGPU) Devices() []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.last == nil || time.Since(g.lastAt) > 500*time.Millisecond {
		text, err := runIOReg()
		if err == nil {
			var devs []map[string]any
			for i, a := range parseIOReg(text) {
				name := ""
				if i < len(g.names) && !strings.EqualFold(g.names[i], "") {
					name = g.names[i]
				}
				d := accelDevice(a, name)
				d["index"] = i
				devs = append(devs, d)
			}
			g.last, g.lastAt = devs, time.Now()
		}
	}
	out := make([]map[string]any, len(g.last))
	for i, d := range g.last {
		c := make(map[string]any, len(d))
		for k, v := range d {
			c[k] = v
		}
		out[i] = c
	}
	return out
}

func (g *IORegGPU) PerProcess() map[int32]ProcGPU { return map[int32]ProcGPU{} }
