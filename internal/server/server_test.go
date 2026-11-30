package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AbrarDW/res-watch/internal/auth"
	"github.com/AbrarDW/res-watch/internal/config"
	"github.com/AbrarDW/res-watch/internal/gpu"
	"github.com/AbrarDW/res-watch/internal/monitor"
	"github.com/gorilla/websocket"
)

const pw = "correct horse battery"

type env struct {
	t    *testing.T
	ts   *httptest.Server
	srv  *Server
	c    *http.Client
	base string
}

var sharedCollector = monitor.New(gpu.NewNull(""))

func newEnv(t *testing.T, authOn bool, cli map[string]any) *env {
	t.Helper()
	dir := t.TempDir()
	if cli == nil {
		cli = map[string]any{}
	}
	cli["config_dir"] = dir
	var creds *auth.Credentials
	if authOn {
		if _, err := auth.Save(dir, "admin", pw); err != nil {
			t.Fatal(err)
		}
		cli["auth"] = "on"
		creds, _ = auth.Load(dir, map[string]string{})
	}
	s, err := config.Load(cli, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(s, creds, sharedCollector)
	ctx, cancel := context.WithCancel(context.Background())
	go srv.Run(ctx)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { cancel(); ts.Close() })
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &env{t, ts, srv, c, s.BasePath}
}

func (e *env) get(path string) *http.Response {
	e.t.Helper()
	r, err := e.c.Get(e.ts.URL + path)
	if err != nil {
		e.t.Fatal(err)
	}
	r.Body.Close()
	return r
}

func (e *env) getJSON(path string, v any) int {
	e.t.Helper()
	r, err := e.c.Get(e.ts.URL + path)
	if err != nil {
		e.t.Fatal(err)
	}
	defer r.Body.Close()
	if v != nil {
		_ = json.NewDecoder(r.Body).Decode(v)
	}
	return r.StatusCode
}

func (e *env) login(password string, headers map[string]string) *http.Response {
	e.t.Helper()
	body, _ := json.Marshal(map[string]string{"username": "admin", "password": password})
	req, _ := http.NewRequest("POST", e.ts.URL+e.base+"/api/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	r, err := e.c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	r.Body.Close()
	return r
}

func (e *env) dial(path string) (*websocket.Conn, *http.Response, error) {
	u := "ws" + strings.TrimPrefix(e.ts.URL, "http") + path
	h := http.Header{}
	pu, _ := url.Parse(e.ts.URL)
	for _, ck := range e.c.Jar.Cookies(&url.URL{Scheme: "http", Host: pu.Host, Path: e.base + "/"}) {
		h.Add("Cookie", ck.Name+"="+ck.Value)
	}
	return websocket.DefaultDialer.Dial(u, h)
}

func readMsg(t *testing.T, ws *websocket.Conn) map[string]any {
	t.Helper()
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := ws.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAPIAndWSRequireSession(t *testing.T) {
	e := newEnv(t, true, nil)
	for _, p := range []string{"/api/processes", "/api/system", "/api/apps", "/api/meta", "/api/process/1"} {
		if r := e.get(p); r.StatusCode != 401 {
			t.Fatal(p, r.StatusCode)
		}
	}
	if r := e.get("/"); r.StatusCode != 303 || r.Header.Get("Location") != "/login" {
		t.Fatal(r.StatusCode, r.Header.Get("Location"))
	}
	ws, _, err := e.dial("/ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _, err = ws.ReadMessage()
	if ce, ok := err.(*websocket.CloseError); !ok || ce.Code != 4401 {
		t.Fatal("want close 4401, got", err)
	}
	if r := e.get("/login"); r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatal(r.StatusCode)
	}
	var me map[string]any
	e.getJSON("/api/me", &me)
	if me["auth"] != true || me["user"] != nil {
		t.Fatal(me)
	}
}

func TestLoginLogoutFlow(t *testing.T) {
	e := newEnv(t, true, nil)
	if r := e.login("nope", nil); r.StatusCode != 401 {
		t.Fatal(r.StatusCode)
	}
	r := e.login(pw, nil)
	ck := strings.ToLower(r.Header.Get("Set-Cookie"))
	if r.StatusCode != 200 || !strings.Contains(ck, "httponly") || !strings.Contains(ck, "samesite=strict") || strings.Contains(ck, "secure") {
		t.Fatal(r.StatusCode, ck)
	}
	if r := e.get("/api/processes"); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	ws, _, err := e.dial("/ws")
	if err != nil {
		t.Fatal(err)
	}
	if m := readMsg(t, ws); m["type"] != "hello" || m["interval"] == nil || m["hostname"] == nil {
		t.Fatal(m)
	}
	_ = ws.WriteJSON(map[string]any{"type": "subscribe", "entities": []any{map[string]any{"kind": "pid", "id": os.Getpid()}}})
	if m := readMsg(t, ws); m["type"] != "backfill" {
		t.Fatal(m)
	}
	tick := readMsg(t, ws)
	ents := tick["entities"].([]any)
	if tick["type"] != "tick" || ents[0].(map[string]any)["pid"] != float64(os.Getpid()) || tick["system"] == nil {
		t.Fatal(tick)
	}
	ws.Close()
	req, _ := http.NewRequest("POST", e.ts.URL+"/api/logout", nil)
	lr, _ := e.c.Do(req)
	lr.Body.Close()
	if r := e.get("/api/processes"); r.StatusCode != 401 {
		t.Fatal("after logout", r.StatusCode)
	}
}

func TestFormLogin(t *testing.T) {
	e := newEnv(t, true, nil)
	r, err := e.c.PostForm(e.ts.URL+"/api/login", url.Values{"username": {"admin"}, "password": {pw}})
	if err != nil || r.StatusCode != 200 {
		t.Fatal(err, r.StatusCode)
	}
}

func TestLoginRateLimitedAfter5Failures(t *testing.T) {
	e := newEnv(t, true, nil)
	for i := 0; i < 5; i++ {
		if r := e.login("bad", nil); r.StatusCode != 401 {
			t.Fatal(r.StatusCode)
		}
	}
	r := e.login(pw, nil) // even the right password is refused while locked out
	if ra, _ := strconv.Atoi(r.Header.Get("Retry-After")); r.StatusCode != 429 || ra <= 0 {
		t.Fatal(r.StatusCode, r.Header.Get("Retry-After"))
	}
}

func TestForwardedHeadersIgnoredWithoutTrustedProxy(t *testing.T) {
	e := newEnv(t, true, nil)
	for i := 0; i < 5; i++ { // spoofing X-Forwarded-For must not dodge the limiter
		e.login("bad", map[string]string{"X-Forwarded-For": "10.0.0." + strconv.Itoa(i)})
	}
	if r := e.login(pw, map[string]string{"X-Forwarded-For": "10.9.9.9"}); r.StatusCode != 429 {
		t.Fatal(r.StatusCode)
	}
	if r := e.login(pw, map[string]string{"X-Forwarded-Proto": "https"}); r.StatusCode != 429 {
		t.Fatal(r.StatusCode)
	}
}

func TestForwardedHeadersUsedWithTrustedProxy(t *testing.T) {
	e := newEnv(t, true, map[string]any{"trusted_proxy": true})
	for i := 0; i < 5; i++ {
		e.login("bad", map[string]string{"X-Forwarded-For": "10.0.0.1"})
	}
	if r := e.login(pw, map[string]string{"X-Forwarded-For": "10.0.0.1"}); r.StatusCode != 429 {
		t.Fatal(r.StatusCode)
	}
	r := e.login(pw, map[string]string{"X-Forwarded-For": "10.0.0.2", "X-Forwarded-Proto": "https"})
	if r.StatusCode != 200 || !strings.Contains(strings.ToLower(r.Header.Get("Set-Cookie")), "secure") {
		t.Fatal(r.StatusCode, r.Header.Get("Set-Cookie"))
	}
}

func TestBasePath(t *testing.T) {
	e := newEnv(t, true, map[string]any{"base_path": "/reswatch"})
	if r := e.get("/"); r.Header.Get("Location") != "/reswatch/" {
		t.Fatal(r.Header.Get("Location"))
	}
	if r := e.get("/reswatch"); r.Header.Get("Location") != "/reswatch/" {
		t.Fatal(r.Header.Get("Location"))
	}
	if r := e.get("/reswatch/api/processes"); r.StatusCode != 401 {
		t.Fatal(r.StatusCode)
	}
	r := e.login(pw, nil)
	if !strings.Contains(strings.ToLower(r.Header.Get("Set-Cookie")), "path=/reswatch") {
		t.Fatal(r.Header.Get("Set-Cookie"))
	}
	if r := e.get("/reswatch/api/processes"); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	if r := e.get("/reswatch/style.css"); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	if r := e.get("/reswatch/healthz"); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	if r := e.get("/elsewhere"); r.StatusCode != 404 {
		t.Fatal(r.StatusCode)
	}
}

func TestNoLoginOnLocalhostAndStaticFiles(t *testing.T) {
	e := newEnv(t, false, nil)
	var me map[string]any
	e.getJSON("/api/me", &me)
	if me["auth"] != false || me["user"] != "local" {
		t.Fatal(me)
	}
	if r := e.get("/login"); r.StatusCode != 303 || r.Header.Get("Location") != "/" {
		t.Fatal(r.StatusCode)
	}
	for path, ct := range map[string]string{"/": "text/html", "/index.html": "text/html", "/style.css": "text/css",
		"/app.js": "javascript", "/vendor/echarts.min.js": "javascript"} {
		r := e.get(path)
		if r.StatusCode != 200 || !strings.Contains(r.Header.Get("Content-Type"), ct) {
			t.Fatal(path, r.StatusCode, r.Header.Get("Content-Type"))
		}
		if r.Header.Get("X-Content-Type-Options") != "nosniff" || r.Header.Get("X-Frame-Options") != "DENY" {
			t.Fatal("security headers", path)
		}
	}
	if r := e.get("/nope.js"); r.StatusCode != 404 {
		t.Fatal(r.StatusCode)
	}
	if r := e.get("/healthz"); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	var meta map[string]any
	e.getJSON("/api/meta", &meta)
	if meta["interval"] != 1.0 || meta["auth"] != false || meta["gpu"] == nil {
		t.Fatal(meta)
	}
	var procs []map[string]any
	e.getJSON("/api/processes", &procs)
	if len(procs) < 3 {
		t.Fatal(len(procs))
	}
	for _, k := range []string{"pid", "ppid", "name", "user", "cpu", "rss", "mem", "threads", "status", "gpu", "gmem",
		"app", "app_name", "exe_key", "kernel", "system", "denied", "cmd"} {
		if _, ok := procs[0][k]; !ok {
			t.Fatal("process field missing", k)
		}
	}
	var apps []map[string]any
	e.getJSON("/api/apps", &apps)
	for _, k := range []string{"key", "name", "count", "cpu", "rss", "gpu", "gmem", "users", "pids", "system", "kernel"} {
		if _, ok := apps[0][k]; !ok {
			t.Fatal("app field missing", k)
		}
	}
	var d map[string]any
	if code := e.getJSON("/api/process/"+strconv.Itoa(os.Getpid()), &d); code != 200 || d["cmdline"] == nil {
		t.Fatal(code, d)
	}
	if code := e.getJSON("/api/process/4206649", &d); code != 404 || d["detail"] != "No such process" {
		t.Fatal(code, d)
	}
	if code := e.getJSON("/api/process/abc", nil); code != 422 {
		t.Fatal(code)
	}
	r, _ := e.c.Post(e.ts.URL+"/api/processes", "application/json", nil)
	if r.StatusCode != 405 {
		t.Fatal("POST to a GET route", r.StatusCode)
	}
}

func TestWSAcceptsGroupKinds(t *testing.T) {
	e := newEnv(t, true, nil)
	e.login(pw, nil)
	var procs []map[string]any
	e.getJSON("/api/processes", &procs)
	user, _ := procs[0]["user"].(string)
	if user == "" {
		user = "?"
	}
	ws, _, err := e.dial("/ws")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	readMsg(t, ws) // hello
	_ = ws.WriteJSON(map[string]any{"type": "subscribe", "entities": []any{
		map[string]any{"kind": "exe", "id": "python"}, map[string]any{"kind": "user", "id": user}, map[string]any{"kind": "bogus", "id": "x"}}})
	if m := readMsg(t, ws); m["type"] != "backfill" {
		t.Fatal(m)
	}
	tick := readMsg(t, ws)
	var ids []string
	for _, en := range tick["entities"].([]any) {
		ids = append(ids, en.(map[string]any)["id"].(string))
	}
	if strings.Join(ids, ",") != "exe:python,user:"+user {
		t.Fatal(ids)
	}
}

func TestWSSendsBackfillForNewSelectionsOnly(t *testing.T) {
	e := newEnv(t, true, nil)
	e.login(pw, nil)
	e.get("/api/processes") // make sure at least one snapshot exists
	ws, _, err := e.dial("/ws")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	readMsg(t, ws) // hello
	sub := map[string]any{"type": "subscribe", "entities": []any{map[string]any{"kind": "pid", "id": os.Getpid()}}}
	_ = ws.WriteJSON(sub)
	bf := readMsg(t, ws)
	ent := bf["entities"].([]any)[0].(map[string]any)
	if bf["type"] != "backfill" || ent["id"] != "pid:"+strconv.Itoa(os.Getpid()) {
		t.Fatal(bf)
	}
	for _, k := range []string{"ts", "cpu", "rss", "ior", "iow", "gpu", "gmem"} {
		if _, ok := ent[k]; !ok {
			t.Fatal("backfill missing", k)
		}
	}
	_ = ws.WriteJSON(sub) // same selection again: no second backfill
	if m := readMsg(t, ws); m["type"] != "tick" {
		t.Fatal(m["type"])
	}
}

func TestWSBadMessageClosesWith1003(t *testing.T) {
	e := newEnv(t, false, nil)
	ws, _, err := e.dial("/ws")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	readMsg(t, ws)
	_ = ws.WriteMessage(websocket.TextMessage, []byte("{not json"))
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if _, _, err := ws.ReadMessage(); err != nil {
			if ce, ok := err.(*websocket.CloseError); !ok || ce.Code != 1003 {
				t.Fatal(err)
			}
			return
		}
	}
}

func TestParseSubscribe(t *testing.T) {
	specs, every, ok, err := parseSubscribe([]byte(`{"type":"subscribe","children":true,"every":"5","entities":[{"kind":"pid","id":"12"},{"kind":"pid","id":-3},{"kind":"app","id":"chrome"},{"kind":"app","id":7}]}`))
	if err != nil || !ok || every != 5 || len(specs) != 2 || specs[0] != (monitor.Spec{Kind: "pid", ID: "12", PID: 12, Children: true}) ||
		specs[1] != (monitor.Spec{Kind: "app", ID: "chrome"}) {
		t.Fatal(specs, every, ok, err)
	}
	if _, every, _, _ := parseSubscribe([]byte(`{"type":"subscribe","every":500}`)); every != 60 {
		t.Fatal(every)
	}
	if _, _, ok, err := parseSubscribe([]byte(`{"type":"other"}`)); ok || err != nil {
		t.Fatal("non-subscribe messages are ignored")
	}
	if _, _, _, err := parseSubscribe([]byte(`{"type":"subscribe","every":"x"}`)); err == nil {
		t.Fatal("bad every must fail")
	}
	many := `{"type":"subscribe","entities":[` + strings.Repeat(`{"kind":"app","id":"a"},`, 20) + `{"kind":"app","id":"a"}]}`
	if specs, _, _, _ := parseSubscribe([]byte(many)); len(specs) != MaxSubs {
		t.Fatal(len(specs))
	}
}
