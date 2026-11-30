// Package cli is the command line: reswatch [serve|setup|set-password|hash-password] ...
package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	reswatch "github.com/AbrarDW/res-watch"
	"github.com/AbrarDW/res-watch/internal/auth"
	"github.com/AbrarDW/res-watch/internal/config"
	"github.com/AbrarDW/res-watch/internal/server"
	"github.com/AbrarDW/res-watch/internal/setup"
	"golang.org/x/term"
)

var commands = map[string]bool{"serve": true, "setup": true, "set-password": true, "hash-password": true, "healthcheck": true}

// Exit is an error that carries an exit code and a message for stderr.
type Exit struct {
	Code int
	Msg  string
}

func (e *Exit) Error() string { return e.Msg }

func fail(msg string) error { return &Exit{1, msg} }

// IO is where the CLI reads and writes; tests replace it.
type IO struct {
	In     *bufio.Reader
	InFile *os.File // for hidden password input when it is a terminal; may be nil
	Out    io.Writer
	Err    io.Writer
}

// StdIO is the process's stdin/stdout/stderr.
func StdIO() *IO {
	return &IO{In: bufio.NewReader(os.Stdin), InFile: os.Stdin, Out: os.Stdout, Err: os.Stderr}
}

const usage = `usage: reswatch [-h] [--version] {serve,set-password,hash-password,setup} ...

res-watch: per-process resource monitor

commands:
  serve           run the web server (default)
  set-password    create/replace the admin login (writes auth.json, mode 0600)
  hash-password   print a password hash for RESWATCH_PASSWORD_HASH
  setup           interactive setup: local machine or VPS

Run "reswatch <command> -h" for the options of a command.
`

// Main runs the command line and returns the exit code.
func Main(argv []string, io *IO) int {
	if len(argv) == 0 || (!commands[argv[0]] && argv[0] != "-h" && argv[0] != "--help" && argv[0] != "--version") {
		argv = append([]string{"serve"}, argv...)
	}
	var err error
	switch argv[0] {
	case "-h", "--help":
		fmt.Fprint(io.Out, usage)
		return 0
	case "--version":
		fmt.Fprintf(io.Out, "res-watch %s\n", reswatch.Version)
		return 0
	case "set-password":
		err = cmdSetPassword(argv[1:], io)
	case "hash-password":
		err = cmdHashPassword(argv[1:], io)
	case "healthcheck":
		err = cmdHealthcheck(argv[1:], io)
	case "setup":
		err = setup.Main(argv[1:], &setup.IO{In: io.In, Out: io.Out, Err: io.Err,
			SetPassword: func(configDir string) error {
				return cmdSetPassword([]string{"--config-dir", configDir}, io)
			}})
		if errors.Is(err, io_EOF) || errors.Is(err, setup.ErrNoInput) {
			fmt.Fprintln(io.Err, "\nerror: no answer received (stdin is closed). For unattended installs pass the answers as "+
				"flags with --yes, e.g.  --yes --where local --start manual")
			return 2
		}
	default:
		err = cmdServe(argv[1:], io)
	}
	if err == nil {
		return 0
	}
	var ex *Exit
	if errors.As(err, &ex) {
		if ex.Msg != "" {
			fmt.Fprintln(io.Err, ex.Msg)
		}
		return ex.Code
	}
	var se *setup.Exit
	if errors.As(err, &se) {
		fmt.Fprintln(io.Err, se.Msg)
		return se.Code
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	fmt.Fprintln(io.Err, "error:", err)
	return 1
}

var io_EOF = io.EOF

// newFlags makes a FlagSet that reports errors like argparse (exit code 2).
func newFlags(name string, io *IO) *flag.FlagSet {
	fs := flag.NewFlagSet("reswatch "+name, flag.ContinueOnError)
	fs.SetOutput(io.Err)
	return fs
}

func parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return &Exit{2, ""}
	}
	if fs.NArg() > 0 {
		return &Exit{2, fmt.Sprintf("%s: error: unrecognized arguments: %s", fs.Name(), strings.Join(fs.Args(), " "))}
	}
	return nil
}

func visited(fs *flag.FlagSet) map[string]bool {
	m := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { m[f.Name] = true })
	return m
}

func readLine(in *bufio.Reader) (string, error) {
	s, err := in.ReadString('\n')
	if err != nil && (s == "" || !errors.Is(err, io.EOF)) {
		return "", err
	}
	return strings.TrimRight(s, "\r\n"), nil
}

func readPassword(io *IO, fromStdin, confirm bool) (string, error) {
	var pw string
	if fromStdin {
		s, err := readLine(io.In)
		if err != nil && !errors.Is(err, io_EOF) {
			return "", err
		}
		pw = s
	} else {
		ask := func(prompt string) (string, error) {
			fmt.Fprint(io.Err, prompt)
			if io.InFile != nil && term.IsTerminal(int(io.InFile.Fd())) {
				b, err := term.ReadPassword(int(io.InFile.Fd()))
				fmt.Fprintln(io.Err)
				return string(b), err
			}
			return readLine(io.In)
		}
		var err error
		if pw, err = ask("Password: "); err != nil {
			return "", err
		}
		if confirm {
			again, err := ask("Repeat password: ")
			if err != nil {
				return "", err
			}
			if again != pw {
				return "", fail("error: passwords do not match")
			}
		}
	}
	if len([]rune(pw)) < 8 {
		return "", fail("error: use at least 8 characters")
	}
	return pw, nil
}

func cmdSetPassword(args []string, io *IO) error {
	fs := newFlags("set-password", io)
	username := fs.String("username", "", "login name (default: the current one, or admin)")
	configDir := fs.String("config-dir", "", "config directory (default ~/.config/reswatch)")
	fromStdin := fs.Bool("password-stdin", false, "read the password from stdin (automation)")
	if err := parse(fs, args); err != nil {
		return err
	}
	cli := map[string]any{}
	if *configDir != "" {
		cli["config_dir"] = *configDir
	}
	s, err := config.Load(cli, nil)
	if err != nil {
		return fail("error: " + err.Error())
	}
	defUser := "admin"
	if cur, err := auth.Load(s.ConfigDir, map[string]string{}); err == nil && cur != nil {
		defUser = cur.Username
	}
	user := *username
	if user == "" {
		if *fromStdin {
			user = defUser
		} else {
			fmt.Fprintf(io.Out, "Username [%s]: ", defUser)
			line, err := readLine(io.In)
			if err != nil {
				return err
			}
			user = strings.TrimSpace(line)
			if user == "" {
				user = defUser
			}
		}
	}
	pw, err := readPassword(io, *fromStdin, true)
	if err != nil {
		return err
	}
	path, err := auth.Save(s.ConfigDir, user, pw)
	if err != nil {
		return fail("error: " + err.Error())
	}
	fmt.Fprintf(io.Out, "Saved login for '%s' to %s (mode 0600). Existing sessions are logged out.\n", user, path)
	return nil
}

func cmdHashPassword(args []string, io *IO) error {
	fs := newFlags("hash-password", io)
	fromStdin := fs.Bool("password-stdin", false, "read the password from stdin")
	if err := parse(fs, args); err != nil {
		return err
	}
	pw, err := readPassword(io, *fromStdin, true)
	if err != nil {
		return err
	}
	h := auth.HashPassword(pw)
	fmt.Fprintln(io.Out, h)
	fmt.Fprintln(io.Err, "\n# for environment-based config:")
	fmt.Fprintf(io.Err, "# RESWATCH_USERNAME=admin\n# RESWATCH_PASSWORD_HASH='%s'\n# RESWATCH_SECRET_KEY=%s\n", h, auth.TokenURLSafe(32))
	return nil
}

// CheckStartup returns the credentials and warnings, or an *Exit when starting would be unsafe.
func CheckStartup(s config.Settings, env map[string]string) (*auth.Credentials, []string, error) {
	creds, err := auth.Load(s.ConfigDir, env)
	if err != nil {
		return nil, nil, fail(err.Error())
	}
	var warnings []string
	if s.AuthWanted() && creds == nil {
		if !s.Loopback() {
			return nil, nil, fail(fmt.Sprintf("error: refusing to listen on %s:%d without a login.\n"+
				"  Set a password first:   reswatch set-password\n"+
				"  (or set RESWATCH_USERNAME / RESWATCH_PASSWORD_HASH / RESWATCH_SECRET_KEY)\n"+
				"  If a reverse proxy / SSO already authenticates users, start with --no-auth instead.", s.Host, s.Port))
		}
		return nil, nil, fail("error: --auth on was requested but no login is configured. Run: reswatch set-password")
	}
	if !s.AuthWanted() && !s.Loopback() {
		warnings = append(warnings, fmt.Sprintf("WARNING: built-in login is OFF while listening on %s. Anyone who can reach "+
			"port %d can see every process on this machine. Only do this behind a proxy/SSO that authenticates users.", s.Host, s.Port))
	}
	return creds, warnings, nil
}

// serveFlags parses the serve options into the map config.Load takes.
func serveFlags(args []string, io *IO) (map[string]any, string, error) {
	fs := newFlags("serve", io)
	host := fs.String("host", "", "bind address (default 127.0.0.1, env RESWATCH_HOST)")
	port := fs.Int("port", 0, "port (default 8000, env RESWATCH_PORT)")
	base := fs.String("base-path", "", "serve under a sub-path, e.g. /reswatch (env RESWATCH_BASE_PATH)")
	interval := fs.Float64("interval", 0, "sampling interval in seconds (default 1)")
	authMode := fs.String("auth", "", "built-in login: auto|on|off; auto = on for non-localhost binds (default)")
	noAuth := fs.Bool("no-auth", false, "disable the built-in login (only when a proxy/SSO in front already authenticates)")
	trusted := fs.Bool("trusted-proxy", false, "trust X-Forwarded-For / X-Forwarded-Proto from a reverse proxy")
	hours := fs.Float64("session-hours", 0, "login session lifetime (default 12)")
	configDir := fs.String("config-dir", "", "config directory (default ~/.config/reswatch)")
	logLevel := fs.String("log-level", "info", "log level")
	if err := parse(fs, args); err != nil {
		return nil, "", err
	}
	set := visited(fs)
	cli := map[string]any{}
	if set["host"] {
		cli["host"] = *host
	}
	if set["port"] {
		cli["port"] = *port
	}
	if set["base-path"] {
		cli["base_path"] = *base
	}
	if set["interval"] {
		cli["interval"] = *interval
	}
	if set["auth"] {
		switch *authMode {
		case "auto", "on", "off":
		default:
			return nil, "", &Exit{2, fmt.Sprintf("reswatch serve: error: argument --auth: invalid choice: '%s' (choose from 'auto', 'on', 'off')", *authMode)}
		}
		cli["auth"] = *authMode
	}
	if *noAuth {
		cli["auth"] = "off"
	}
	if set["trusted-proxy"] && *trusted {
		cli["trusted_proxy"] = true
	}
	if set["session-hours"] {
		cli["session_hours"] = *hours
	}
	if set["config-dir"] {
		cli["config_dir"] = *configDir
	}
	return cli, *logLevel, nil
}

func cmdServe(args []string, io *IO) error {
	cli, _, err := serveFlags(args, io)
	if err != nil {
		return err
	}
	s, err := config.Load(cli, nil)
	if err != nil {
		return fail("error: " + err.Error())
	}
	creds, warnings, err := CheckStartup(s, nil)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		fmt.Fprintln(io.Err, w)
	}
	srv := server.New(s, creds, nil)
	ln, err := net.Listen("tcp", net.JoinHostPort(s.Host, strconv.Itoa(s.Port)))
	if err != nil {
		return fail(fmt.Sprintf("error: cannot listen on %s:%d: %v", s.Host, s.Port, err))
	}
	shown := s.Host
	if s.Loopback() {
		shown = "localhost"
	}
	login := "off"
	if s.AuthWanted() {
		login = "on"
	}
	fmt.Fprintf(io.Err, "res-watch %s on http://%s:%d%s/  (login %s)\n", reswatch.Version, shown, s.Port, s.BasePath, login)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go srv.Run(ctx)
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("server error: %v", err)
		return fail("")
	}
	return nil
}

// cmdHealthcheck GETs /healthz on the configured port (used by the Docker image's HEALTHCHECK).
func cmdHealthcheck(args []string, io *IO) error {
	cli, _, err := serveFlags(args, io)
	if err != nil {
		return err
	}
	s, err := config.Load(cli, nil)
	if err != nil {
		return fail("error: " + err.Error())
	}
	host := s.Host
	if host == "0.0.0.0" || host == "::" || host == "" {
		host = "127.0.0.1"
	}
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + net.JoinHostPort(host, strconv.Itoa(s.Port)) + s.BasePath + "/healthz")
	if err != nil {
		return fail("unhealthy: " + err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fail("unhealthy: " + resp.Status)
	}
	fmt.Fprintln(io.Out, "ok")
	return nil
}
