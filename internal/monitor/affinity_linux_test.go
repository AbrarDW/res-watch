//go:build linux

package monitor

import (
	"os"
	"runtime"
	"strconv"

	"golang.org/x/sys/unix"
)

func lastAllowedCore() (int, bool) {
	var set unix.CPUSet
	if err := unix.SchedGetaffinity(0, &set); err != nil {
		return 0, false
	}
	last := -1
	for i := 0; i < 1024; i++ {
		if set.IsSet(i) {
			last = i
		}
	}
	return last, last >= 0
}

func pinToCore() {
	v := os.Getenv("RESWATCH_TEST_CORE")
	if v == "" {
		return
	}
	core, err := strconv.Atoi(v)
	if err != nil {
		return
	}
	// affinity is per thread on Linux: keep the busy loop on the thread we pin
	runtime.LockOSThread()
	var set unix.CPUSet
	set.Set(core)
	_ = unix.SchedSetaffinity(0, &set)
}
