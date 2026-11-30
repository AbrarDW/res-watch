package monitor

import (
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

// systemState keeps what whole-system sampling needs between ticks.
type systemState struct{}

// prime makes the next per-core CPU reading cover the time since now.
func (systemState) prime() { _, _ = cpu.Percent(0, true) }

func cpuCounts() (int, int) {
	logical, err := cpu.Counts(true)
	if err != nil || logical <= 0 {
		logical = 1
	}
	phys, err := cpu.Counts(false)
	if err != nil || phys <= 0 {
		phys = logical
	}
	return logical, phys
}

func totalMemory() uint64 {
	vm, err := mem.VirtualMemory()
	if err != nil {
		return 0
	}
	return vm.Total
}

func (c *Collector) system(procs map[int32]*Proc) map[string]any {
	perCore, _ := cpu.Percent(0, true)
	for i, v := range perCore {
		perCore[i] = round(v, 1)
	}
	if perCore == nil {
		perCore = []float64{}
	}
	sum := 0.0
	for _, v := range perCore {
		sum += v
	}
	n := len(perCore)
	if n == 0 {
		n = 1
	}
	out := map[string]any{
		"cpu": round(sum/float64(n), 1), "per_core": perCore, "freq": cpuFreq(),
		"cores": c.NCPU, "cores_physical": c.NCPUPhys, "proc_count": len(procs), "gpus": c.GPU.Devices(),
		"ram_used": nil, "ram_total": nil, "ram_pct": nil, "swap_used": nil, "swap_total": nil,
	}
	if vm, err := mem.VirtualMemory(); err == nil {
		out["ram_used"] = vm.Total - vm.Available
		out["ram_total"] = vm.Total
		if vm.Total > 0 {
			out["ram_pct"] = round(float64(vm.Total-vm.Available)/float64(vm.Total)*100, 1)
		}
	}
	if sw, err := mem.SwapMemory(); err == nil {
		out["swap_used"] = sw.Used
		out["swap_total"] = sw.Total
	}
	return out
}
