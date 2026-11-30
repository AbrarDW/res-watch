//go:build windows

package gpu

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// dynlib is a DLL loaded at run time.
type dynlib struct{ dll *syscall.DLL }

func (l *dynlib) sym(name string) uintptr {
	p, err := l.dll.FindProc(name)
	if err != nil {
		return 0
	}
	return p.Addr()
}

func (l *dynlib) call(fn uintptr, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(fn, args...)
	return uintptr(uint32(r)) // NVML returns a 32-bit enum
}

// openNVML looks where pynvml looks: System32, then the NVSMI folder.
func openNVML() (*dynlib, error) {
	var tried []string
	cands := []string{filepath.Join(os.Getenv("WINDIR"), "System32", "nvml.dll")}
	if pf := os.Getenv("ProgramFiles"); pf != "" {
		cands = append(cands, filepath.Join(pf, "NVIDIA Corporation", "NVSMI", "nvml.dll"))
	}
	for _, c := range cands {
		dll, err := syscall.LoadDLL(c)
		if err == nil {
			return &dynlib{dll}, nil
		}
		tried = append(tried, c)
	}
	return nil, errors.New("nvml.dll not found (no NVIDIA driver)")
}

func newAMD() (Backend, error) { return nil, errors.New("AMD SMI is only available on Linux") }
