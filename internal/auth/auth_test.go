package auth

import (
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
)

const pw = "correct horse battery"

func TestHashRoundtripAndWrongPassword(t *testing.T) {
	h := HashPassword(pw)
	if !strings.HasPrefix(h, "scrypt$") || strings.Contains(h, pw) {
		t.Fatal(h)
	}
	if !VerifyPassword(pw, h) || VerifyPassword("wrong", h) || VerifyPassword(pw, "garbage") {
		t.Fatal("verify")
	}
	if h == HashPassword(pw) {
		t.Fatal("not salted")
	}
}

// Made by the Python version (hashlib.scrypt + its SessionSigner): existing logins must keep working.
const (
	pyHash  = "scrypt$16384$8$1$CGHZgNQyuh_O0rxEeE1scg$XIqCUlpl7F4jSLypd_TeOai3VwJKlCTk1hVuASyLyiQ"
	pyToken = "eyJ1IjogImFkbWluIiwgImV4cCI6IDQ2MDB9._t8S5bF9M_h5dvZtGK0D4swj7QBgvg99gdu6yO8itNU"
)

func TestCompatibleWithPythonHashesAndCookies(t *testing.T) {
	if !VerifyPassword(pw, pyHash) || VerifyPassword("nope", pyHash) {
		t.Fatal("python scrypt hash not accepted")
	}
	s := NewSigner(&Credentials{Username: "admin", PasswordHash: pyHash, SecretKey: "s3cret"}, 1)
	if s.Verify(pyToken, 1010) != "admin" {
		t.Fatal("python session cookie not accepted")
	}
}

func TestSaveCredentialsIsPrivate(t *testing.T) {
	dir := t.TempDir()
	path, err := Save(dir, "admin", pw)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), pw) {
		t.Fatal("password stored")
	}
	var data map[string]any
	if err := json.Unmarshal(b, &data); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"username", "password_hash", "secret_key"} {
		if data[k] == nil {
			t.Fatalf("missing %s", k)
		}
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(path)
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", st.Mode().Perm())
		}
	}
	c, err := Load(dir, map[string]string{})
	if err != nil || c.Username != "admin" || !VerifyPassword(pw, c.PasswordHash) {
		t.Fatal("load", err)
	}
	secret := c.SecretKey
	if _, err := Save(dir, "admin", "another password"); err != nil {
		t.Fatal(err)
	}
	c2, _ := Load(dir, map[string]string{})
	if c2.SecretKey != secret {
		t.Fatal("secret key must be kept")
	}
}

func TestEnvCredentialsWin(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{"RESWATCH_USERNAME": "u", "RESWATCH_PASSWORD_HASH": HashPassword(pw), "RESWATCH_SECRET_KEY": "k"}
	c, err := Load(dir, env)
	if err != nil || c.Source != "environment" {
		t.Fatal(c, err)
	}
	if _, err := Load(dir, map[string]string{"RESWATCH_USERNAME": "u"}); err != ErrPartialEnv {
		t.Fatal("partial env must fail", err)
	}
	if c, err := Load(dir, map[string]string{}); c != nil || err != nil {
		t.Fatal("no credentials", c, err)
	}
}

func TestSessionSigning(t *testing.T) {
	c := &Credentials{Username: "admin", PasswordHash: HashPassword(pw), SecretKey: "secret"}
	s := NewSigner(c, 1)
	tok := s.Issue(1000)
	if s.Verify(tok, 1010) != "admin" {
		t.Fatal("valid")
	}
	if s.Verify(tok, 1000+3601) != "" {
		t.Fatal("expired")
	}
	if s.Verify(tok[:len(tok)-2]+"xx", 1010) != "" {
		t.Fatal("tampered")
	}
	other := NewSigner(&Credentials{Username: "admin", PasswordHash: HashPassword(pw), SecretKey: "secret"}, 1)
	if other.Verify(tok, 1010) != "" {
		t.Fatal("password changed -> logged out")
	}
	if s.Verify("", 1010) != "" || s.Verify("nodot", 1010) != "" {
		t.Fatal("garbage")
	}
}

func TestRateLimiterBackoff(t *testing.T) {
	l := NewLimiter()
	l.Clock = func() float64 { return 0 }
	ip := "1.2.3.4"
	for i := 0; i < 4; i++ {
		l.Failure(ip)
	}
	if l.RetryAfter(ip) != 0 {
		t.Fatal("4 failures are free")
	}
	l.Failure(ip)
	if l.RetryAfter(ip) != 30 {
		t.Fatal(l.RetryAfter(ip))
	}
	l.Failure(ip)
	if l.RetryAfter(ip) != 60 {
		t.Fatal(l.RetryAfter(ip))
	}
	for i := 0; i < 20; i++ {
		l.Failure(ip)
	}
	if l.RetryAfter(ip) != LockCap {
		t.Fatal(l.RetryAfter(ip))
	}
	l.Success(ip)
	if l.RetryAfter(ip) != 0 {
		t.Fatal("reset")
	}
}
