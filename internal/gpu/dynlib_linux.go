//go:build linux

package gpu

import (
	"errors"

	"github.com/ebitengine/purego"
)

// dynlib is a shared library loaded with dlopen (purego: no cgo needed).
type dynlib struct{ h uintptr }

func dlopen(names ...string) (*dynlib, error) {
	var last error
	for _, n := range names {
		h, err := purego.Dlopen(n, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err == nil {
			return &dynlib{h}, nil
		}
		last = err
	}
	if last == nil {
		last = errors.New("not found")
	}
	return nil, last
}

func (l *dynlib) sym(name string) uintptr {
	p, err := purego.Dlsym(l.h, name)
	if err != nil {
		return 0
	}
	return p
}

func (l *dynlib) call(fn uintptr, args ...uintptr) uintptr {
	r, _, _ := purego.SyscallN(fn, args...)
	return uintptr(uint32(r)) // NVML / amdsmi return 32-bit status enums
}

func openNVML() (*dynlib, error) {
	l, err := dlopen("libnvidia-ml.so.1", "libnvidia-ml.so")
	if err != nil {
		return nil, errors.New("libnvidia-ml.so not found (no NVIDIA driver)")
	}
	return l, nil
}
