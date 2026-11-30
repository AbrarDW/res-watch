//go:build !linux

package monitor

func lastAllowedCore() (int, bool) { return 0, false }

func pinToCore() {}
