//go:build !windows

package monitor

// windowsProductName only exists on Windows.
func windowsProductName(string) string { return "" }
