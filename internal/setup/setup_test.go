package setup

import (
	"bufio"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/AbrarDW/res-watch/internal/config"
)

func init() {
	HasNvidia = func() bool { return false } // generated files must not depend on the test machine
}

type result struct {
	files []string
	cfg   map[string]any
	out   string
	dir   string
}

func runWizard(t *testing.T, dir string, stdin string, flags ...string) (result, error) {
	t.Helper()
	argv := append([]string{"--output-dir", filepath.Join(dir, "out"), "--config-dir", filepath.Join(dir, "cfg"),
		"--home", filepath.Join(dir, "home")}, flags...)
	var out bytes.Buffer
	sio := &IO{In: bufio.NewReader(strings.NewReader(stdin)), Out: &out, Err: &out,
		SetPassword: func(string) error { return nil }, RunCommand: func([]string) error { return nil }}
	err := Main(argv, sio)
	var files []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(files)
	cfg, _ := config.ReadTOML(filepath.Join(dir, "cfg", "config.toml"))
	return result{files, cfg, out.String(), dir}, err
}

// run is the non-interactive (--yes) wizard with answers as flags.
func run(t *testing.T, dir string, answers ...string) result {
	t.Helper()
	r, err := runWizard(t, dir, "", append([]string{"--yes"}, answers...)...)
	if err != nil {
		t.Fatalf("wizard failed: %v\n%s", err, r.out)
	}
	return r
}

func text(t *testing.T, r result, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("files:\n got %v\nwant %v", got, want)
	}
}

func TestLocalManualWritesOnlyConfig(t *testing.T) {
	r := run(t, t.TempDir(), "--where", "local", "--os", "linux", "--start", "manual")
	eq(t, r.files, []string{"cfg/config.toml"})
	if r.cfg["host"] != "127.0.0.1" || r.cfg["port"] != int64(8000) || r.cfg["auth"] != "auto" {
		t.Fatal(r.cfg)
	}
}

func TestLocalAutostart(t *testing.T) {
	for osName, expected := range map[string]string{
		"linux": "home/.config/systemd/user/reswatch.service",
		"macos": "home/Library/LaunchAgents/dev.reswatch.plist",
	} {
		r := run(t, t.TempDir(), "--where", "local", "--os", osName, "--start", "autostart", "--port", "8123")
		eq(t, r.files, []string{"cfg/config.toml", expected})
		body := text(t, r, expected)
		if !strings.Contains(body, "8123") || !strings.Contains(body, "127.0.0.1") || !strings.Contains(body, ExePath()) {
			t.Fatal(body)
		}
		if strings.Contains(body, "-m reswatch") || strings.Contains(body, "python") {
			t.Fatal("still starts Python:", body)
		}
	}
}

func TestLocalAutostartWindowsPrintsTaskOnly(t *testing.T) {
	r := run(t, t.TempDir(), "--where", "local", "--os", "windows", "--start", "autostart")
	eq(t, r.files, []string{"cfg/config.toml"})
	if !strings.Contains(r.out, "schtasks /Create") || !strings.Contains(r.out, "conhost.exe --headless") {
		t.Fatal(r.out)
	}
}

func TestLocalDocker(t *testing.T) {
	r := run(t, t.TempDir(), "--where", "local", "--os", "linux", "--start", "docker")
	eq(t, r.files, []string{"cfg/config.toml", "out/.dockerignore", "out/Dockerfile"})
	if !strings.Contains(r.out, "--pid=host") || !strings.Contains(r.out, "-p 127.0.0.1:8000:8000") {
		t.Fatal(r.out)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "out/deploy")); err == nil {
		t.Fatal("deploy/ must not exist")
	}
	df := text(t, r, "out/Dockerfile")
	if !strings.Contains(df, "go build") || !strings.Contains(df, "healthcheck") {
		t.Fatal(df)
	}
}

func TestVPSSystemdCaddySubpath(t *testing.T) {
	r := run(t, t.TempDir(), "--where", "vps", "--run", "systemd", "--proxy", "caddy", "--domain", "mon.example.com",
		"--https", "docs", "--base-path", "/reswatch", "--auth", "builtin")
	eq(t, r.files, []string{"cfg/config.toml", "out/deploy/Caddyfile", "out/deploy/reswatch.service"})
	svc := text(t, r, "out/deploy/reswatch.service")
	for _, want := range []string{"--base-path /reswatch", "--trusted-proxy", "--auth on", "--host 127.0.0.1", "ExecStart=" + ExePath()} {
		if !strings.Contains(svc, want) {
			t.Fatal(want, svc)
		}
	}
	caddy := text(t, r, "out/deploy/Caddyfile")
	if !strings.Contains(caddy, "mon.example.com {") || !strings.Contains(caddy, "handle /reswatch*") {
		t.Fatal(caddy)
	}
	if r.cfg["auth"] != "on" || r.cfg["trusted_proxy"] != true || r.cfg["base_path"] != "/reswatch" {
		t.Fatal(r.cfg)
	}
}

func TestVPSComposeTraefik(t *testing.T) {
	r := run(t, t.TempDir(), "--where", "vps", "--run", "compose", "--proxy", "traefik", "--domain", "m.example.org",
		"--https", "have", "--auth", "proxy")
	eq(t, r.files, []string{"cfg/config.toml", "out/.dockerignore", "out/Dockerfile", "out/docker-compose.yml"})
	comp := text(t, r, "out/docker-compose.yml")
	for _, want := range []string{"pid: host", "Host(`m.example.org`)", `RESWATCH_AUTH: "off"`, "127.0.0.1:8000:8000"} {
		if !strings.Contains(comp, want) {
			t.Fatal(want, comp)
		}
	}
}

func TestVPSProxiesHaveWebsocketSupport(t *testing.T) {
	for _, c := range []struct{ proxy, file, needle string }{
		{"nginx", "nginx.conf", "proxy_set_header Upgrade $http_upgrade"},
		{"apache", "apache.conf", "upgrade=websocket"},
		{"cloudflare", "cloudflared.yml", "service: http://127.0.0.1:8000"},
	} {
		r := run(t, t.TempDir(), "--where", "vps", "--run", "systemd", "--proxy", c.proxy, "--domain", "x.example.com",
			"--https", "have", "--auth", "builtin")
		found := false
		for _, f := range r.files {
			found = found || f == "out/deploy/"+c.file
		}
		if !found || !strings.Contains(text(t, r, "out/deploy/"+c.file), c.needle) {
			t.Fatal(c.proxy, r.files)
		}
	}
}

func TestVPSTmuxSSHTunnelNeedsNoFiles(t *testing.T) {
	r := run(t, t.TempDir(), "--where", "vps", "--run", "tmux", "--proxy", "none", "--auth", "builtin")
	eq(t, r.files, []string{"cfg/config.toml"})
	if !strings.Contains(r.out, "ssh -N -L 8000:127.0.0.1:8000") || !strings.Contains(r.out, "tmux new") {
		t.Fatal(r.out)
	}
	if r.cfg["trusted_proxy"] != false {
		t.Fatal(r.cfg)
	}
}

func TestBothGeneratesLocalFilesAndServerCommand(t *testing.T) {
	r := run(t, t.TempDir(), "--where", "both", "--run", "compose", "--proxy", "caddy", "--domain", "m.example.com",
		"--https", "have", "--auth", "builtin", "--os", "linux", "--start", "autostart")
	eq(t, r.files, []string{"cfg/config.toml", "home/.config/systemd/user/reswatch.service"})
	if !strings.Contains(r.out, "./setup.sh --where vps") || !strings.Contains(r.out, "--proxy caddy") {
		t.Fatal(r.out)
	}
	if r.cfg["host"] != "127.0.0.1" {
		t.Fatal(r.cfg)
	}
}

func TestRerunUsesPreviousAnswers(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "--where", "local", "--os", "macos", "--start", "manual")
	r := run(t, dir) // no flags: previous answers are the defaults
	if r.cfg["setup_os"] != "macos" || r.cfg["setup_where"] != "local" {
		t.Fatal(r.cfg)
	}
}

func TestYesWithoutRequiredAnswerFails(t *testing.T) {
	_, err := runWizard(t, t.TempDir(), "", "--yes", "--where", "vps", "--run", "systemd", "--proxy", "nginx") // no domain
	var ex *Exit
	if err == nil || !errorsAs(err, &ex) || ex.Code != 1 || !strings.Contains(ex.Msg, "domain is required") {
		t.Fatal(err)
	}
	_, err = runWizard(t, t.TempDir(), "", "--where", "nowhere")
	if !errorsAs(err, &ex) || ex.Code != 2 {
		t.Fatal("invalid choice must exit 2", err)
	}
}

func errorsAs(err error, target **Exit) bool {
	e, ok := err.(*Exit)
	if ok {
		*target = e
	}
	return ok
}

func TestAnswersFile(t *testing.T) {
	dir := t.TempDir()
	af := filepath.Join(dir, "answers.toml")
	if err := os.WriteFile(af, []byte("where = \"vps\"\nrun = \"tmux\"\nproxy = \"none\"\nauth = \"proxy\"\nport = 9001\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := run(t, dir, "--answers", af)
	if r.cfg["setup_where"] != "vps" || r.cfg["port"] != int64(9001) || r.cfg["auth"] != "off" {
		t.Fatal(r.cfg)
	}
}

// ------------------------------------------------------------ progress output

func headers(out string) []string {
	var h []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "Question ") {
			h = append(h, l)
		}
	}
	return h
}

func interactive(t *testing.T, replies []string, flags ...string) string {
	t.Helper()
	r, err := runWizard(t, t.TempDir(), strings.Join(replies, "\n")+"\n", flags...)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	return r.out
}

func TestQuestionCounterLocal(t *testing.T) {
	out := interactive(t, []string{"1", "1", "1"}) // local, linux, manual
	eq(t, headers(out), []string{"Question 1 of 3", "Question 2 of 3", "Question 3 of 3"})
}

func TestQuestionCounterGrowsWithAnswers(t *testing.T) {
	// vps -> systemd -> caddy (adds domain, https, sub-path) -> domain -> https -> base path -> auth via proxy
	out := interactive(t, []string{"2", "1", "2", "mon.example.com", "1", "", "2"})
	eq(t, headers(out), []string{"Question 1 of 3", "Question 2 of 4", "Question 3 of 4", "Question 4 of 7",
		"Question 5 of 7", "Question 6 of 7", "Question 7 of 7"})
}

func TestQuestionCounterBoth(t *testing.T) {
	// both -> tmux -> ssh tunnel -> proxy auth -> linux -> manual
	h := headers(interactive(t, []string{"3", "4", "1", "2", "1", "1"}))
	if h[len(h)-1] != "Question 6 of 6" {
		t.Fatal(h)
	}
}

func TestFlagsAreNotCounted(t *testing.T) {
	out := interactive(t, []string{"4", "1", "2"}, "--where", "vps") // tmux, none, proxy auth
	eq(t, headers(out), []string{"Question 1 of 3", "Question 2 of 3", "Question 3 of 3"})
}

func TestInvalidReplyIsAskedAgain(t *testing.T) {
	out := interactive(t, []string{"9", "local", "", "manual"})
	if !strings.Contains(out, "please type 1-3") {
		t.Fatal(out)
	}
}

func TestNumberedFileLinesAndQuietYesMode(t *testing.T) {
	dir := t.TempDir()
	args := []string{"--where", "vps", "--run", "systemd", "--proxy", "nginx", "--domain", "x.example.com", "--https", "have", "--auth", "builtin"}
	r := run(t, dir, args...)
	if strings.Contains(r.out, "Question") { // --yes: no prompts or counters
		t.Fatal(r.out)
	}
	var lines []string
	for _, l := range strings.Split(r.out, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "[") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "[1/3]") || !strings.HasPrefix(lines[2], "[3/3]") {
		t.Fatal(lines)
	}
	for _, l := range lines {
		if !strings.Contains(l, " wrote ") {
			t.Fatal(l)
		}
	}
	if strings.Contains(r.out, "\x1b") { // no escape codes in CI logs
		t.Fatal("escape codes")
	}
	r = run(t, dir, args...)
	if !strings.Contains(r.out, "[1/3] unchanged") {
		t.Fatal(r.out)
	}
}

func TestChangedFileShowsDiffAndKeepsBackup(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "--where", "local", "--os", "linux", "--start", "autostart", "--port", "8000")
	r, err := runWizard(t, dir, "y\nn\n", "--where", "local", "--os", "linux", "--start", "autostart", "--port", "8001")
	if err != nil {
		t.Fatal(err, r.out)
	}
	if !strings.Contains(r.out, "-ExecStart=") || !strings.Contains(r.out, "+ExecStart=") || !strings.Contains(r.out, "Overwrite") {
		t.Fatal(r.out)
	}
	svc := "home/.config/systemd/user/reswatch.service"
	if !strings.Contains(text(t, r, svc), "8001") || !strings.Contains(text(t, r, svc+".bak"), "8000") {
		t.Fatal("overwrite + .bak")
	}
}

func TestNginxIPv6ListenOnlyWhenAvailable(t *testing.T) {
	for v6, expect := range map[string]bool{"1": true, "0": false} {
		t.Setenv("RESWATCH_IPV6", v6)
		r := run(t, t.TempDir(), "--where", "vps", "--run", "systemd", "--proxy", "nginx", "--domain", "x.example.com", "--https", "have", "--auth", "builtin")
		conf := text(t, r, "out/deploy/nginx.conf")
		active := false
		for _, l := range strings.Split(conf, "\n") {
			active = active || strings.HasPrefix(strings.TrimSpace(l), "listen [::]")
		}
		if active != expect || !strings.Contains(conf, "listen 80;") || !strings.Contains(conf, "listen 443 ssl;") {
			t.Fatal(v6, conf)
		}
	}
}

func TestEveryTemplateRendersWithoutLeftovers(t *testing.T) {
	for _, proxy := range []string{"caddy", "nginx", "apache", "traefik", "cloudflare"} {
		for _, base := range []string{"", "/reswatch"} {
			r := run(t, t.TempDir(), "--where", "vps", "--run", "compose", "--proxy", proxy, "--domain", "x.example.com",
				"--https", "docs", "--auth", "builtin", "--base-path", base)
			for _, f := range r.files {
				if strings.Contains(text(t, r, f), "{{") {
					t.Fatalf("%s/%s: unrendered placeholder in %s", proxy, base, f)
				}
			}
		}
	}
}

func TestUnifiedDiff(t *testing.T) {
	d := unifiedDiff([]string{"a", "b", "c"}, []string{"a", "x", "c"}, "old", "new")
	want := []string{"--- old", "+++ new", "@@ -1,3 +1,3 @@", " a", "-b", "+x", " c"}
	eq(t, d, want)
	if len(unifiedDiff([]string{"same"}, []string{"same"}, "a", "b")) != 0 {
		t.Fatal("no diff expected")
	}
}

func TestShQuote(t *testing.T) {
	for in, want := range map[string]string{"plain": "plain", "": "''", "with space": "'with space'", "it's": `'it'"'"'s'`, "/a/b-c.d": "/a/b-c.d"} {
		if got := shQuote(in); got != want {
			t.Errorf("shQuote(%q) = %q, want %q", in, got, want)
		}
	}
}
