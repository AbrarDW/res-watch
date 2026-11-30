// Package server is the HTTP side: REST API, WebSocket stream, login and the static web UI.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"math"
	"mime"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	reswatch "github.com/AbrarDW/res-watch"
	"github.com/AbrarDW/res-watch/internal/auth"
	"github.com/AbrarDW/res-watch/internal/config"
	"github.com/AbrarDW/res-watch/internal/monitor"
	"github.com/gorilla/websocket"
)

const (
	MaxSubs      = 16
	pingInterval = 20 * time.Second
	writeTimeout = 10 * time.Second
)

// Server holds the app state. Create it with New, serve it with Handler and run the sampler with Run.
type Server struct {
	settings  config.Settings
	creds     *auth.Credentials
	authOn    bool
	signer    *auth.Signer
	Limiter   *auth.Limiter
	base      string
	static    fs.FS
	collector *monitor.Collector
	newCol    func() *monitor.Collector
	colOnce   sync.Once
	clientsMu sync.Mutex
	clients   map[*client]bool
	upgrader  websocket.Upgrader
}

type client struct {
	conn    *websocket.Conn
	writeMu sync.Mutex
	mu      sync.Mutex
	specs   []monitor.Spec
	every   int
	counter int
}

func (c *client) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	return c.conn.WriteMessage(websocket.TextMessage, b)
}

func (c *client) close(code int, reason string) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	_ = c.conn.Close()
}

// New builds the server. creds is required when settings.AuthWanted() is true (the CLI checks it).
// col may be nil: the collector is then created on first use.
func New(s config.Settings, creds *auth.Credentials, col *monitor.Collector) *Server {
	srv := &Server{
		settings: s, creds: creds, Limiter: auth.NewLimiter(), base: s.BasePath, static: reswatch.Static(),
		collector: col, clients: map[*client]bool{},
		newCol: func() *monitor.Collector { return monitor.New(nil) },
	}
	srv.authOn = s.AuthWanted() && creds != nil
	if srv.authOn {
		srv.signer = auth.NewSigner(creds, s.SessionHours)
	}
	// Any origin may connect, as before: the session cookie is SameSite=Strict, so a
	// cross-site page cannot open an authenticated stream.
	srv.upgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	return srv
}

func (s *Server) col() *monitor.Collector {
	s.colOnce.Do(func() {
		if s.collector == nil {
			s.collector = s.newCol()
		}
	})
	return s.collector
}

// Collector returns the collector (creating it if needed).
func (s *Server) Collector() *monitor.Collector { return s.col() }

// Run samples every interval and pushes ticks to the WebSocket clients until ctx ends.
func (s *Server) Run(ctx context.Context) {
	col := s.col()
	interval := time.Duration(s.settings.Interval * float64(time.Second))
	for {
		snap, err := s.safeTick(col, s.specs())
		if err != nil {
			log.Printf("sampling failed: %v", err)
		} else {
			s.broadcast(col, snap)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func (s *Server) safeTick(col *monitor.Collector, specs []monitor.Spec) (snap *monitor.Snapshot, err error) {
	defer func() { // never let the sampler die
		if r := recover(); r != nil {
			err = errors.New(toString(r))
		}
	}()
	return col.Tick(specs), nil
}

func toString(v any) string {
	if e, ok := v.(error); ok {
		return e.Error()
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func (s *Server) specs() []monitor.Spec {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	seen := map[monitor.Spec]bool{}
	var out []monitor.Spec
	for c := range s.clients {
		c.mu.Lock()
		for _, sp := range c.specs {
			if !seen[sp] {
				seen[sp] = true
				out = append(out, sp)
			}
		}
		c.mu.Unlock()
	}
	return out
}

func (s *Server) broadcast(col *monitor.Collector, snap *monitor.Snapshot) {
	s.clientsMu.Lock()
	list := make([]*client, 0, len(s.clients))
	for c := range s.clients {
		list = append(list, c)
	}
	s.clientsMu.Unlock()
	for _, c := range list {
		c.mu.Lock()
		c.counter++
		due := c.counter%c.every == 0
		specs := append([]monitor.Spec(nil), c.specs...)
		c.mu.Unlock()
		if !due {
			continue
		}
		ents := make([]map[string]any, 0, len(specs))
		for _, sp := range specs {
			ents = append(ents, col.Entity(snap, sp))
		}
		msg := map[string]any{"type": "tick", "ts": snap.TS, "system": snap.System, "entities": ents}
		if err := c.send(msg); err != nil {
			s.drop(c)
		}
	}
}

func (s *Server) drop(c *client) {
	s.clientsMu.Lock()
	delete(s.clients, c)
	s.clientsMu.Unlock()
}

// ------------------------------------------------------------------ HTTP

func writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func detail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"detail": msg})
}

func (s *Server) sessionUser(r *http.Request) string {
	if !s.authOn {
		return "local"
	}
	ck, err := r.Cookie(auth.Cookie)
	if err != nil {
		return ""
	}
	return s.signer.Verify(ck.Value, 0)
}

func (s *Server) clientIP(r *http.Request) string {
	if s.settings.TrustedProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			return strings.TrimSpace(strings.Split(xff, ",")[0])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) isHTTPS(r *http.Request) bool {
	if s.settings.TrustedProxy {
		if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
			return strings.ToLower(strings.TrimSpace(strings.Split(p, ",")[0])) == "https"
		}
	}
	return r.TLS != nil
}

func (s *Server) cookiePath() string {
	if s.base == "" {
		return "/"
	}
	return s.base
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serve)
}

func methodOK(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	for _, m := range methods {
		if r.Method == m || (m == http.MethodGet && r.Method == http.MethodHead) {
			return true
		}
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	detail(w, http.StatusMethodNotAllowed, "Method Not Allowed")
	return false
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	p := r.URL.Path
	b := s.base

	// guard
	public := p == b+"/api/login" || p == b+"/api/me" || p == b+"/login" || p == b+"/login.html"
	if s.authOn && !public {
		if strings.HasPrefix(p, b+"/api/") && s.sessionUser(r) == "" {
			detail(w, http.StatusUnauthorized, "Not authenticated")
			return
		}
		if (p == b+"/" || p == b+"/index.html") && s.sessionUser(r) == "" {
			http.Redirect(w, r, b+"/login", http.StatusSeeOther)
			return
		}
	}

	switch {
	case p == b+"/api/me":
		if methodOK(w, r, http.MethodGet) {
			var u any
			if v := s.sessionUser(r); v != "" {
				u = v
			}
			writeJSON(w, 200, map[string]any{"auth": s.authOn, "user": u})
		}
	case p == b+"/api/login":
		if methodOK(w, r, http.MethodPost) {
			s.login(w, r)
		}
	case p == b+"/api/logout":
		if methodOK(w, r, http.MethodPost) {
			http.SetCookie(w, &http.Cookie{Name: auth.Cookie, Value: "", Path: s.cookiePath(), MaxAge: -1,
				Expires: time.Unix(0, 0), HttpOnly: true, SameSite: http.SameSiteLaxMode})
			writeJSON(w, 200, map[string]bool{"ok": true})
		}
	case p == b+"/login":
		if !methodOK(w, r, http.MethodGet) {
			return
		}
		if !s.authOn {
			http.Redirect(w, r, b+"/", http.StatusSeeOther)
			return
		}
		h.Set("Cache-Control", "no-store")
		s.file(w, r, "login.html")
	case p == b+"/api/meta":
		if methodOK(w, r, http.MethodGet) {
			m := s.col().Meta()
			m["interval"] = s.settings.Interval
			m["auth"] = s.authOn
			writeJSON(w, 200, m)
		}
	case p == b+"/api/system":
		if methodOK(w, r, http.MethodGet) {
			writeJSON(w, 200, s.ensure().System)
		}
	case p == b+"/api/processes":
		if methodOK(w, r, http.MethodGet) {
			writeJSON(w, 200, s.col().ProcessList(s.ensure()))
		}
	case p == b+"/api/apps":
		if methodOK(w, r, http.MethodGet) {
			writeJSON(w, 200, s.col().AppList(s.ensure()))
		}
	case strings.HasPrefix(p, b+"/api/process/"):
		if !methodOK(w, r, http.MethodGet) {
			return
		}
		raw := strings.TrimPrefix(p, b+"/api/process/")
		pid, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || strings.Contains(raw, "/") {
			if strings.Contains(raw, "/") || raw == "" {
				detail(w, http.StatusNotFound, "Not Found")
			} else {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": []map[string]any{{
					"type": "int_parsing", "loc": []string{"path", "pid"},
					"msg": "Input should be a valid integer, unable to parse string as an integer", "input": raw}}})
			}
			return
		}
		d := s.col().ProcessDetail(int32(pid))
		if d == nil {
			detail(w, http.StatusNotFound, "No such process")
			return
		}
		writeJSON(w, 200, d)
	case p == b+"/ws":
		s.ws(w, r)
	case p == b+"/healthz":
		if methodOK(w, r, http.MethodGet) {
			h.Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("ok"))
		}
	case b != "" && (p == "/" || p == b):
		http.Redirect(w, r, b+"/", http.StatusTemporaryRedirect)
	case b == "" || strings.HasPrefix(p, b+"/"):
		s.staticFile(w, r, strings.TrimPrefix(p, b))
	default:
		detail(w, http.StatusNotFound, "Not Found")
	}
}

// ensure returns the latest snapshot, taking one if none exists yet.
func (s *Server) ensure() *monitor.Snapshot {
	col := s.col()
	if !col.HasSnapshot() {
		col.Tick(nil)
	}
	return col.Snapshot()
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.authOn {
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	ip := s.clientIP(r)
	if wait := s.Limiter.RetryAfter(ip); wait > 0 {
		secs := strconv.Itoa(int(wait) + 1)
		w.Header().Set("Retry-After", secs)
		detail(w, http.StatusTooManyRequests, "Too many attempts. Try again in "+secs+" s.")
		return
	}
	var user, pw string
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	if strings.Contains(r.Header.Get("Content-Type"), "json") {
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) == nil {
			user, pw = pyStr(body["username"]), pyStr(body["password"])
		}
	} else if r.ParseForm() == nil {
		user, pw = r.PostForm.Get("username"), r.PostForm.Get("password")
	}
	ok := auth.VerifyPassword(pw, s.creds.PasswordHash) // always run scrypt so timing doesn't leak the username
	if !(ok && user == s.creds.Username) {
		s.Limiter.Failure(ip)
		detail(w, http.StatusUnauthorized, "Wrong username or password.")
		return
	}
	s.Limiter.Success(ip)
	http.SetCookie(w, &http.Cookie{Name: auth.Cookie, Value: s.signer.Issue(0), Path: s.cookiePath(),
		MaxAge: int(s.settings.SessionHours * 3600), HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.isHTTPS(r)})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// pyStr is str(value) for JSON values; missing values are "".
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// staticFile serves the web UI like Starlette's StaticFiles(html=True).
func (s *Server) staticFile(w http.ResponseWriter, r *http.Request, rel string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		detail(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+rel), "/")
	if name == "" || strings.HasSuffix(rel, "/") {
		name = path.Join(name, "index.html")
	}
	if st, err := fs.Stat(s.static, name); err == nil && st.IsDir() {
		http.Redirect(w, r, s.base+"/"+name+"/", http.StatusTemporaryRedirect)
		return
	}
	s.file(w, r, name)
}

func (s *Server) file(w http.ResponseWriter, r *http.Request, name string) {
	data, err := fs.ReadFile(s.static, name)
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("Not Found"))
		return
	}
	ct := mime.TypeByExtension(path.Ext(name))
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	w.Header().Set("Content-Type", ct)
	http.ServeContent(w, r, name, time.Time{}, strings.NewReader(string(data)))
}

// ------------------------------------------------------------------ WebSocket

func (s *Server) ws(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c := &client{conn: conn, every: 1}
	if s.sessionUser(r) == "" {
		c.close(4401, "Not authenticated")
		return
	}
	s.clientsMu.Lock()
	s.clients[c] = true
	s.clientsMu.Unlock()
	defer func() {
		s.drop(c)
		_ = conn.Close()
	}()
	col := s.col()
	hello := col.Meta()
	hello["type"] = "hello"
	hello["interval"] = s.settings.Interval
	if c.send(hello) != nil {
		return
	}
	// keepalive: ping every 20 s, give up when no pong comes back within another 20 s
	_ = conn.SetReadDeadline(time.Now().Add(2 * pingInterval))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(2 * pingInterval)) })
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(pingInterval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				c.writeMu.Lock()
				err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout))
				c.writeMu.Unlock()
				if err != nil {
					return
				}
			}
		}
	}()
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * pingInterval))
		specs, every, isSub, err := parseSubscribe(data)
		if err != nil {
			c.close(1003, "")
			return
		}
		if !isSub {
			continue
		}
		c.mu.Lock()
		old := map[monitor.Spec]bool{}
		for _, sp := range c.specs {
			old[sp] = true
		}
		var added []monitor.Spec
		for _, sp := range specs {
			if !old[sp] {
				added = append(added, sp)
			}
		}
		c.mu.Unlock()
		// Fill the charts of newly selected items with the history the server kept. This goes
		// out before the new selection is registered, so its first tick always follows its backfill.
		if len(added) > 0 {
			ents := make([]map[string]any, 0, len(added))
			for _, sp := range added {
				ents = append(ents, col.Backfill(sp))
			}
			if c.send(map[string]any{"type": "backfill", "entities": ents}) != nil {
				return
			}
		}
		c.mu.Lock()
		c.specs = specs
		c.every = every
		c.mu.Unlock()
	}
}

var errBadMessage = errors.New("bad message")

// parseSubscribe validates a client message the way the Python server did.
func parseSubscribe(data []byte) (specs []monitor.Spec, every int, isSub bool, err error) {
	var msg map[string]any
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, 0, false, errBadMessage
	}
	if t, _ := msg["type"].(string); t != "subscribe" {
		return nil, 0, false, nil
	}
	children := truthy(msg["children"])
	ents, _ := msg["entities"].([]any)
	if v, ok := msg["entities"]; ok && v != nil && ents == nil {
		if !truthy(v) {
			ents = nil
		} else {
			return nil, 0, false, errBadMessage
		}
	}
	if len(ents) > MaxSubs {
		ents = ents[:MaxSubs]
	}
	specs = []monitor.Spec{}
	for _, e := range ents {
		m, ok := e.(map[string]any)
		if !ok {
			return nil, 0, false, errBadMessage
		}
		kind, _ := m["kind"].(string)
		id := m["id"]
		if kind == "pid" {
			if str := pyStr(id); isDigits(str) {
				n, err := strconv.ParseInt(str, 10, 32)
				if err == nil {
					specs = append(specs, monitor.Spec{Kind: "pid", ID: strconv.FormatInt(n, 10), PID: int32(n), Children: children})
				}
			}
			continue
		}
		if _, ok := monitor.GroupFields[kind]; ok {
			if str, ok := id.(string); ok && len([]rune(str)) < 200 {
				specs = append(specs, monitor.Spec{Kind: kind, ID: str})
			}
		}
	}
	every = 1
	if v := msg["every"]; truthy(v) {
		switch x := v.(type) {
		case float64:
			every = int(x)
		case string:
			n, err := strconv.Atoi(strings.TrimSpace(x))
			if err != nil {
				return nil, 0, false, errBadMessage
			}
			every = n
		case bool:
			every = 1
		default:
			return nil, 0, false, errBadMessage
		}
	}
	if every < 1 {
		every = 1
	}
	if every > 60 {
		every = 60
	}
	return specs, every, true, nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// truthy is Python's bool() for JSON values.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}
