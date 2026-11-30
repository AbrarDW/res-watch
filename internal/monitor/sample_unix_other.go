//go:build !linux && !windows && !darwin

package monitor

type bsdSampler struct{}

func newSampler() sampler { return bsdSampler{} }

func (bsdSampler) sample(c *Collector) []raw { return otherSample(c) }
