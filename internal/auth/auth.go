// Package auth is the built-in single-admin login.
//
//   - Passwords are stored only as salted scrypt hashes, encoded as one string:
//     scrypt$<n>$<r>$<p>$<salt b64>$<hash b64> (same format as the Python version,
//     so existing auth.json files keep working).
//   - Sessions are HMAC-SHA256 signed cookies: base64(json{u, exp}).signature
//   - Credentials come from env vars (RESWATCH_USERNAME / RESWATCH_PASSWORD_HASH /
//     RESWATCH_SECRET_KEY) or from <config dir>/auth.json (mode 0600).
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/scrypt"
)

const (
	ScryptN, ScryptR, ScryptP = 1 << 14, 8, 1
	Cookie                    = "reswatch_session"
	MaxFails                  = 5
	LockBase, LockCap         = 30.0, 900.0
)

var b64 = base64.URLEncoding.WithPadding(base64.NoPadding)

func enc(b []byte) string { return b64.EncodeToString(b) }

func dec(s string) ([]byte, error) { return b64.DecodeString(strings.TrimRight(s, "=")) }

// TokenURLSafe returns n random bytes, URL-safe base64 encoded (like Python's secrets.token_urlsafe).
func TokenURLSafe(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return enc(b)
}

// HashPassword returns a salted scrypt hash string.
func HashPassword(password string) string {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		panic(err)
	}
	dk, err := scrypt.Key([]byte(password), salt, ScryptN, ScryptR, ScryptP, 32)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("scrypt$%d$%d$%d$%s$%s", ScryptN, ScryptR, ScryptP, enc(salt), enc(dk))
}

// VerifyPassword checks a password against a hash string; any malformed hash is a mismatch.
func VerifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return false
	}
	n, e1 := strconv.Atoi(parts[1])
	r, e2 := strconv.Atoi(parts[2])
	p, e3 := strconv.Atoi(parts[3])
	salt, e4 := dec(parts[4])
	want, e5 := dec(parts[5])
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || len(want) == 0 {
		return false
	}
	// same memory cap as the Python version (128 MiB = 128 * r * n bytes)
	if n <= 1 || r <= 0 || p <= 0 || int64(128)*int64(r)*int64(n) > 128*1024*1024 {
		return false
	}
	got, err := scrypt.Key([]byte(password), salt, n, r, p, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// Credentials is the single admin login.
type Credentials struct {
	Username     string
	PasswordHash string
	SecretKey    string
	Source       string
}

// ErrPartialEnv means only some of the three credential env vars are set.
var ErrPartialEnv = errors.New("RESWATCH_USERNAME, RESWATCH_PASSWORD_HASH and RESWATCH_SECRET_KEY must all be set together.")

func File(configDir string) string { return filepath.Join(configDir, "auth.json") }

// Load returns the credentials, or nil when none are configured.
// env is the environment to read (nil = the process environment).
func Load(configDir string, env map[string]string) (*Credentials, error) {
	get := os.Getenv
	if env != nil {
		get = func(k string) string { return env[k] }
	}
	u, h, k := get("RESWATCH_USERNAME"), get("RESWATCH_PASSWORD_HASH"), get("RESWATCH_SECRET_KEY")
	if u != "" && h != "" && k != "" {
		return &Credentials{u, h, k, "environment"}, nil
	}
	if u != "" || h != "" || k != "" {
		return nil, ErrPartialEnv
	}
	path := File(configDir)
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil, nil
	}
	if runtime.GOOS != "windows" {
		if mode := st.Mode().Perm(); mode&0o077 != 0 {
			fmt.Fprintf(os.Stderr, "warning: %s is readable by other users (mode %#o); run: chmod 600 %s\n", path, mode, path)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var data struct {
		Username     string `json:"username"`
		PasswordHash string `json:"password_hash"`
		SecretKey    string `json:"secret_key"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if data.Username == "" || data.PasswordHash == "" || data.SecretKey == "" {
		return nil, fmt.Errorf("%s: username, password_hash and secret_key are required", path)
	}
	return &Credentials{data.Username, data.PasswordHash, data.SecretKey, path}, nil
}

// Save writes auth.json (mode 0600), keeping an existing secret key.
func Save(configDir, username, password string) (string, error) {
	path := File(configDir)
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return "", err
	}
	secret := TokenURLSafe(32)
	if b, err := os.ReadFile(path); err == nil {
		var old struct {
			SecretKey string `json:"secret_key"`
		}
		if json.Unmarshal(b, &old) == nil && old.SecretKey != "" {
			secret = old.SecretKey
		}
	}
	data := struct {
		Username     string `json:"username"`
		PasswordHash string `json:"password_hash"`
		SecretKey    string `json:"secret_key"`
		Note         string `json:"note"`
	}{username, HashPassword(password), secret,
		"password_hash = scrypt$n$r$p$salt$hash (salted scrypt; the password itself is never stored)"}
	b, _ := json.MarshalIndent(data, "", "  ")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o600); err != nil {
			return "", err
		}
	}
	return path, nil
}

// Signer issues and checks session cookies.
type Signer struct {
	key      []byte
	ttl      float64
	Username string
}

// NewSigner binds the key to the password hash, so changing the password logs everyone out.
func NewSigner(c *Credentials, hours float64) *Signer {
	k := sha256.Sum256([]byte(c.SecretKey + "|" + c.PasswordHash))
	return &Signer{key: k[:], ttl: hours * 3600, Username: c.Username}
}

func (s *Signer) sig(body string) string {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(body))
	return enc(m.Sum(nil))
}

func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// Issue returns a token valid for the session lifetime from t (unix seconds; 0 = now).
func (s *Signer) Issue(t float64) string {
	if t == 0 {
		t = now()
	}
	body, _ := json.Marshal(map[string]any{"u": s.Username, "exp": int64(t + s.ttl)})
	b := enc(body)
	return b + "." + s.sig(b)
}

// Verify returns the username for a valid, unexpired token, else "".
func (s *Signer) Verify(token string, t float64) string {
	i := strings.LastIndex(token, ".")
	if token == "" || i < 0 {
		return ""
	}
	body, sig := token[:i], token[i+1:]
	if !hmac.Equal([]byte(sig), []byte(s.sig(body))) {
		return ""
	}
	raw, err := dec(body)
	if err != nil {
		return ""
	}
	var data struct {
		U   string  `json:"u"`
		Exp float64 `json:"exp"`
	}
	if json.Unmarshal(raw, &data) != nil {
		return ""
	}
	if t == 0 {
		t = now()
	}
	if data.Exp < t || data.U != s.Username {
		return ""
	}
	return data.U
}

// Limiter locks an IP out after MaxFails failures: 30 s, 60 s, 120 s ... capped at 15 min.
type Limiter struct {
	mu    sync.Mutex
	fails map[string]*fail
	order []string
	Clock func() float64 // monotonic seconds; replaceable in tests
}

type fail struct {
	n     int
	until float64
}

func NewLimiter() *Limiter {
	start := time.Now()
	return &Limiter{fails: map[string]*fail{}, Clock: func() float64 { return time.Since(start).Seconds() }}
}

func (l *Limiter) RetryAfter(ip string) float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.fails[ip]
	if f == nil {
		return 0
	}
	return math.Max(0, f.until-l.Clock())
}

func (l *Limiter) Failure(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.fails[ip]
	if f == nil {
		f = &fail{}
		l.fails[ip] = f
		l.order = append(l.order, ip)
	}
	f.n++
	f.until = 0
	if f.n >= MaxFails {
		f.until = l.Clock() + math.Min(LockCap, LockBase*math.Pow(2, float64(f.n-MaxFails)))
	}
	for len(l.fails) > 10000 && len(l.order) > 0 { // bound memory: drop the oldest IP
		old := l.order[0]
		l.order = l.order[1:]
		delete(l.fails, old)
	}
	if len(l.order) > 20000 { // IPs that succeeded since: drop their stale entries
		kept := l.order[:0]
		for _, ip := range l.order {
			if l.fails[ip] != nil {
				kept = append(kept, ip)
			}
		}
		l.order = kept
	}
}

func (l *Limiter) Success(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, ip)
}
