//go:build linux

package gpu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeTree builds /sys/class/drm with an Intel iGPU and an AMD APU, and a /proc with one
// GPU client process.
func fakeTree(t *testing.T) (sys, proc string) {
	root := t.TempDir()
	sys, proc = filepath.Join(root, "sys"), filepath.Join(root, "proc")
	devs := filepath.Join(root, "devices")
	intel := filepath.Join(devs, "0000:00:02.0")
	amd := filepath.Join(devs, "0000:05:00.0")
	write(t, filepath.Join(intel, "vendor"), "0x8086\n")
	write(t, filepath.Join(intel, "device"), "0x46a6\n")
	write(t, filepath.Join(sys, "card0", "gt_cur_freq_mhz"), "1300\n")
	write(t, filepath.Join(amd, "vendor"), "0x1002\n")
	write(t, filepath.Join(amd, "device"), "0x15bf\n")
	write(t, filepath.Join(amd, "gpu_busy_percent"), "37\n")
	write(t, filepath.Join(amd, "mem_info_vram_total"), "536870912\n")
	write(t, filepath.Join(amd, "mem_info_vram_used"), "104857600\n")
	write(t, filepath.Join(amd, "mem_info_gtt_total"), "8589934592\n")
	write(t, filepath.Join(amd, "mem_info_gtt_used"), "209715200\n")
	write(t, filepath.Join(amd, "pp_dpm_sclk"), "0: 800Mhz\n1: 1900Mhz *\n")
	write(t, filepath.Join(amd, "hwmon", "hwmon3", "temp1_input"), "45000\n")
	write(t, filepath.Join(amd, "hwmon", "hwmon3", "power1_average"), "12500000\n")
	for card, dev := range map[string]string{"card0": intel, "card1": amd} {
		if err := os.MkdirAll(filepath.Join(sys, card), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dev, filepath.Join(sys, card, "device")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(sys, "card0-HDMI-A-1"), 0o755); err != nil { // a connector, not a GPU
		t.Fatal(err)
	}
	// process 4242 has the Intel GPU open on fd 7 (and an unrelated file on fd 3)
	fd := filepath.Join(proc, "4242", "fd")
	if err := os.MkdirAll(fd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/dri/renderD128", filepath.Join(fd, "7")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/tmp/log.txt", filepath.Join(fd, "3")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(proc, "4242", "fdinfo", "7"), strings.Replace(fdinfoI915, "1234567890 ns", "1000000000 ns", 1))
	return sys, proc
}

func TestDRMSource(t *testing.T) {
	sys, proc := fakeTree(t)
	d, err := newDRM(sys, proc, map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.cards) != 2 || !d.cards[0].integrated || !d.cards[1].integrated {
		t.Fatalf("%+v", d.cards)
	}
	start := time.Now()
	d.last = d.scan(start)
	// half a second later the client has used 250 ms of render time: 50 %
	write(t, filepath.Join(proc, "4242", "fdinfo", "7"), strings.Replace(fdinfoI915, "1234567890 ns", "1250000000 ns", 1))
	d.last, d.lastAt = d.scan(start.Add(500*time.Millisecond)), time.Now()

	pp := d.PerProcess()
	if p, ok := pp[4242]; !ok || p.Util == nil || *p.Util != 50 || p.Mem != 12<<20 {
		t.Fatalf("%+v", pp)
	}
	devs := d.Devices()
	var intel, amd map[string]any
	for _, dev := range devs {
		if dev["vendor"] == "Intel" {
			intel = dev
		} else {
			amd = dev
		}
	}
	if intel["util"] != 50.0 || intel["clock"] != int64(1300) || intel["mem_used"] != int64(12<<20) || intel["integrated"] != true {
		t.Fatal(intel)
	}
	if !strings.HasPrefix(intel["name"].(string), "Intel") {
		t.Fatal(intel["name"])
	}
	if amd["util"] != 37.0 || amd["temp"] != int64(45) || amd["power"] != 12.5 || amd["clock"] != int64(1900) {
		t.Fatal(amd)
	}
	if amd["mem_used"] != int64(104857600+209715200) || amd["mem_total"] != int64(536870912+8589934592) {
		t.Fatal(amd["mem_used"], amd["mem_total"])
	}
}

func TestDRMSkipsVendorsAndSleepingCards(t *testing.T) {
	sys, proc := fakeTree(t)
	d, err := newDRM(sys, proc, map[string]bool{"0x1002": true})
	if err != nil || len(d.cards) != 1 || d.cards[0].vendor != "0x8086" {
		t.Fatal(d, err)
	}
	write(t, filepath.Join(d.cards[0].dir, "power", "runtime_status"), "suspended\n")
	dev := d.Devices()[0]
	if dev["asleep"] != true || dev["clock"] != nil {
		t.Fatal(dev)
	}
}

func TestDRMOnThisMachine(t *testing.T) {
	d, err := newDRM("/sys/class/drm", "/proc", map[string]bool{})
	if err != nil {
		t.Skip("no DRM GPU here:", err)
	}
	d.PerProcess()
	for _, dev := range d.Devices() {
		t.Logf("%v", dev)
	}
}
