package gpu

import (
	"reflect"
	"testing"
)

const fdinfoI915 = `pos:	0
flags:	02100002
mnt_id:	26
ino:	1043
drm-driver:	i915
drm-client-id:	71
drm-pdev:	0000:00:02.0
drm-total-system0:	12 MiB
drm-shared-system0:	0
drm-active-system0:	0
drm-resident-system0:	12 MiB
drm-purgeable-system0:	0
drm-engine-render:	1234567890 ns
drm-engine-copy:	0 ns
drm-engine-video:	5000000 ns
drm-engine-capacity-video:	2
drm-engine-video-enhance:	0 ns
`

const fdinfoAMD = `drm-driver:	amdgpu
drm-pdev:	0000:03:00.0
drm-client-id:	12
drm-memory-vram:	1024 KiB
drm-memory-gtt:	2048 KiB
drm-engine-gfx:	900000000 ns
drm-engine-compute:	0 ns
drm-engine-dec:	0 ns
drm-engine-enc:	0 ns
`

func TestParseFdinfo(t *testing.T) {
	c, ok := parseFdinfo(fdinfoI915)
	if !ok || c.PDev != "0000:00:02.0" || c.ID != "71" || c.Driver != "i915" {
		t.Fatalf("%+v", c)
	}
	if c.Engines["render"] != 1234567890 || c.Engines["video"] != 5000000 || c.Capacity["video"] != 2 {
		t.Fatalf("engines %+v capacity %+v", c.Engines, c.Capacity)
	}
	if c.Memory != 12<<20 { // resident is preferred over total
		t.Fatal(c.Memory)
	}
	a, ok := parseFdinfo(fdinfoAMD)
	if !ok || a.Engines["gfx"] != 900000000 || a.Memory != 3<<20 { // older amdgpu: vram + gtt
		t.Fatalf("%+v", a)
	}
	if _, ok := parseFdinfo("pos:\t0\nflags:\t02\n"); ok {
		t.Fatal("a non-DRM fd must not parse")
	}
}

func TestSysfsHelpers(t *testing.T) {
	if n, ok := sysfsInt("0x8086\n"); !ok || n != 0x8086 {
		t.Fatal(n)
	}
	if n, ok := unitBytes("3 GiB"); !ok || n != 3<<30 {
		t.Fatal(n)
	}
	if mhz, ok := currentDPM("0: 500Mhz\n1: 800Mhz *\n2: 2000Mhz\n"); !ok || mhz != 800 {
		t.Fatal(mhz)
	}
	if _, ok := currentDPM("0: 500Mhz\n"); ok {
		t.Fatal("no current level")
	}
}

func TestPCIName(t *testing.T) {
	db := "# comment\n1002  Advanced Micro Devices, Inc. [AMD/ATI]\n\t15bf  Phoenix1\n8086  Intel Corporation\n" +
		"\t46a6  Alder Lake-P GT2 [Iris Xe Graphics]\n\t\t1028 0b19  Latitude\n\t9a49  TigerLake-LP GT2 [Iris Xe Graphics]\n"
	if n := pciName(db, "8086", "46a6"); n != "Alder Lake-P GT2 [Iris Xe Graphics]" {
		t.Fatal(n)
	}
	if n := pciName(db, "1002", "15BF"); n != "Phoenix1" {
		t.Fatal(n)
	}
	if n := pciName(db, "8086", "ffff"); n != "" {
		t.Fatal(n)
	}
}

const ioregAppleSilicon = `+-o AGXAcceleratorG14X  <class AGXAcceleratorG14X, id 0x1000007d1, registered, matched, active, busy 0 (0 ms), retain 34>
    {
      "IOClass" = "AGXAcceleratorG14X"
      "gpu-core-count" = 10
      "model" = "Apple M2"
      "PerformanceStatistics" = {"In use system memory (driver)"=0,"Alloc system memory"=1585430528,"Tiler Utilization %"=4,"Renderer Utilization %"=4,"In use system memory"=486473728,"Device Utilization %"=5}
    }
`

const ioregIntelMac = `+-o IntelAccelerator  <class IntelAccelerator, id 0x10000040c, registered, matched, active, busy 0 (0 ms), retain 22>
    {
      "PerformanceStatistics" = {"Device Utilization %"=8,"GPU Activity(%)"=8,"In use system memory"=345022464}
    }
+-o AMDRadeonX5000_AMDNavi14GraphicsAccelerator  <class AMDRadeonX5000_AMDNavi14GraphicsAccelerator, id 0x100000465, registered>
    {
      "PerformanceStatistics" = {"Device Utilization %"=0,"vramUsedBytes"=402653184,"vramFreeBytes"=3892314112}
    }
`

func TestParseIOReg(t *testing.T) {
	a := parseIOReg(ioregAppleSilicon)
	if len(a) != 1 || a[0].Model != "Apple M2" || a[0].Cores != 10 || a[0].Stats["Device Utilization %"] != 5 {
		t.Fatalf("%+v", a)
	}
	d := accelDevice(a[0], "")
	if d["name"] != "Apple M2 (10-core GPU)" || d["integrated"] != true || d["vendor"] != "Apple" || d["util"] != 5.0 ||
		d["mem_used"] != int64(486473728) {
		t.Fatal(d)
	}
	m := parseIOReg(ioregIntelMac)
	if len(m) != 2 {
		t.Fatal(len(m))
	}
	intel, amd := accelDevice(m[0], "Intel UHD Graphics 630"), accelDevice(m[1], "AMD Radeon Pro 5500M")
	if intel["name"] != "Intel UHD Graphics 630" || intel["integrated"] != true || intel["util"] != 8.0 {
		t.Fatal(intel)
	}
	if amd["integrated"] != false || amd["vendor"] != "AMD" || amd["mem_total"] != int64(402653184+3892314112) {
		t.Fatal(amd)
	}
	if len(parseIOReg("")) != 0 {
		t.Fatal("empty listing")
	}
}

type fakeGPU struct {
	name  string
	devs  []map[string]any
	procs map[int32]ProcGPU
}

func (f fakeGPU) Info() map[string]any {
	return map[string]any{"available": true, "backend": f.name, "reason": "", "driver": "1.0"}
}
func (f fakeGPU) Devices() []map[string]any     { return f.devs }
func (f fakeGPU) PerProcess() map[int32]ProcGPU { return f.procs }

func TestMultiMergesSources(t *testing.T) {
	u1, u2 := 10.0, 5.0
	m := &Multi{Parts: []Backend{
		fakeGPU{"nvml", []map[string]any{{"index": 0, "name": "dGPU"}}, map[int32]ProcGPU{7: {Util: &u1, Mem: 100}}},
		fakeGPU{"windows", []map[string]any{{"index": 0, "name": "iGPU"}}, map[int32]ProcGPU{7: {Util: &u2, Mem: 50}, 8: {Mem: 1}}},
	}}
	info := m.Info()
	if info["backend"] != "nvml + windows" || info["available"] != true || info["driver"] != "1.0" {
		t.Fatal(info)
	}
	var names []string
	for i, d := range m.Devices() {
		if d["index"] != i {
			t.Fatal("not renumbered")
		}
		names = append(names, d["name"].(string))
	}
	if !reflect.DeepEqual(names, []string{"dGPU", "iGPU"}) {
		t.Fatal(names)
	}
	pp := m.PerProcess()
	if *pp[7].Util != 15 || pp[7].Mem != 150 || pp[8].Mem != 1 || pp[8].Util != nil {
		t.Fatalf("%+v", pp)
	}
}

func TestIsIntegrated(t *testing.T) {
	if !isIntegrated(128<<20) || isIntegrated(8<<30) {
		t.Fatal("isIntegrated")
	}
}
