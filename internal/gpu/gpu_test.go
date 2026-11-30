package gpu

import "testing"

func TestNullBackendIsClean(t *testing.T) {
	g := NewNull("")
	info := g.Info()
	if info["available"] != false || info["reason"] == "" {
		t.Fatal(info)
	}
	if len(g.Devices()) != 0 || len(g.PerProcess()) != 0 {
		t.Fatal("null backend reports data")
	}
}

func TestDetectNeverPanics(t *testing.T) {
	g := Detect()
	info := g.Info()
	for _, k := range []string{"available", "backend", "reason"} {
		if _, ok := info[k]; !ok {
			t.Fatal("missing", k)
		}
	}
	devs := g.Devices()
	if info["available"] == true {
		if len(devs) == 0 {
			t.Fatal("available backend without devices")
		}
		for _, d := range devs {
			for _, k := range []string{"index", "name", "util", "mem_util", "mem_used", "mem_total", "temp", "power", "power_limit", "clock", "fan", "enc", "dec"} {
				if _, ok := d[k]; !ok {
					t.Fatal("device missing", k)
				}
			}
		}
		t.Logf("%v: %v", info["backend"], devs)
	}
	_ = g.PerProcess()
	_ = g.PerProcess()
}
