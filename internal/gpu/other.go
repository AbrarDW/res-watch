//go:build !linux && !windows && !darwin

package gpu

// No GPU source on other systems (FreeBSD, ...).
func platformBackends() ([]Backend, []string) {
	return nil, []string{"no GPU support on this operating system"}
}
