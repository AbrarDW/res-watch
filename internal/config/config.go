// Package config merges settings: defaults < config.toml < RESWATCH_* environment variables < CLI flags.
package config

import (
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

var AuthModes = []string{"auto", "on", "off"}

// DefaultConfigDir is $RESWATCH_CONFIG_DIR, %APPDATA%\reswatch on Windows, else $XDG_CONFIG_HOME/reswatch or ~/.config/reswatch.
func DefaultConfigDir() string {
	if env := os.Getenv("RESWATCH_CONFIG_DIR"); env != "" {
		return ExpandUser(env)
	}
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		base := os.Getenv("APPDATA")
		if base == "" {
			base = filepath.Join(home, "AppData", "Roaming")
		}
		return filepath.Join(base, "reswatch")
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "reswatch")
	}
	return filepath.Join(home, ".config", "reswatch")
}

// ExpandUser replaces a leading ~ with the home directory.
func ExpandUser(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

// NormalizeBasePath returns "" for the root, otherwise "/sub/path" with no trailing slash.
func NormalizeBasePath(v string) string {
	if v == "" {
		return ""
	}
	v = "/" + strings.Trim(strings.TrimSpace(v), "/")
	if v == "/" {
		return ""
	}
	return v
}

// IsLoopback reports whether host is "localhost" or a loopback IP.
func IsLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func asBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	switch strings.ToLower(strings.TrimSpace(fmt.Sprint(v))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// Settings are the server settings after merging every source.
type Settings struct {
	Host         string
	Port         int
	BasePath     string
	Interval     float64
	Auth         string // auto: on when bound to a non-loopback host
	TrustedProxy bool
	SessionHours float64
	ConfigDir    string
}

func Defaults() Settings {
	return Settings{Host: "127.0.0.1", Port: 8000, Interval: 1, Auth: "auto", SessionHours: 12, ConfigDir: DefaultConfigDir()}
}

func (s Settings) Loopback() bool { return IsLoopback(s.Host) }

// AuthWanted: "on" -> true, "off" -> false, "auto" -> true unless bound to loopback.
func (s Settings) AuthWanted() bool {
	switch s.Auth {
	case "on":
		return true
	case "off":
		return false
	}
	return !s.Loopback()
}

// EnvMap maps setting names to their environment variables (config_dir has its own lookup).
var EnvMap = map[string]string{
	"host": "RESWATCH_HOST", "port": "RESWATCH_PORT", "base_path": "RESWATCH_BASE_PATH",
	"interval": "RESWATCH_INTERVAL", "auth": "RESWATCH_AUTH", "trusted_proxy": "RESWATCH_TRUSTED_PROXY",
	"session_hours": "RESWATCH_SESSION_HOURS",
}

var settingNames = []string{"host", "port", "base_path", "interval", "auth", "trusted_proxy", "session_hours"}

func toFloat(v any) (float64, error) {
	switch x := v.(type) {
	case float64:
		return x, nil
	case int64:
		return float64(x), nil
	case int:
		return float64(x), nil
	}
	return strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
}

// NormalizeAuth accepts the aliases the setup wizard and env vars use.
func NormalizeAuth(value string) (string, error) {
	v := strings.ToLower(value)
	switch v {
	case "true", "builtin", "yes":
		v = "on"
	case "false", "no", "none", "proxy":
		v = "off"
	}
	for _, m := range AuthModes {
		if v == m {
			return v, nil
		}
	}
	return "", fmt.Errorf("auth must be one of auto, on, off, got %q", value)
}

func (s *Settings) set(name string, value any) error {
	switch name {
	case "host":
		s.Host = fmt.Sprint(value)
	case "port":
		f, err := toFloat(value)
		if err != nil || f != math.Trunc(f) {
			return fmt.Errorf("port: invalid value %v", value)
		}
		s.Port = int(f)
	case "base_path":
		s.BasePath = NormalizeBasePath(fmt.Sprint(value))
	case "interval":
		f, err := toFloat(value)
		if err != nil {
			return fmt.Errorf("interval: invalid value %v", value)
		}
		s.Interval = f
	case "session_hours":
		f, err := toFloat(value)
		if err != nil {
			return fmt.Errorf("session_hours: invalid value %v", value)
		}
		s.SessionHours = f
	case "trusted_proxy":
		s.TrustedProxy = asBool(value)
	case "auth":
		v, err := NormalizeAuth(fmt.Sprint(value))
		if err != nil {
			return err
		}
		s.Auth = v
	case "config_dir":
		s.ConfigDir = ExpandUser(fmt.Sprint(value))
	}
	return nil
}

// Load merges the sources. cli holds only the flags the user actually passed
// (names: host, port, base_path, interval, auth, trusted_proxy, session_hours, config_dir).
// env is the environment to read (nil = the process environment).
func Load(cli map[string]any, env map[string]string) (Settings, error) {
	s := Defaults()
	getenv := os.Getenv
	if env != nil {
		getenv = func(k string) string { return env[k] }
		if v := env["RESWATCH_CONFIG_DIR"]; v != "" {
			s.ConfigDir = ExpandUser(v)
		}
	}
	if v, ok := cli["config_dir"]; ok {
		if err := s.set("config_dir", v); err != nil {
			return s, err
		}
	}
	file, err := ReadTOML(filepath.Join(s.ConfigDir, "config.toml"))
	if err != nil {
		return s, err
	}
	for _, k := range settingNames {
		if v, ok := file[k]; ok {
			if err := s.set(k, v); err != nil {
				return s, err
			}
		}
	}
	for _, k := range settingNames {
		if v := getenv(EnvMap[k]); v != "" {
			if err := s.set(k, v); err != nil {
				return s, err
			}
		}
	}
	for _, k := range settingNames {
		if v, ok := cli[k]; ok {
			if err := s.set(k, v); err != nil {
				return s, err
			}
		}
	}
	if s.Interval < 0.2 {
		s.Interval = 0.2
	}
	return s, nil
}

// ReadTOML reads a config file; a missing file is an empty map. Integers come back as int64.
func ReadTOML(path string) (map[string]any, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if _, err := toml.Decode(string(b), &out); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

// KV is one key = value line for TOMLText (kept in order).
type KV struct {
	Key   string
	Value any
}

// TOMLText writes the flat key = value subset res-watch uses: bool, int, float and string.
func TOMLText(data []KV, header string) string {
	var lines []string
	if header != "" {
		lines = append(lines, strings.TrimRight(header, " \n"))
	}
	for _, kv := range data {
		var s string
		switch v := kv.Value.(type) {
		case bool:
			s = strconv.FormatBool(v)
		case int:
			s = strconv.Itoa(v)
		case int64:
			s = strconv.FormatInt(v, 10)
		case float64:
			s = strconv.FormatFloat(v, 'g', -1, 64)
			if !strings.ContainsAny(s, ".eEn") { // keep it a float: 1 -> 1.0
				s += ".0"
			}
		default:
			str := fmt.Sprint(v)
			str = strings.ReplaceAll(str, `\`, `\\`)
			str = strings.ReplaceAll(str, `"`, `\"`)
			str = strings.ReplaceAll(str, "\n", `\n`)
			s = `"` + str + `"`
		}
		lines = append(lines, kv.Key+" = "+s)
	}
	return strings.Join(lines, "\n") + "\n"
}

// WriteTOML writes TOMLText to path, creating parent folders.
func WriteTOML(path string, data []KV, header string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(TOMLText(data, header)), 0o644)
}

// SortedKVs turns a map into KVs ordered by key (for stable output).
func SortedKVs(m map[string]any) []KV {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]KV, 0, len(keys))
	for _, k := range keys {
		out = append(out, KV{k, m[k]})
	}
	return out
}
