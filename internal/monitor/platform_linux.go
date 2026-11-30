//go:build linux

package monitor

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func platformName() string {
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		return "Linux"
	}
	return "Linux " + unix.ByteSliceToString(u.Release[:])
}

// cpuFreq is the average current frequency in MHz, as psutil.cpu_freq() reports it.
func cpuFreq() any {
	files, _ := filepath.Glob("/sys/devices/system/cpu/cpu[0-9]*/cpufreq/scaling_cur_freq")
	sum, n := 0.0, 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64); err == nil {
			sum += v / 1000
			n++
		}
	}
	if n == 0 { // no cpufreq driver (VMs): /proc/cpuinfo
		b, err := os.ReadFile("/proc/cpuinfo")
		if err != nil {
			return nil
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.ToLower(line), "cpu mhz") {
				if _, v, ok := strings.Cut(line, ":"); ok {
					if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
						sum += f
						n++
					}
				}
			}
		}
	}
	if n == 0 {
		return nil
	}
	return int(round(sum/float64(n), 0))
}
