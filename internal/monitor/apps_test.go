package monitor

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNormalizeName(t *testing.T) {
	for raw, want := range map[string]string{
		"Google Chrome Helper (Renderer)": "google chrome", "Slack Helper": "slack", "python3.12": "python",
		"python3": "python", "kworker/3:1": "kworker", "Code.exe": "code", "gcc-12.2": "gcc", "nodejs": "node",
		"x264": "x264", "agent (deleted)": "agent", "": "unknown", "pypy3": "python", "/weird": "/weird",
	} {
		if got := NormalizeName(raw); got != want {
			t.Errorf("NormalizeName(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestCgroupApp(t *testing.T) {
	for text, want := range map[string]string{
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-gnome-firefox-4242.scope":                               "firefox",
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/snap.slack.slack-1b2c3d.scope":                              "slack",
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-flatpak-org.mozilla.Thunderbird-99.scope":               "thunderbird",
		`0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-gnome\x2dterminal\x2dserver.slice/vte-spawn-0a1b.scope`: "",
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-gnome-code-777.scope":                                   "",
		"0::/system.slice/docker.service": "",
		"":                                "",
	} {
		if got := CgroupApp(text); got != want {
			t.Errorf("CgroupApp(%q) = %q, want %q", text, got, want)
		}
	}
}

func s(v string) *string { return &v }

func TestTreeFallbackMergesHelpersInSameInstallDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		saved := isWindows
		isWindows = false
		t.Cleanup(func() { isWindows = saved })
	}
	procs := map[int32]*Proc{
		100: {PID: 100, PPID: 1, Name: "chrome", Exe: s("/opt/google/chrome/chrome")},
		101: {PID: 101, PPID: 100, Name: "chrome", Exe: s("/opt/google/chrome/chrome")},
		102: {PID: 102, PPID: 100, Name: "chrome_crashpad", Exe: s("/opt/google/chrome/chrome_crashpad_handler")},
		200: {PID: 200, PPID: 1, Name: "bash", Exe: s("/usr/bin/bash")},
		201: {PID: 201, PPID: 200, Name: "python3", Exe: s("/usr/bin/python3.12")},
		300: {PID: 300, PPID: 1, Name: "x", Kernel: true},
	}
	noCG := func(int32) string { return "" }
	if runtime.GOOS != "windows" { // the dirname rule follows the host's path rules, as in Python
		if k, _ := ResolveApp(102, procs, noCG); k != "chrome" {
			t.Fatal(k)
		}
	}
	if k, _ := ResolveApp(101, procs, noCG); k != "chrome" {
		t.Fatal(k)
	}
	// /usr/bin is generic: python started from bash is not part of "bash"
	if k, _ := ResolveApp(201, procs, noCG); k != "python" {
		t.Fatal(k)
	}
	if k, n := ResolveApp(300, procs, noCG); k != "kernel" || n != "kernel threads" {
		t.Fatal(k, n)
	}
	mac := map[int32]*Proc{1: {PID: 1, Name: "Google Chrome Helper (GPU)",
		Exe: s("/Applications/Google Chrome.app/Contents/Frameworks/x/Helpers/Google Chrome Helper (GPU)")}}
	if k, n := ResolveApp(1, mac, noCG); k != "google chrome" || n != "Google Chrome" {
		t.Fatal(k, n)
	}
	cg := map[int32]*Proc{7: {PID: 7, PPID: 1, Name: "firefox-bin", Exe: s("/usr/lib/firefox/firefox-bin")}}
	if k, _ := ResolveApp(7, cg, func(int32) string { return "0::/app.slice/app-gnome-firefox-4242.scope" }); k != "firefox" {
		t.Fatal(k)
	}
}

func TestResolverCachesPerPID(t *testing.T) {
	var calls []int32
	r := NewAppResolver(func(pid int32) string { calls = append(calls, pid); return "" })
	procs := map[int32]*Proc{5: {PID: 5, PPID: 1, Name: "foo", Exe: s("/opt/foo/foo"), Started: 1}}
	r.Assign(procs, []int32{5})
	r.Assign(procs, []int32{5})
	if len(calls) != 1 || procs[5].App != "foo" {
		t.Fatal(calls, procs[5].App)
	}
}

func TestWindowsDisplayNameIsUsedButKeyUnchanged(t *testing.T) {
	savedW, savedP := isWindows, productName
	isWindows = true
	productName = func(exe string) string {
		if filepath.Base(exe) == "msedge.exe" || len(exe) > 10 && exe[len(exe)-10:] == "msedge.exe" {
			return "Microsoft Edge"
		}
		return ""
	}
	productMu.Lock()
	productCache = map[string]string{}
	productMu.Unlock()
	t.Cleanup(func() {
		isWindows, productName = savedW, savedP
		productMu.Lock()
		productCache = map[string]string{}
		productMu.Unlock()
	})
	procs := map[int32]*Proc{
		10: {PID: 10, PPID: 1, Name: "msedge.exe", Exe: s(`C:\Program Files\Microsoft\Edge\msedge.exe`)},
		11: {PID: 11, PPID: 10, Name: "msedge.exe", Exe: s(`C:\Program Files\Microsoft\Edge\msedge.exe`)},
		20: {PID: 20, PPID: 1, Name: "tool.exe", Exe: s(`C:\tools\tool.exe`)},
	}
	noCG := func(int32) string { return "" }
	if k, n := ResolveApp(11, procs, noCG); k != "msedge" || n != "Microsoft Edge" {
		t.Fatal(k, n)
	}
	if k, n := ResolveApp(20, procs, noCG); k != "tool" || n != "tool" { // no version info: exe name
		t.Fatal(k, n)
	}
}

func TestWindowsProductName(t *testing.T) {
	if runtime.GOOS != "windows" {
		if windowsProductName("/bin/sh") != "" {
			t.Fatal("must be empty off Windows")
		}
		return
	}
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	name := windowsProductName(filepath.Join(root, "System32", "notepad.exe"))
	if name == "" || !containsFold(name, "notepad") {
		t.Fatal(name)
	}
	if windowsProductName(`C:\does\not\exist.exe`) != "" {
		t.Fatal("missing file")
	}
}

func containsFold(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if equalFold(s[i:i+len(sub)], sub) {
				return true
			}
		}
		return false
	})()
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 32
		}
		if 'A' <= y && y <= 'Z' {
			y += 32
		}
		if x != y {
			return false
		}
	}
	return true
}

func TestBaseKeySplitsBothSeparators(t *testing.T) {
	if BaseKey(s(`C:\Program Files\App\Thing.exe`), "") != "thing" || BaseKey(s("/usr/bin/python3.12"), "") != "python" ||
		BaseKey(nil, "nodejs") != "node" {
		t.Fatal("BaseKey")
	}
}
