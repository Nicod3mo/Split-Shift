package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
	"github.com/Nicod3mo/Split-Shift/app/internal/engine/enginetest"
	"github.com/Nicod3mo/Split-Shift/app/internal/fixtures"
	"github.com/Nicod3mo/Split-Shift/app/internal/safetext"
)

type response struct {
	Session    string            `json:"session"`
	Frame      string            `json:"frame"`
	Index      int               `json:"index"`
	Count      int               `json:"count"`
	Kind       string            `json:"kind"`
	Connection string            `json:"connection"`
	Converged  bool              `json:"converged"`
	Conflicts  []engine.Conflict `json:"conflicts"`
	Resolution *string           `json:"resolution"`
	View       string            `json:"view"`
	Text       string            `json:"text"`
	Error      *engine.Error     `json:"error"`
	Replay     json.RawMessage   `json:"replay"`

	status int
	raw    []byte
	header http.Header
}

type harness struct {
	t   *testing.T
	srv *Server
	ts  *httptest.Server
}

func newHarness(t *testing.T, cfg Config, eng engine.Engine) *harness {
	t.Helper()
	srv := New(cfg)
	if eng != nil {
		srv.SetEngine(eng, nil)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: srv, ts: ts}
}

func (h *harness) do(method, path, body string) response {
	h.t.Helper()
	req, err := http.NewRequest(method, h.ts.URL+path, strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := h.ts.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var r response
	_ = json.Unmarshal(raw, &r)
	r.status, r.raw, r.header = res.StatusCode, raw, res.Header
	return r
}

func (h *harness) create(body string) response {
	h.t.Helper()
	r := h.do("POST", "/api/sessions", body)
	if r.status != 200 {
		h.t.Fatalf("create session: %d %s", r.status, r.raw)
	}
	return r
}

func (h *harness) act(id, body string) response {
	h.t.Helper()
	r := h.do("POST", "/api/sessions/"+id+"/actions", body)
	if r.status != 200 {
		h.t.Fatalf("action %s: %d %s", body, r.status, r.raw)
	}
	checkFrame(h.t, r)
	return r
}

func checkFrame(t *testing.T, r response) {
	t.Helper()
	if err := safetext.VerifyFrame(r.Frame); err != nil {
		t.Fatalf("unsafe frame: %v", err)
	}
	if err := safetext.VerifyFrame(strings.ReplaceAll(r.Text, "\x1b", "")); err != nil || strings.ContainsRune(r.Text, '\x1b') {
		t.Fatalf("text contains control characters: %q", r.Text)
	}
}

func errCode(r response) string {
	var e struct {
		Error *engine.Error `json:"error"`
	}
	_ = json.Unmarshal(r.raw, &e)
	if e.Error == nil {
		return ""
	}
	return e.Error.Code
}

func doc(t *testing.T, name string) string {
	t.Helper()
	d, ok := fixtures.Get(name)
	if !ok {
		t.Fatal(name)
	}
	return string(d)
}

func TestHealth(t *testing.T) {
	h := newHarness(t, Config{}, nil)
	r := h.do("GET", "/healthz", "")
	if r.status != 503 || !strings.Contains(string(r.raw), `"starting"`) {
		t.Fatalf("before the engine: %d %s", r.status, r.raw)
	}
	h.srv.SetEngine(&enginetest.Fake{}, nil)
	r = h.do("GET", "/healthz", "")
	if r.status != 200 || strings.TrimSpace(string(r.raw)) != `{"status":"ok"}` {
		t.Fatalf("ready: %d %s", r.status, r.raw)
	}
	if r.header.Get("X-Content-Type-Options") != "nosniff" || r.header.Get("Referrer-Policy") != "no-referrer" || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("headers: %v", r.header)
	}
	if r := h.do("POST", "/healthz", ""); r.status != 405 {
		t.Fatalf("POST /healthz: %d", r.status)
	}
	if r := h.do("HEAD", "/healthz", ""); r.status != 200 {
		t.Fatalf("HEAD /healthz: %d", r.status)
	}

	broken := newHarness(t, Config{}, nil)
	broken.srv.SetEngine(nil, errors.New("no wasm"))
	if r := broken.do("GET", "/healthz", ""); r.status != 503 || !strings.Contains(string(r.raw), "unavailable") {
		t.Fatalf("broken engine: %d %s", r.status, r.raw)
	}
	if r := broken.do("POST", "/api/sessions", ""); r.status != 503 || errCode(r) != engine.CodeUnavailable {
		t.Fatalf("session without engine: %d %s", r.status, r.raw)
	}
}

func TestCreateSession(t *testing.T) {
	h := newHarness(t, Config{}, &enginetest.Fake{})
	r := h.create("")
	if !validID(r.Session) || r.Index != 0 || r.Count != 11 || r.Kind != engine.KindBase || r.Connection != engine.ConnConnected {
		t.Fatalf("new session: %+v", r)
	}
	if r.Resolution != nil || r.Error != nil || r.View != "lanes" || r.Conflicts == nil || len(r.Conflicts) != 0 {
		t.Fatalf("new session state: %s", r.raw)
	}
	if !strings.Contains(r.Text, "Converged: yes") || !strings.Contains(r.Frame, "step 0/10") {
		t.Fatalf("new session text/frame:\n%s\n%s", r.Text, r.Frame)
	}
	if r.header.Get("Cache-Control") != "no-store" || !strings.HasPrefix(r.header.Get("Content-Type"), "application/json") {
		t.Fatalf("headers: %v", r.header)
	}
	checkFrame(t, r)

	small := h.create(`{"cols":60,"rows":20}`)
	assertFits(t, small.Frame, 60, 20)
	h.create(`{"rows":40}`)
	for _, body := range []string{`{"cols":10}`, `{"cols":60,"rows":500}`, `{"x":1}`, `[1]`, `{"cols":"80"}`, `{"cols":80.5}`, `{} {}`, `null`} {
		if r := h.do("POST", "/api/sessions", body); r.status != 400 || errCode(r) != "invalid_request" {
			t.Errorf("create %s: %d %s", body, r.status, r.raw)
		}
	}
}

func assertFits(t *testing.T, frame string, w, h int) {
	t.Helper()
	lines := strings.Split(frame, "\n")
	if len(lines) > h {
		t.Fatalf("%d lines for %d rows", len(lines), h)
	}
	for _, l := range lines {
		if ansi.StringWidth(l) > w {
			t.Fatalf("line wider than %d: %q", w, ansi.Strip(l))
		}
	}
}

func TestEveryActionType(t *testing.T) {
	h := newHarness(t, Config{}, &enginetest.Fake{})
	id := h.create("").Session
	seedText := h.act(id, `{"type":"next"}`).Text

	steps := []struct {
		body  string
		check func(r response) bool
	}{
		{`{"type":"next"}`, func(r response) bool { return r.Index == 2 }},
		{`{"type":"prev"}`, func(r response) bool { return r.Index == 1 }},
		{`{"type":"last"}`, func(r response) bool { return r.Index == 10 && r.Kind == engine.KindSummary }},
		{`{"type":"first"}`, func(r response) bool { return r.Index == 0 }},
		{`{"type":"seek","index":4}`, func(r response) bool { return r.Index == 4 }},
		{`{"type":"seek","index":999}`, func(r response) bool { return r.Index == 10 }},
		{`{"type":"seek","index":-2}`, func(r response) bool { return r.Index == 0 }},
		{`{"type":"resolve","choose":"B"}`, func(r response) bool {
			return r.Resolution != nil && *r.Resolution == "B" && r.Count == 14 && r.Index == 0 &&
				strings.Contains(r.Text, "status: needs_parts")
		}},
		{`{"type":"last"}`, func(r response) bool { return r.Index == 13 && r.Converged && len(r.Conflicts) == 0 }},
		{`{"type":"clear_resolution"}`, func(r response) bool { return r.Resolution == nil && r.Count == 11 }},
		{`{"type":"view","mode":"text"}`, func(r response) bool {
			return r.View == "text" && !strings.ContainsRune(r.Frame, '\x1b') && strings.Contains(r.Frame, "status: conflict")
		}},
		{`{"type":"view","mode":"lanes"}`, func(r response) bool { return r.View == "lanes" && strings.Contains(r.Frame, "╭") }},
		{`{"type":"resize","cols":60,"rows":20}`, func(r response) bool {
			lines := strings.Split(r.Frame, "\n")
			return len(lines) <= 20 && ansi.StringWidth(lines[0]) <= 60
		}},
		{`{"type":"load","document":` + doc(t, "reverse") + `}`, func(r response) bool {
			return r.Index == r.Count-1 && r.Text == seedText && r.Error == nil
		}},
		{`{"type":"export"}`, func(r response) bool {
			return strings.Contains(string(r.Replay), `"schema":"splitshift.replay.v1"`)
		}},
		{`{"type":"reset"}`, func(r response) bool { return r.Index == 0 && r.Resolution == nil && r.Replay == nil }},
	}
	for _, s := range steps {
		r := h.act(id, s.body)
		if !s.check(r) {
			t.Fatalf("%s -> %s", s.body, r.raw)
		}
		if s.body != `{"type":"export"}` && r.Replay != nil {
			t.Fatalf("%s returned a replay", s.body)
		}
	}
}

func TestClosedActionSetRejectsEverythingElse(t *testing.T) {
	h := newHarness(t, Config{}, &enginetest.Fake{})
	id := h.create("").Session
	bad := []string{
		`{"type":"shell","command":"id"}`,
		`{"type":"NEXT"}`,
		`{"type":"next","index":1}`,
		`{"type":"next","Type":"next"}`,
		`{"type":"seek"}`,
		`{"type":"seek","index":"3"}`,
		`{"type":"seek","index":1.5}`,
		`{"type":"seek","index":1e2}`,
		`{"type":"seek","index":99999999999}`,
		`{"type":"resolve"}`,
		`{"type":"resolve","choose":"C"}`,
		`{"type":"resolve","choose":"b"}`,
		`{"type":"view","mode":"html"}`,
		`{"type":"resize","cols":39,"rows":30}`,
		`{"type":"resize","cols":100,"rows":121}`,
		`{"type":"resize","cols":100}`,
		`{"type":"load","document":"{}"}`,
		`{"type":"load","document":[1]}`,
		`{"type":"load"}`,
		`{"type":"export","replay":{}}`,
		`{"type":7}`,
		`{"kind":"next"}`,
		`[{"type":"next"}]`,
		`"next"`,
		`null`,
		``,
		`{"type":"next"} {"type":"next"}`,
		`{"type":"next"`,
	}
	for _, body := range bad {
		r := h.do("POST", "/api/sessions/"+id+"/actions", body)
		if r.status != 400 || errCode(r) != "invalid_action" {
			t.Errorf("%q -> %d %s", body, r.status, r.raw)
		}
	}
	if r := h.act(id, `{"type":"next"}`); r.Index != 1 {
		t.Fatalf("rejected actions changed the session: %+v", r)
	}
}

func TestSessionsAreIsolated(t *testing.T) {
	h := newHarness(t, Config{}, &enginetest.Fake{})
	a, b := h.create("").Session, h.create("").Session
	if a == b {
		t.Fatal("session ids collide")
	}
	h.act(a, `{"type":"seek","index":3}`)
	h.act(a, `{"type":"resolve","choose":"A"}`)
	rb := h.act(b, `{"type":"next"}`)
	if rb.Index != 1 || rb.Resolution != nil {
		t.Fatalf("session b sees a's state: %s", rb.raw)
	}
	h.act(b, `{"type":"load","document":`+doc(t, "duplicate")+`}`)
	ra := h.act(a, `{"type":"first"}`)
	if ra.Resolution == nil || *ra.Resolution != "A" || ra.Count != 14 {
		t.Fatalf("session a changed after b loaded: %s", ra.raw)
	}
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestSessionTTLAndEviction(t *testing.T) {
	clk := &clock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	h := newHarness(t, Config{Now: clk.Now, TTL: 30 * time.Minute, MaxSessions: 3}, &enginetest.Fake{})
	s1 := h.create("").Session
	clk.advance(29 * time.Minute)
	h.act(s1, `{"type":"next"}`) // still alive, and refreshed
	clk.advance(29 * time.Minute)
	h.act(s1, `{"type":"next"}`)
	clk.advance(31 * time.Minute)
	if r := h.do("POST", "/api/sessions/"+s1+"/actions", `{"type":"next"}`); r.status != 404 || errCode(r) != "unknown_session" {
		t.Fatalf("expired session: %d %s", r.status, r.raw)
	}

	a := h.create("").Session
	clk.advance(time.Minute)
	b := h.create("").Session
	clk.advance(time.Minute)
	c := h.create("").Session
	clk.advance(time.Minute)
	h.act(a, `{"type":"next"}`) // a is now the most recently used
	d := h.create("").Session   // full: evicts b, the least recently used
	if r := h.do("POST", "/api/sessions/"+b+"/actions", `{"type":"next"}`); r.status != 404 {
		t.Fatalf("evicted session still answers: %d", r.status)
	}
	for _, id := range []string{a, c, d} {
		h.act(id, `{"type":"next"}`)
	}
	if n := h.srv.Sessions(); n != 3 {
		t.Fatalf("live sessions = %d, want 3", n)
	}
	clk.advance(31 * time.Minute)
	if n := h.srv.Sweep(); n != 3 || h.srv.Sessions() != 0 {
		t.Fatalf("sweep dropped %d, %d left", n, h.srv.Sessions())
	}
}

func TestBodyAndDocumentLimits(t *testing.T) {
	h := newHarness(t, Config{}, &enginetest.Fake{})
	id := h.create("").Session
	huge := `{"type":"load","document":{"schema":"` + strings.Repeat("x", MaxBodyBytes) + `"}}`
	if r := h.do("POST", "/api/sessions/"+id+"/actions", huge); r.status != 413 || errCode(r) != "too_large" {
		t.Fatalf("huge action: %d %s", r.status, r.raw)
	}
	if r := h.do("POST", "/api/sessions", `{"cols":80,"pad":"`+strings.Repeat("x", MaxBodyBytes)+`"}`); r.status != 413 {
		t.Fatalf("huge create: %d", r.status)
	}
	bigDoc := `{"type":"load","document":{"schema":"` + strings.Repeat("x", engine.MaxDocumentBytes) + `"}}`
	if r := h.do("POST", "/api/sessions/"+id+"/actions", bigDoc); r.status != 413 || errCode(r) != "too_large" {
		t.Fatalf("document over 256 KiB: %d %s", r.status, r.raw)
	}
	h.act(id, `{"type":"next"}`) // the session survives
}

func TestUnknownSessionsAndRoutes(t *testing.T) {
	h := newHarness(t, Config{}, &enginetest.Fake{})
	id := h.create("").Session
	cases := []struct {
		method, path, code string
		status             int
	}{
		{"POST", "/api/sessions/00000000000000000000000000000000/actions", "unknown_session", 404},
		{"POST", "/api/sessions/not-a-session/actions", "unknown_session", 404},
		{"POST", "/api/sessions/" + strings.ToUpper(id) + "/actions", "unknown_session", 404},
		{"POST", "/api/nope", "not_found", 404},
		{"POST", "/api/sessions/" + id, "not_found", 404},
		{"GET", "/api/sessions", "method_not_allowed", 405},
		{"GET", "/api/sessions/" + id + "/actions", "method_not_allowed", 405},
		{"DELETE", "/api/sessions/" + id + "/actions", "method_not_allowed", 405},
	}
	for _, c := range cases {
		r := h.do(c.method, c.path, `{"type":"next"}`)
		if r.status != c.status || errCode(r) != c.code {
			t.Errorf("%s %s -> %d %s", c.method, c.path, r.status, r.raw)
		}
		if r.header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s: no Cache-Control", c.method, c.path)
		}
	}
}

func TestFramesAreSanitised(t *testing.T) {
	evil := "\x1b]0;owned\x07\x1b[2J\x1b[?1049h\x1bc" + string(rune(0x9b)) + "6n" + string(rune(0x202e))
	fake := &enginetest.Fake{Hook: func(r *engine.Result) {
		for i := range r.Frames {
			r.Frames[i].Title = evil + r.Frames[i].Title
			r.Frames[i].Detail = evil
			for d, rep := range r.Frames[i].Replicas {
				rep.Label = evil
				for j := range rep.WorkOrder {
					raw, _ := json.Marshal(evil)
					rep.WorkOrder[j].Value = raw
					for k := range rep.WorkOrder[j].Values {
						rep.WorkOrder[j].Values[k].Value = raw
					}
				}
				r.Frames[i].Replicas[d] = rep
			}
		}
	}}
	h := newHarness(t, Config{}, fake)
	r := h.create("")
	checkFrame(t, r)
	for _, body := range []string{`{"type":"last"}`, `{"type":"view","mode":"text"}`, `{"type":"resolve","choose":"B"}`} {
		r := h.act(r.Session, body)
		if strings.Contains(r.Frame, "\x1b]") || strings.Contains(r.Frame, "\x1bc") || strings.Contains(r.Frame, "\x1b[2J") {
			t.Fatalf("%s: control sequence reached the frame", body)
		}
	}
}

func TestEngineErrorsAreRenderedWithTheFrame(t *testing.T) {
	fake := &enginetest.Fake{}
	h := newHarness(t, Config{}, fake)
	id := h.create("").Session
	r := h.act(id, `{"type":"load","document":{"schema":"splitshift.fixture.v1","bogus":1}}`)
	if r.Error == nil || r.Error.Code != engine.CodeInvalidFixture || r.Frame == "" || r.Count != 11 {
		t.Fatalf("invalid fixture: %s", r.raw)
	}
	noConflict := strings.Replace(doc(t, "reconnect"), `"set": { "status": "needs_parts" }`, `"set": { "technician": "R. Ortiz" }`, 1)
	h.act(id, `{"type":"load","document":`+noConflict+`}`)
	if r := h.act(id, `{"type":"resolve","choose":"B"}`); r.Error == nil || r.Error.Code != engine.CodeNoConflict {
		t.Fatalf("no conflict: %s", r.raw)
	}
	tampered := strings.Replace(string(h.act(id, `{"type":"export"}`).Replay), `"converged":true`, `"converged":false`, 1)
	if r := h.act(id, `{"type":"load","document":`+tampered+`}`); r.Error == nil || r.Error.Code != engine.CodeReplayMismatch {
		t.Fatalf("tampered replay: %s", r.raw)
	}
	fake.FailWith = &engine.Error{Code: engine.CodeInternal, Message: "panicked at /home/build/secret.rs:12"}
	r = h.act(id, `{"type":"reset"}`)
	if r.Error == nil || r.Error.Code != engine.CodeInternal || strings.Contains(string(r.raw), "secret") {
		t.Fatalf("internal error leaked details: %s", r.raw)
	}
}

func TestExportThenLoadInANewSession(t *testing.T) {
	h := newHarness(t, Config{}, &enginetest.Fake{})
	first := h.create("").Session
	h.act(first, `{"type":"resolve","choose":"B"}`)
	exp := h.act(first, `{"type":"export"}`)
	var replay struct {
		Schema     string             `json:"schema"`
		Resolution *engine.Resolution `json:"resolution"`
	}
	if err := json.Unmarshal(exp.Replay, &replay); err != nil || replay.Schema != engine.ReplaySchema || replay.Resolution.Choose != "B" {
		t.Fatalf("replay: %s (%v)", exp.Replay, err)
	}
	second := h.create("").Session
	loaded := h.act(second, `{"type":"load","document":`+string(exp.Replay)+`}`)
	if loaded.Text != exp.Text || loaded.Resolution == nil || *loaded.Resolution != "B" || !loaded.Converged || loaded.Count != exp.Count {
		t.Fatalf("loaded replay differs:\n%s\nvs\n%s", loaded.raw, exp.raw)
	}
}

func TestStaticFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("index.html", "<!doctype html><title>Split Shift</title>")
	write("assets/app.js", "console.log(1)")
	write("assets/app.css", "body{}")
	write(".env", "SECRET=1")
	secret := filepath.Join(filepath.Dir(dir), "secret.txt")
	_ = os.WriteFile(secret, []byte("outside"), 0o644)
	t.Cleanup(func() { _ = os.Remove(secret) })

	h := newHarness(t, Config{StaticDir: dir}, &enginetest.Fake{})
	get := func(path string) (int, string, http.Header) {
		res, err := h.ts.Client().Get(h.ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b), res.Header
	}
	code, body, hdr := get("/")
	if code != 200 || !strings.Contains(body, "Split Shift") || !strings.HasPrefix(hdr.Get("Content-Type"), "text/html") || hdr.Get("Cache-Control") != "no-cache" {
		t.Fatalf("/ -> %d %q %v", code, body, hdr)
	}
	if hdr.Get("X-Content-Type-Options") != "nosniff" || hdr.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("static headers: %v", hdr)
	}
	if code, _, hdr := get("/assets/app.js"); code != 200 || !strings.HasPrefix(hdr.Get("Content-Type"), "text/javascript") {
		t.Fatalf("app.js -> %d %v", code, hdr.Get("Content-Type"))
	}
	if code, _, hdr := get("/assets/app.css"); code != 200 || !strings.HasPrefix(hdr.Get("Content-Type"), "text/css") {
		t.Fatalf("app.css -> %d %v", code, hdr.Get("Content-Type"))
	}
	if code, body, _ := get("/replay/42"); code != 200 || !strings.Contains(body, "Split Shift") {
		t.Fatalf("SPA fallback -> %d", code)
	}
	for _, p := range []string{"/assets/missing.js", "/.env", "/../secret.txt", "/%2e%2e/secret.txt", "/assets/../../secret.txt"} {
		if code, body, _ := get(p); strings.Contains(body, "outside") || strings.Contains(body, "SECRET") || (code == 200 && !strings.Contains(body, "Split Shift")) {
			t.Errorf("%s -> %d %q", p, code, body)
		}
	}
	if code, _, _ := get("/assets/missing.js"); code != 404 {
		t.Errorf("missing asset -> %d", code)
	}

	none := newHarness(t, Config{}, &enginetest.Fake{})
	res, err := none.ts.Client().Get(none.ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatalf("no STATIC_DIR -> %d", res.StatusCode)
	}
}

func TestNewSessionsWaitForTheEngine(t *testing.T) {
	h := newHarness(t, Config{}, nil)
	done := make(chan response, 1)
	go func() { done <- h.do("POST", "/api/sessions", "") }()
	time.Sleep(50 * time.Millisecond) // let the request start waiting
	h.srv.SetEngine(&enginetest.Fake{}, nil)
	select {
	case r := <-done:
		if r.status != 200 {
			t.Fatalf("session after startup: %d %s", r.status, r.raw)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("request never finished")
	}
	h.srv.SetEngine(nil, errors.New("ignored")) // only the first call counts
	if r := h.do("GET", "/healthz", ""); r.status != 200 {
		t.Fatalf("second SetEngine changed health: %d", r.status)
	}
}

func TestConcurrentRequests(t *testing.T) {
	h := newHarness(t, Config{}, &enginetest.Fake{})
	ids := []string{h.create("").Session, h.create("").Session}
	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for i := range 32 {
		wg.Go(func() {
			id := ids[i%2]
			body := []string{`{"type":"next"}`, `{"type":"resolve","choose":"B"}`, `{"type":"view","mode":"text"}`, `{"type":"export"}`}[i%4]
			req, _ := http.NewRequest("POST", h.ts.URL+"/api/sessions/"+id+"/actions", bytes.NewBufferString(body))
			res, err := h.ts.Client().Do(req)
			if err != nil {
				errs <- err.Error()
				return
			}
			res.Body.Close()
			if res.StatusCode != 200 {
				errs <- fmt.Sprintf("%s -> %d", body, res.StatusCode)
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}
