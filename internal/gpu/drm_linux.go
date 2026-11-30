//go:build linux

package gpu

// Linux GPUs without a vendor library (Intel and AMD integrated GPUs, AMD cards when
// amd-smi is not installed, and others) through the kernel's DRM interfaces:
//   - /sys/class/drm/cardN/device: AMD busy %, VRAM/GTT, temperature, power and clock;
//     Intel frequency
//   - /proc/<pid>/fdinfo for open /dev/dri nodes: engine busy time and memory of every
//     GPU client, which gives per-process GPU use for any DRM driver (Linux 5.19+).
//     Only processes we may inspect are counted, so without root an Intel GPU's busy %
//     covers your own processes.

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func platformBackends() ([]Backend, []string) {
	var parts []Backend
	var reasons []string
	skip := map[string]bool{}
	if nv, err := newNVML(); err == nil {
		parts = append(parts, nv)
		skip["0x10de"] = true
	} else {
		reasons = append(reasons, "nvml: "+err.Error())
	}
	if amd, err := newAMD(); err == nil {
		parts = append(parts, amd)
		skip["0x1002"] = true
	} else {
		reasons = append(reasons, "amdsmi: "+err.Error())
	}
	if d, err := newDRM("/sys/class/drm", "/proc", skip); err == nil {
		parts = append(parts, d)
	} else {
		reasons = append(reasons, "drm: "+err.Error())
	}
	return parts, reasons
}

type drmCard struct {
	dir        string // /sys/class/drm/cardN/device
	pdev       string
	vendor     string // "0x8086"
	name       string
	driver     string
	integrated bool
}

// DRM is the Linux DRM source.
type DRM struct {
	sys, proc string
	cards     []drmCard
	mu        sync.Mutex
	fds       map[int32]drmFDs
	prev      map[string]engineSample // "pdev|client|engine"
	last      drmSample
	lastAt    time.Time
}

type drmFDs struct {
	fds []string
	at  time.Time
}

type engineSample struct {
	ns uint64
	at time.Time
}

type drmSample struct {
	devEngines map[string]map[string]float64 // pdev -> engine -> busy %
	devMem     map[string]int64              // pdev -> bytes held by visible clients
	procs      map[int32]ProcGPU
}

var reCard = regexp.MustCompile(`^card[0-9]+$`)

var pciDB struct {
	once sync.Once
	text string
}

func pciIDs() string {
	pciDB.once.Do(func() {
		for _, p := range []string{"/usr/share/hwdata/pci.ids", "/usr/share/misc/pci.ids", "/usr/share/pci.ids"} {
			if b, err := os.ReadFile(p); err == nil {
				pciDB.text = string(b)
				return
			}
		}
	})
	return pciDB.text
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func newDRM(sys, proc string, skipVendors map[string]bool) (*DRM, error) {
	ents, err := os.ReadDir(sys)
	if err != nil {
		return nil, err
	}
	d := &DRM{sys: sys, proc: proc, fds: map[int32]drmFDs{}, prev: map[string]engineSample{}}
	seen := map[string]bool{}
	for _, e := range ents {
		if !reCard.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(sys, e.Name(), "device")
		vendor := strings.ToLower(readTrim(filepath.Join(dir, "vendor")))
		if vendor == "" || skipVendors[vendor] {
			continue // platform framebuffers (simpledrm) have no PCI vendor
		}
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			real = dir
		}
		pdev := filepath.Base(real)
		if seen[pdev] {
			continue
		}
		seen[pdev] = true
		device := strings.ToLower(readTrim(filepath.Join(dir, "device")))
		driver := ""
		if l, err := os.Readlink(filepath.Join(dir, "driver")); err == nil {
			driver = filepath.Base(l)
		}
		c := drmCard{dir: dir, pdev: pdev, vendor: vendor, driver: driver}
		c.name = readTrim(filepath.Join(dir, "product_name"))
		if c.name == "" {
			if n := pciName(pciIDs(), strings.TrimPrefix(vendor, "0x"), strings.TrimPrefix(device, "0x")); n != "" {
				c.name = n
			}
		}
		vname := map[string]string{"0x8086": "Intel", "0x1002": "AMD", "0x10de": "NVIDIA"}[vendor]
		if c.name == "" {
			c.name = strings.TrimSpace(vname + " Graphics")
			if vname == "" {
				c.name = "GPU " + strings.TrimPrefix(vendor, "0x") + ":" + strings.TrimPrefix(device, "0x")
			}
		} else if vname != "" && !strings.Contains(strings.ToLower(c.name), strings.ToLower(vname)) {
			c.name = vname + " " + c.name
		}
		switch vendor {
		case "0x8086":
			c.integrated = strings.HasSuffix(pdev, ":00:02.0") // Intel's integrated GPU always sits at 00:02.0
		case "0x1002":
			vram, _ := sysfsInt(readTrim(filepath.Join(dir, "mem_info_vram_total")))
			c.integrated = vram > 0 && vram < 1<<30 // APUs reserve a small carve-out
		}
		d.cards = append(d.cards, c)
	}
	if len(d.cards) == 0 {
		return nil, errors.New("no DRM GPUs found")
	}
	sort.SliceStable(d.cards, func(i, j int) bool { return d.cards[i].integrated && !d.cards[j].integrated })
	return d, nil
}

func (d *DRM) Info() map[string]any {
	return map[string]any{"available": true, "backend": "drm", "reason": ""}
}

// asleep: a runtime-suspended card is not read, so polling does not wake it up.
func (c drmCard) asleep() bool {
	return readTrim(filepath.Join(c.dir, "power", "runtime_status")) == "suspended"
}

func (c drmCard) int(name string) (int64, bool) {
	return sysfsInt(readTrim(filepath.Join(c.dir, name)))
}

func (c drmCard) hwmon(name string) (int64, bool) {
	files, _ := filepath.Glob(filepath.Join(c.dir, "hwmon", "hwmon*", name))
	for _, f := range files {
		if n, ok := sysfsInt(readTrim(f)); ok {
			return n, true
		}
	}
	return 0, false
}

func (d *DRM) fresh() {
	if time.Since(d.lastAt) < 300*time.Millisecond && d.last.procs != nil {
		return
	}
	d.last = d.scan(time.Now())
	d.lastAt = time.Now()
}

// scan reads the fdinfo of every DRM client we can see.
func (d *DRM) scan(now time.Time) drmSample {
	s := drmSample{devEngines: map[string]map[string]float64{}, devMem: map[string]int64{}, procs: map[int32]ProcGPU{}}
	ours := map[string]bool{}
	for _, c := range d.cards {
		ours[c.pdev] = true
	}
	ents, err := os.ReadDir(d.proc)
	if err != nil {
		return s
	}
	live := map[int32]bool{}
	seenClient := map[string]bool{}
	next := map[string]engineSample{}
	clientUtil := map[string]map[string]float64{} // "pdev|id" -> engine -> %
	for _, e := range ents {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		pid := int32(n)
		live[pid] = true
		fd := d.fds[pid]
		if fd.at.IsZero() || now.Sub(fd.at) > 10*time.Second { // which fds are GPU nodes changes rarely
			fd = drmFDs{fds: d.drmFDs(pid), at: now}
			d.fds[pid] = fd
		}
		if len(fd.fds) == 0 {
			continue
		}
		pidEngines := map[string]float64{}
		var pidMem int64
		pidSeen := map[string]bool{}
		for _, f := range fd.fds {
			b, err := os.ReadFile(filepath.Join(d.proc, e.Name(), "fdinfo", f))
			if err != nil {
				continue
			}
			c, ok := parseFdinfo(string(b))
			if !ok || !ours[c.PDev] {
				continue
			}
			ck := c.PDev + "|" + c.ID
			if pidSeen[ck] { // the same client through several fds
				continue
			}
			pidSeen[ck] = true
			util, done := clientUtil[ck]
			if !done {
				util = map[string]float64{}
				for eng, ns := range c.Engines {
					k := ck + "|" + eng
					next[k] = engineSample{ns, now}
					if p, ok := d.prev[k]; ok && ns >= p.ns && now.After(p.at) {
						capa := c.Capacity[eng]
						if capa < 1 {
							capa = 1
						}
						util[eng] = float64(ns-p.ns) / float64(now.Sub(p.at).Nanoseconds()) * 100 / float64(capa)
					}
				}
				clientUtil[ck] = util
			}
			for eng, v := range util {
				pidEngines[eng] += v
			}
			pidMem += c.Memory
			if !seenClient[ck] { // count each client once for the device
				seenClient[ck] = true
				if s.devEngines[c.PDev] == nil {
					s.devEngines[c.PDev] = map[string]float64{}
				}
				for eng, v := range util {
					s.devEngines[c.PDev][eng] += v
				}
				s.devMem[c.PDev] += c.Memory
			}
		}
		if len(pidSeen) > 0 {
			busiest := 0.0
			for _, v := range pidEngines {
				busiest = math.Max(busiest, v)
			}
			u := math.Round(math.Min(100, busiest)*10) / 10
			s.procs[pid] = ProcGPU{Util: &u, Mem: pidMem}
		}
	}
	for pid := range d.fds {
		if !live[pid] {
			delete(d.fds, pid)
		}
	}
	d.prev = next
	return s
}

// drmFDs lists a process's file descriptors that point at /dev/dri nodes.
func (d *DRM) drmFDs(pid int32) []string {
	dir := filepath.Join(d.proc, strconv.Itoa(int(pid)), "fd")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if l, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil && strings.HasPrefix(l, "/dev/dri/") {
			out = append(out, e.Name())
		}
	}
	return out
}

func (d *DRM) Devices() []map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fresh()
	out := make([]map[string]any, 0, len(d.cards))
	for i, c := range d.cards {
		vendor := map[string]string{"0x8086": "Intel", "0x1002": "AMD", "0x10de": "NVIDIA"}[c.vendor]
		m := map[string]any{"index": i, "name": c.name, "vendor": vendor, "integrated": c.integrated, "source": "drm",
			"util": nil, "mem_util": nil, "mem_used": nil, "mem_total": nil, "temp": nil, "power": nil,
			"power_limit": nil, "clock": nil, "fan": nil, "enc": nil, "dec": nil, "asleep": false}
		if c.asleep() {
			m["asleep"], m["util"] = true, 0.0
			out = append(out, m)
			continue
		}
		eng := d.last.devEngines[c.pdev]
		busiest := -1.0
		for name, v := range eng {
			v = math.Min(100, v)
			busiest = math.Max(busiest, v)
			l := strings.ToLower(name)
			switch {
			case strings.Contains(l, "enc"):
				m["enc"] = maxAny(m["enc"], math.Round(v))
			case strings.Contains(l, "dec") || l == "video" || strings.HasPrefix(l, "vcn") || l == "jpeg":
				m["dec"] = maxAny(m["dec"], math.Round(v))
			}
		}
		if v, ok := c.int("gpu_busy_percent"); ok { // amdgpu: the whole GPU, all processes
			m["util"] = float64(v)
		} else if busiest >= 0 {
			m["util"] = math.Round(busiest)
		} else {
			m["util"] = 0.0
		}
		vramT, okT := c.int("mem_info_vram_total")
		vramU, okU := c.int("mem_info_vram_used")
		if okT && okU {
			used, total := vramU, vramT
			if c.integrated { // APUs mostly use GTT (system memory mapped for the GPU)
				if gu, ok := c.int("mem_info_gtt_used"); ok {
					used += gu
				}
				if gt, ok := c.int("mem_info_gtt_total"); ok {
					total += gt
				}
			}
			m["mem_used"], m["mem_total"] = used, total
		} else if mem, ok := d.last.devMem[c.pdev]; ok {
			m["mem_used"] = mem // what the visible clients hold (shared system memory)
		}
		if t, ok := c.hwmon("temp1_input"); ok {
			m["temp"] = t / 1000
		}
		if p, ok := c.hwmon("power1_average"); ok {
			m["power"] = math.Round(float64(p)/1e5) / 10
		} else if p, ok := c.hwmon("power1_input"); ok {
			m["power"] = math.Round(float64(p)/1e5) / 10
		}
		if p, ok := c.hwmon("power1_cap"); ok && p > 0 {
			m["power_limit"] = math.Round(float64(p)/1e5) / 10
		}
		if f, ok := currentDPM(readTrim(filepath.Join(c.dir, "pp_dpm_sclk"))); ok {
			m["clock"] = f
		} else if f, ok := sysfsInt(readTrim(filepath.Join(filepath.Dir(c.dir), "gt_cur_freq_mhz"))); ok {
			m["clock"] = f // i915
		} else if f, ok := c.int(filepath.Join("tile0", "gt0", "freq0", "cur_freq")); ok {
			m["clock"] = f // xe
		}
		if pwm, ok := c.hwmon("pwm1"); ok {
			m["fan"] = int64(math.Round(float64(pwm) / 255 * 100))
		}
		out = append(out, m)
	}
	return out
}

func maxAny(cur any, v float64) any {
	if f, ok := cur.(float64); ok && f > v {
		return f
	}
	return v
}

func (d *DRM) PerProcess() map[int32]ProcGPU {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fresh()
	return d.last.procs
}
