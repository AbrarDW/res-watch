package monitor

// Group processes into "apps".
//
// Resolution order for a process (first hit wins):
//  1. kernel threads                     -> "kernel"
//  2. macOS app bundle in the exe path   -> bundle name ("Google Chrome")
//  3. Linux cgroup app scope (systemd / snap / flatpak), except terminal-like
//     launchers whose scope also contains everything typed into them
//  4. process tree: walk up while the parent has the same executable name or
//     lives in the same (non-generic) install directory, then use that
//     ancestor's normalised executable name

import (
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

var genericDirs = map[string]bool{
	"/bin": true, "/sbin": true, "/usr/bin": true, "/usr/sbin": true, "/usr/local/bin": true, "/usr/local/sbin": true,
	"/usr/libexec": true, "/usr/lib": true, "/opt/homebrew/bin": true, "/snap/bin": true,
	`c:\windows\system32`: true, `c:\windows`: true, `c:\windows\syswow64`: true,
}

// launcherScopes host arbitrary user commands; grouping by them would put every
// script run from a terminal under "terminal".
var launcherScopes = map[string]bool{
	"terminal": true, "gnome-terminal": true, "gnome-terminal-server": true, "konsole": true, "kitty": true,
	"alacritty": true, "xterm": true, "tilix": true, "terminator": true, "wezterm": true, "foot": true,
	"ptyxis": true, "console": true, "code": true, "vscodium": true, "tmux": true, "screen": true,
	"vte-spawn": true, "guake": true, "yakuake": true, "xfce4-terminal": true,
}

var (
	reInterp   = regexp.MustCompile(`^(python|pypy|perl|ruby|php|node|nodejs|java|lua|luajit|bash|zsh)[\d.]*m?$`)
	reHelper   = regexp.MustCompile(`(?i)[\s_-]+helper(\s*\(.*\))?$`)
	reVersion  = regexp.MustCompile(`[-_]v?\d+(\.\d+)+$`)
	reHexID    = regexp.MustCompile(`^[0-9a-f-]{16,}$`)
	reDeleted  = regexp.MustCompile(`\s*\(deleted\)$`)
	reExe      = regexp.MustCompile(`(?i)\.exe$`)
	reSDEscape = regexp.MustCompile(`\\x([0-9a-fA-F]{2})`)
	reScopeID  = regexp.MustCompile(`-(\d+|[0-9a-f]{32}|[0-9a-f-]{36})$`)
	reBundle   = regexp.MustCompile(`/([^/]+)\.app/`)
	reSep      = regexp.MustCompile(`[\\/]`)
)

// NormalizeName turns a process name into an app key: "Google Chrome Helper (Renderer)" -> "google chrome".
func NormalizeName(name string) string {
	n := strings.TrimSpace(name)
	if n == "" {
		return "unknown"
	}
	n = reDeleted.ReplaceAllString(n, "")
	n = strings.TrimPrefix(n, "memfd:")
	n = reExe.ReplaceAllString(n, "")
	if i := strings.Index(n, "/"); i >= 0 { // kworker/3:1 -> kworker
		if n[:i] != "" {
			n = n[:i]
		}
	}
	n = reHelper.ReplaceAllString(n, "")
	n = strings.ToLower(strings.TrimSpace(n))
	if m := reInterp.FindStringSubmatch(n); m != nil {
		switch m[1] {
		case "nodejs":
			return "node"
		case "pypy":
			return "python"
		}
		return m[1]
	}
	n = reVersion.ReplaceAllString(n, "") // gcc-12.2 -> gcc
	if n == "" {
		return "unknown"
	}
	return n
}

func unescapeSystemd(s string) string {
	return reSDEscape.ReplaceAllStringFunc(s, func(m string) string {
		v, _ := strconv.ParseUint(m[2:], 16, 8)
		return string(rune(v))
	})
}

var desktopPrefixes = []string{"gnome-", "kde-", "flatpak-", "xfce-", "mate-", "cinnamon-", "lxqt-"}

// CgroupApp returns the app name from /proc/<pid>/cgroup content, or "".
func CgroupApp(text string) string {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		p := parts[len(parts)-1]
		var comps []string
		for _, c := range strings.Split(p, "/") {
			if c != "" {
				comps = append(comps, c)
			}
		}
		for i := len(comps) - 1; i >= 0; i-- {
			comp := unescapeSystemd(comps[i])
			name := ""
			if strings.HasPrefix(comp, "snap.") {
				ps := strings.Split(comp, ".")
				if len(ps) > 2 {
					name = ps[1]
				}
			} else if strings.HasPrefix(comp, "app-") && (strings.HasSuffix(comp, ".scope") || strings.HasSuffix(comp, ".service")) {
				rest := comp[4:]
				rest = rest[:strings.LastIndex(rest, ".")]
				if j := strings.Index(rest, "@"); j >= 0 {
					rest = rest[:j]
				}
				for _, pre := range desktopPrefixes {
					if strings.HasPrefix(rest, pre) {
						rest = rest[len(pre):]
						break
					}
				}
				rest = reScopeID.ReplaceAllString(rest, "")
				if strings.Count(rest, ".") >= 2 { // reverse-DNS id
					rest = rest[strings.LastIndex(rest, ".")+1:]
				}
				name = rest
			}
			if name != "" {
				name = NormalizeName(name)
				if launcherScopes[name] || strings.HasPrefix(name, "vte-spawn") || reHexID.MatchString(name) {
					return ""
				}
				return name
			}
			if strings.HasSuffix(comp, ".scope") {
				return "" // innermost scope is not an app scope -> no answer
			}
		}
	}
	return ""
}

// BundleApp returns the macOS .app bundle name in an exe path, or "".
func BundleApp(exe *string) string {
	if exe == nil {
		return ""
	}
	if m := reBundle.FindStringSubmatch(*exe); m != nil {
		return m[1]
	}
	return ""
}

func readCgroup(pid int32) string {
	if runtime.GOOS != "linux" {
		return ""
	}
	b, err := os.ReadFile("/proc/" + itoa(int(pid)) + "/cgroup")
	if err != nil {
		return ""
	}
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

// dirname splits on both separators, like os.path.dirname on the platform the path comes from.
func dirname(exe string) string {
	i := strings.LastIndexAny(exe, `/\`)
	if runtime.GOOS != "windows" {
		i = strings.LastIndex(exe, "/")
	}
	if i < 0 {
		return ""
	}
	d := exe[:i]
	if d == "" {
		return exe[:i+1]
	}
	return d
}

func exeDir(exe *string) *string {
	if exe == nil || *exe == "" {
		return nil
	}
	d := dirname(*exe)
	if genericDirs[strings.TrimRight(strings.ToLower(d), `/\`)] {
		return nil
	}
	return &d
}

// BaseKey is the normalised executable name; both separators are split so Windows paths work anywhere.
func BaseKey(exe *string, name string) string {
	if exe != nil && *exe != "" {
		parts := reSep.Split(*exe, -1)
		return NormalizeName(parts[len(parts)-1])
	}
	return NormalizeName(name)
}

// isWindows and productName are variables so tests can fake Windows behaviour.
var (
	isWindows   = runtime.GOOS == "windows"
	productName = windowsProductName
)

var (
	productMu    sync.Mutex
	productCache = map[string]string{}
)

func cachedProductName(exe *string) string {
	if exe == nil || *exe == "" {
		return ""
	}
	productMu.Lock()
	defer productMu.Unlock()
	if v, ok := productCache[*exe]; ok {
		return v
	}
	v := productName(*exe)
	if len(productCache) > 1024 {
		productCache = map[string]string{}
	}
	productCache[*exe] = v
	return v
}

// ResolveApp returns (app key, display name) for pid, using procs for parent lookups.
func ResolveApp(pid int32, procs map[int32]*Proc, cgroupReader func(int32) string) (string, string) {
	p := procs[pid]
	if p.Kernel {
		return "kernel", "kernel threads"
	}
	if b := BundleApp(p.Exe); b != "" {
		return NormalizeName(b), b
	}
	if cg := CgroupApp(cgroupReader(pid)); cg != "" {
		return cg, cg
	}
	cur, seen := p, map[int32]bool{pid: true}
	for {
		parent := procs[cur.PPID]
		if parent == nil || seen[parent.PID] || parent.PID <= 1 || parent.Kernel {
			break
		}
		sameName := BaseKey(parent.Exe, parent.Name) == BaseKey(cur.Exe, cur.Name)
		d := exeDir(cur.Exe)
		pd := exeDir(parent.Exe)
		sameDir := d != nil && pd != nil && *d == *pd
		if !(sameName || sameDir) {
			break
		}
		seen[parent.PID] = true
		cur = parent
	}
	k := BaseKey(cur.Exe, cur.Name)
	if isWindows { // show the product name; the key stays the executable so grouping is unchanged
		if n := cachedProductName(cur.Exe); n != "" {
			return k, n
		}
	}
	return k, k
}

type appKey struct {
	pid     int32
	started float64
}

// AppResolver caches the app of each process, keyed by (pid, create time).
type AppResolver struct {
	cache map[appKey][2]string
	cg    func(int32) string
}

func NewAppResolver(cgroupReader func(int32) string) *AppResolver {
	return &AppResolver{cache: map[appKey][2]string{}, cg: cgroupReader}
}

// Assign sets App and AppName on every process.
func (r *AppResolver) Assign(procs map[int32]*Proc, order []int32) {
	live := map[appKey]bool{}
	for _, pid := range order {
		p := procs[pid]
		k := appKey{pid, p.Started}
		live[k] = true
		v, ok := r.cache[k]
		if !ok {
			a, n := ResolveApp(pid, procs, r.cg)
			v = [2]string{a, n}
			r.cache[k] = v
		}
		p.App, p.AppName = v[0], v[1]
	}
	for k := range r.cache {
		if !live[k] {
			delete(r.cache, k)
		}
	}
}
