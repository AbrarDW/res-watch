package cli

import (
	"bufio"
	"bytes"
	"strings"
	"testing"

	"github.com/AbrarDW/res-watch/internal/auth"
	"github.com/AbrarDW/res-watch/internal/config"
)

const pw = "correct horse battery"

func load(t *testing.T, cli map[string]any) config.Settings {
	t.Helper()
	s, err := config.Load(cli, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRefusesPublicBindWithoutPassword(t *testing.T) {
	s := load(t, map[string]any{"config_dir": t.TempDir(), "host": "0.0.0.0"})
	_, _, err := CheckStartup(s, map[string]string{})
	if err == nil || !strings.Contains(err.Error(), "set-password") {
		t.Fatal(err)
	}
}

func TestNoAuthAllowsPublicBindWithWarning(t *testing.T) {
	s := load(t, map[string]any{"config_dir": t.TempDir(), "host": "0.0.0.0", "auth": "off"})
	creds, warnings, err := CheckStartup(s, map[string]string{})
	if err != nil || creds != nil || len(warnings) == 0 || !strings.Contains(warnings[0], "OFF") {
		t.Fatal(creds, warnings, err)
	}
}

func TestLocalhostNeedsNoLogin(t *testing.T) {
	s := load(t, map[string]any{"config_dir": t.TempDir()})
	if s.Host != "127.0.0.1" || s.AuthWanted() {
		t.Fatal(s)
	}
	creds, warnings, err := CheckStartup(s, map[string]string{})
	if creds != nil || len(warnings) != 0 || err != nil {
		t.Fatal(creds, warnings, err)
	}
}

func TestPublicBindWithPasswordIsOK(t *testing.T) {
	dir := t.TempDir()
	if _, err := auth.Save(dir, "admin", pw); err != nil {
		t.Fatal(err)
	}
	s := load(t, map[string]any{"config_dir": dir, "host": "0.0.0.0"})
	creds, warnings, err := CheckStartup(s, map[string]string{})
	if err != nil || creds == nil || len(warnings) != 0 || !s.AuthWanted() {
		t.Fatal(creds, warnings, err)
	}
}

func run(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := Main(args, &IO{In: bufio.NewReader(strings.NewReader(stdin)), Out: &out, Err: &errb})
	return code, out.String(), errb.String()
}

func TestSetPasswordAndHashPasswordFromStdin(t *testing.T) {
	dir := t.TempDir()
	code, out, errs := run(t, pw+"\n", "set-password", "--username", "admin", "--password-stdin", "--config-dir", dir)
	if code != 0 || !strings.Contains(out, "Saved login for 'admin'") {
		t.Fatal(code, out, errs)
	}
	c, err := auth.Load(dir, map[string]string{})
	if err != nil || c == nil || !auth.VerifyPassword(pw, c.PasswordHash) {
		t.Fatal(c, err)
	}
	code, _, errs = run(t, "short\n", "set-password", "--password-stdin", "--config-dir", dir)
	if code != 1 || !strings.Contains(errs, "at least 8") {
		t.Fatal(code, errs)
	}
	code, out, errs = run(t, pw+"\n", "hash-password", "--password-stdin")
	if code != 0 || !auth.VerifyPassword(pw, strings.TrimSpace(out)) || !strings.Contains(errs, "RESWATCH_PASSWORD_HASH") {
		t.Fatal(code, out, errs)
	}
}

func TestInteractiveSetPassword(t *testing.T) {
	dir := t.TempDir()
	code, out, errs := run(t, "\n"+pw+"\n"+pw+"\n", "set-password", "--config-dir", dir)
	if code != 0 || !strings.Contains(out, "Username [admin]") {
		t.Fatal(code, out, errs)
	}
	code, _, errs = run(t, "\n"+pw+"\nother password\n", "set-password", "--config-dir", dir)
	if code != 1 || !strings.Contains(errs, "do not match") {
		t.Fatal(code, errs)
	}
}

func TestArgumentErrors(t *testing.T) {
	if code, out, _ := run(t, "", "--version"); code != 0 || !strings.HasPrefix(out, "res-watch ") {
		t.Fatal(code, out)
	}
	if code, out, _ := run(t, "", "--help"); code != 0 || !strings.Contains(out, "set-password") {
		t.Fatal(code, out)
	}
	if code, _, errs := run(t, "", "--auth", "maybe"); code != 2 || !strings.Contains(errs, "invalid choice") {
		t.Fatal(code, errs)
	}
	if code, _, _ := run(t, "", "--bogus"); code != 2 {
		t.Fatal(code)
	}
	if code, _, errs := run(t, "", "--host", "0.0.0.0", "--config-dir", t.TempDir()); code != 1 || !strings.Contains(errs, "refusing to listen") {
		t.Fatal(code, errs)
	}
}

func TestSetupWithClosedStdinExplainsFlags(t *testing.T) {
	code, _, errs := run(t, "", "setup", "--config-dir", t.TempDir(), "--output-dir", t.TempDir())
	if code != 2 || !strings.Contains(errs, "--yes") {
		t.Fatal(code, errs)
	}
}
