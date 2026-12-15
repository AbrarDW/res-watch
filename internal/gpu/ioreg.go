package gpu

// Parsing for macOS `ioreg -r -d 1 -w 0 -c IOAccelerator` output, kept OS-independent
// so it is tested everywhere. Every GPU driver (Apple silicon's AGX, Intel, AMD)
// registers an IOAccelerator with a "PerformanceStatistics" dictionary.

import (
	"regexp"
	"strconv"
	"strings"
)

// accel is one IOAccelerator entry.
type accel struct {
	Class string
	Model string
	Stats map[string]int64
	Cores int64
}

var (
	reIORegEntry = regexp.MustCompile(`^\+-o (\S+)\s+<class (\S+?),`)
	reIORegPair  = regexp.MustCompile(`"([^"]+)"\s*=\s*(-?\d+)`)
)

// parseIOReg splits the ioreg listing into accelerators.
func parseIOReg(text string) []accel {
	var out []accel
	cur := -1
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		if m := reIORegEntry.FindStringSubmatch(t); m != nil {
			out = append(out, accel{Class: m[2], Stats: map[string]int64{}})
			cur = len(out) - 1
			continue
		}
		if cur < 0 {
			continue
		}
		key, val, ok := strings.Cut(t, " = ")
		if !ok {
			continue
		}
		key = strings.Trim(key, `"`)
		switch key {
		case "PerformanceStatistics":
			for _, p := range reIORegPair.FindAllStringSubmatch(val, -1) {
				if n, err := strconv.ParseInt(p[2], 10, 64); err == nil {
					out[cur].Stats[p[1]] = n
				}
			}
		case "model":
			// "Apple M2 Pro", or data: <"Apple M1">
			out[cur].Model = strings.Trim(strings.Trim(strings.TrimSpace(val), "<>"), `"`)
		case "gpu-core-count":
			if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
				out[cur].Cores = n
			}
		}
	}
	return out
}

// accelDevice turns an accelerator into the device fields the UI shows.
func accelDevice(a accel, fallbackName string) map[string]any {
	class := strings.ToLower(a.Class)
	vendor, integrated := "", false
	switch {
	case strings.HasPrefix(class, "agx") || strings.Contains(class, "apple"):
		vendor, integrated = "Apple", true // Apple silicon: unified memory
	case strings.Contains(class, "intel"):
		vendor, integrated = "Intel", true
	case strings.Contains(class, "amd") || strings.Contains(class, "radeon"):
		vendor = "AMD"
	case strings.Contains(class, "nvidia") || strings.HasPrefix(class, "nv"):
		vendor = "NVIDIA"
	}
	name := a.Model
	if name == "" {
		name = fallbackName
	}
	if name == "" {
		name = strings.TrimSpace(vendor + " GPU")
		if vendor == "" {
			name = a.Class
		}
	}
	if a.Cores > 0 && vendor == "Apple" && !strings.Contains(name, "core") {
		name += " (" + strconv.FormatInt(a.Cores, 10) + "-core GPU)"
	}
	d := map[string]any{"name": name, "vendor": vendor, "integrated": integrated, "source": "ioreg",
		"util": nil, "mem_util": nil, "mem_used": nil, "mem_total": nil, "temp": nil, "power": nil,
		"power_limit": nil, "clock": nil, "fan": nil, "enc": nil, "dec": nil, "asleep": false}
	for _, k := range []string{"Device Utilization %", "GPU Activity(%)", "GPU Core Utilization"} {
		if v, ok := a.Stats[k]; ok {
			if k == "GPU Core Utilization" { // some drivers report it in units of 1/10^7
				v /= 10_000_000
			}
			d["util"] = float64(v)
			break
		}
	}
	if v, ok := a.Stats["In use system memory"]; ok { // Apple silicon / Intel: shared memory in use
		d["mem_used"] = v
	} else if v, ok := a.Stats["vramUsedBytes"]; ok { // AMD
		d["mem_used"] = v
		if free, ok := a.Stats["vramFreeBytes"]; ok {
			d["mem_total"] = v + free
		}
	}
	if v, ok := a.Stats["Renderer Utilization %"]; ok && d["util"] == nil {
		d["util"] = float64(v)
	}
	return d
}
