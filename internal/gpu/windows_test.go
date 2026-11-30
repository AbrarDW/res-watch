//go:build windows

package gpu

import (
	"testing"
)

func TestParseEngineInstances(t *testing.T) {
	pid, l, eng, typ, ok := parseEngine("pid_1234_luid_0x00000000_0x00013B5F_phys_0_eng_3_engtype_VideoDecode")
	if !ok || pid != 1234 || l != "0x00000000_0x00013b5f" || eng != "3" || typ != "videodecode" {
		t.Fatal(pid, l, eng, typ, ok)
	}
	if _, _, _, _, ok := parseEngine("luid_0x0_0x1_phys_0"); ok {
		t.Fatal("adapter instance is not an engine")
	}
	if pid, l, ok := parsePIDLUID("pid_42_luid_0x00000000_0x120FA918_phys_0"); !ok || pid != 42 || l != "0x00000000_0x120fa918" {
		t.Fatal(pid, l, ok)
	}
	if adapterLUID("luid_0x00000000_0x00013B5F_phys_0") != "0x00000000_0x00013b5f" {
		t.Fatal(adapterLUID("luid_0x00000000_0x00013B5F_phys_0"))
	}
	if (luid{Low: 0x13b5f, High: 0}).key() != "0x00000000_0x00013b5f" {
		t.Fatal("luid key")
	}
}

func TestPickAdapters(t *testing.T) {
	intel := Adapter{Name: "Intel(R) UHD Graphics", Vendor: vendorIntl, Dedicated: 128 << 20, LUID: "a", Integrated: true}
	intelDisplayOnly := intel
	intelDisplayOnly.LUID = "b"
	nv := Adapter{Name: "NVIDIA GeForce RTX 4070 Laptop GPU", Vendor: vendorNV, Dedicated: 8 << 30, LUID: "c"}
	basic := Adapter{Name: "Microsoft Basic Render Driver", Vendor: 0x1414, LUID: "d", Software: true}
	virt := Adapter{Name: "Parsec Virtual Display Adapter", Vendor: 0x1234, LUID: "e"}
	engines := map[string]map[string]float64{"a": {"0 3d": 5, "1 videodecode": 2}, "c": {"0 3d": 0}}

	all, listed := pickAdapters([]Adapter{nv, intelDisplayOnly, intel, basic, virt}, engines, true)
	if len(all) != 2 || len(listed) != 1 {
		t.Fatalf("all %+v listed %+v", all, listed)
	}
	if listed[0].LUID != "a" { // the duplicate with engines wins
		t.Fatal(listed[0].LUID)
	}
	_, listed = pickAdapters([]Adapter{nv, intel}, engines, false)
	if len(listed) != 2 || listed[0].Name != intel.Name { // integrated first
		t.Fatalf("%+v", listed)
	}
}

// On a real machine: every adapter listed has a name and the fields the UI reads.
func TestWindowsGPUOnThisMachine(t *testing.T) {
	g, err := newWindowsGPU(false)
	if err != nil {
		t.Skip("no GPU counters here:", err)
	}
	g.PerProcess()
	for _, d := range g.Devices() {
		for _, k := range []string{"index", "name", "vendor", "integrated", "util", "mem_used", "mem_total", "enc", "dec", "asleep"} {
			if _, ok := d[k]; !ok {
				t.Fatalf("device missing %s: %v", k, d)
			}
		}
		if d["name"] == "" || d["name"] == "Microsoft Basic Render Driver" {
			t.Fatal(d)
		}
		t.Logf("%v", d)
	}
}
