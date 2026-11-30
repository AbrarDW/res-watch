package gpu

// Linux DRM parsing, kept OS-independent so it is tested everywhere:
//   - /proc/<pid>/fdinfo/<fd> of an open /dev/dri node (the kernel's DRM client usage
//     format, Documentation/gpu/drm-usage-stats.rst): engine busy time and memory per client
//   - sysfs value files

import (
	"bufio"
	"strconv"
	"strings"
)

// drmClient is one DRM client (an open GPU context) read from fdinfo.
type drmClient struct {
	PDev     string            // PCI address, e.g. "0000:00:02.0"
	ID       string            // drm-client-id (unique per device)
	Engines  map[string]uint64 // engine name -> busy nanoseconds since the client started
	Capacity map[string]int    // engine name -> number of engines of that class (default 1)
	Memory   int64             // bytes resident (or total, when the driver reports no resident figure)
	Driver   string
}

// unitBytes converts "123 KiB" style values.
func unitBytes(v string) (int64, bool) {
	f := strings.Fields(v)
	if len(f) == 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return 0, false
	}
	if len(f) > 1 {
		switch f[1] {
		case "KiB":
			n <<= 10
		case "MiB":
			n <<= 20
		case "GiB":
			n <<= 30
		}
	}
	return n, true
}

// parseFdinfo reads one fdinfo file; ok is false when it is not a DRM client.
func parseFdinfo(text string) (drmClient, bool) {
	c := drmClient{Engines: map[string]uint64{}, Capacity: map[string]int{}}
	var resident, total int64
	var hasResident bool
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch {
		case k == "drm-driver":
			c.Driver = v
		case k == "drm-pdev":
			c.PDev = v
		case k == "drm-client-id":
			c.ID = v
		case strings.HasPrefix(k, "drm-engine-capacity-"):
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				c.Capacity[strings.TrimPrefix(k, "drm-engine-capacity-")] = n
			}
		case strings.HasPrefix(k, "drm-engine-"):
			f := strings.Fields(v)
			if len(f) > 0 {
				if n, err := strconv.ParseUint(f[0], 10, 64); err == nil {
					c.Engines[strings.TrimPrefix(k, "drm-engine-")] = n
				}
			}
		case strings.HasPrefix(k, "drm-resident-"):
			if n, ok := unitBytes(v); ok {
				resident += n
				hasResident = true
			}
		case strings.HasPrefix(k, "drm-total-"):
			if n, ok := unitBytes(v); ok {
				total += n
			}
		case k == "drm-memory-vram" || k == "drm-memory-gtt": // older amdgpu
			if n, ok := unitBytes(v); ok {
				total += n
			}
		}
	}
	if c.ID == "" || c.PDev == "" {
		return c, false
	}
	c.Memory = total
	if hasResident {
		c.Memory = resident
	}
	return c, true
}

// sysfsInt reads the first integer in a sysfs value.
func sysfsInt(text string) (int64, bool) {
	f := strings.Fields(text)
	if len(f) == 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(f[0], 0, 64)
	return n, err == nil
}

// currentDPM returns the MHz of the line marked '*' in amdgpu's pp_dpm_sclk ("1: 800Mhz *").
func currentDPM(text string) (int64, bool) {
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasSuffix(strings.TrimSpace(line), "*") {
			continue
		}
		_, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "*"))
		rest = strings.TrimSuffix(strings.ToLower(rest), "mhz")
		if n, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

// pciName finds "vendor:device" in a pci.ids database: e.g. "Alder Lake-P GT2 [Iris Xe Graphics]".
func pciName(db, vendor, device string) string {
	vendor, device = strings.ToLower(vendor), strings.ToLower(device)
	inVendor := false
	for _, line := range strings.Split(db, "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		if line[0] != '\t' {
			inVendor = strings.HasPrefix(strings.ToLower(line), vendor+" ")
			continue
		}
		if inVendor && len(line) > 1 && line[1] != '\t' && strings.HasPrefix(strings.ToLower(line[1:]), device+" ") {
			return strings.TrimSpace(line[1+len(device):])
		}
	}
	return ""
}
