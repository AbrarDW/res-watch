//go:build !linux && !windows

package gpu

import "errors"

func newNVML() (Backend, error) { return nil, errors.New("NVML is not available on this OS") }

func newAMD() (Backend, error) { return nil, errors.New("AMD SMI is only available on Linux") }
