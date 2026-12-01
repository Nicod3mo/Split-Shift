package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
	"github.com/Nicod3mo/Split-Shift/app/internal/engine/enginetest"
)

// useFake swaps the core for the in-memory fake for one test.
func useFake(t *testing.T) {
	t.Helper()
	prev := openEngine
	openEngine = func(context.Context) (engine.Engine, func(), error) {
		return &enginetest.Fake{}, func() {}, nil
	}
	t.Cleanup(func() { openEngine = prev })
}

func cli(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = run(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestUsage(t *testing.T) {
	if code, _, stderr := cli(); code != 2 || !strings.Contains(stderr, "splitshift tui [FILE]") {
		t.Fatalf("no args: %d %q", code, stderr)
	}
	if code, stdout, _ := cli("help"); code != 0 || !strings.Contains(stdout, "splitshift serve") {
		t.Fatalf("help: %d", code)
	}
	if code, _, stderr := cli("frobnicate"); code != 2 || !strings.Contains(stderr, `unknown command "frobnicate"`) {
		t.Fatalf("unknown: %d %q", code, stderr)
	}
	if code, _, _ := cli("export", "--bogus"); code != 2 {
		t.Fatalf("bad flag: %d", code)
	}
}

func TestExportAndText(t *testing.T) {
	useFake(t)
	code, stdout, stderr := cli("export")
	if code != 0 || !strings.Contains(stdout, `"schema": "splitshift.replay.v1"`) || !strings.HasSuffix(stdout, "\n") {
		t.Fatalf("export to stdout: %d %q %q", code, stdout, stderr)
	}

	dir := t.TempDir()
	out := filepath.Join(dir, "replay.json")
	if code, _, stderr := cli("export", "--choose", "b", "-o", out); code != 0 || !strings.Contains(stderr, "wrote") {
		t.Fatalf("export -o: %d %q", code, stderr)
	}
	data, err := os.ReadFile(out)
	if err != nil || !json.Valid(data) || !bytes.Contains(data, []byte(`"choose": "B"`)) {
		t.Fatalf("exported file: %v %s", err, data)
	}

	code, text, _ := cli("text", out)
	if code != 0 || !strings.Contains(text, "status: needs_parts") || !strings.Contains(text, "Converged: yes") {
		t.Fatalf("text of the export: %d\n%s", code, text)
	}
	code, direct, _ := cli("text", "--choose", "B")
	if code != 0 || direct != text {
		t.Fatalf("text --choose B differs from the export's text:\n%s\nvs\n%s", direct, text)
	}
	if code, text, _ := cli("text"); code != 0 || !strings.Contains(text, "status: conflict, 2 concurrent values") {
		t.Fatalf("text of the seed: %d\n%s", code, text)
	}

	if code, _, stderr := cli("export", "--choose", "C"); code != 2 || !strings.Contains(stderr, "A or B") {
		t.Fatalf("bad choice: %d %q", code, stderr)
	}
	if code, _, stderr := cli("text", filepath.Join(dir, "missing.json")); code != 1 || stderr == "" {
		t.Fatalf("missing file: %d %q", code, stderr)
	}
	big := filepath.Join(dir, "big.json")
	_ = os.WriteFile(big, bytes.Repeat([]byte(" "), engine.MaxDocumentBytes+1), 0o644)
	if code, _, stderr := cli("text", big); code != 1 || !strings.Contains(stderr, "larger than") {
		t.Fatalf("big file: %d %q", code, stderr)
	}
	broken := filepath.Join(dir, "broken.json")
	_ = os.WriteFile(broken, []byte(`{"schema":"splitshift.fixture.v1"`), 0o644)
	if code, _, stderr := cli("export", "--fixture", broken); code != 1 || !strings.Contains(stderr, "invalid_json") {
		t.Fatalf("broken file: %d %q", code, stderr)
	}
	if code, _, _ := cli("text", "a.json", "b.json"); code != 1 {
		t.Fatalf("two files: %d", code)
	}
}

func TestMissingCoreIsReportedClearly(t *testing.T) {
	if os.Getenv(engine.EnvWasm) != "" || engine.Embedded() {
		t.Skip("a core is available")
	}
	code, _, stderr := cli("text")
	if code != 1 || !strings.Contains(stderr, engine.EnvWasm) {
		t.Fatalf("no core: %d %q", code, stderr)
	}
	if code, stdout, _ := cli("version"); code != 0 || !strings.Contains(stdout, "splitshift dev") || !strings.Contains(stdout, "core: unavailable") {
		t.Fatalf("version without core: %d %q", code, stdout)
	}
}

func TestHealthcheck(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ok.Close()
	t.Setenv("PORT", portOf(t, ok.URL))
	if code, _, stderr := cli("healthcheck"); code != 0 {
		t.Fatalf("healthy server: %d %q", code, stderr)
	}

	starting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"starting"}`))
	}))
	defer starting.Close()
	t.Setenv("PORT", portOf(t, starting.URL))
	if code, _, stderr := cli("healthcheck"); code != 1 || !strings.Contains(stderr, "503") {
		t.Fatalf("starting server: %d %q", code, stderr)
	}

	t.Setenv("PORT", "not-a-port")
	if code, _, _ := cli("healthcheck"); code != 1 {
		t.Fatalf("bad PORT: %d", code)
	}
}

func portOf(t *testing.T, url string) string {
	t.Helper()
	_, p, err := net.SplitHostPort(strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, p, _ := net.SplitHostPort(l.Addr().String())
	return p
}

// TestServeStartsAndStops runs the real serve command on a free port, waits
// for it to report healthy, uses the API once, then shuts it down.
func TestServeStartsAndStops(t *testing.T) {
	useFake(t)
	port := freePort(t)
	t.Setenv("PORT", port)
	t.Setenv("STATIC_DIR", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	var logs bytes.Buffer
	go func() { done <- run(ctx, []string{"serve"}, &bytes.Buffer{}, &logs) }()

	base := "http://127.0.0.1:" + port
	deadline := time.Now().Add(10 * time.Second)
	for {
		if code, _, _ := cli("healthcheck"); code == 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("serve never became healthy")
		}
		time.Sleep(20 * time.Millisecond)
	}
	res, err := http.Post(base+"/api/sessions", "application/json", strings.NewReader(`{"cols":80,"rows":24}`))
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		Session string `json:"session"`
		Count   int    `json:"count"`
	}
	_ = json.NewDecoder(res.Body).Decode(&created)
	res.Body.Close()
	if res.StatusCode != 200 || len(created.Session) != 32 || created.Count != 11 {
		t.Fatalf("create session through serve: %d %+v", res.StatusCode, created)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("serve exited %d", code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down")
	}
}

// TestRealExportAndText exercises export and text with the real core.
func TestRealExportAndText(t *testing.T) {
	if os.Getenv(engine.EnvWasm) == "" && !engine.Embedded() {
		t.Skip("real core not available: set SPLITSHIFT_CORE_WASM or build with -tags embedcore")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "splitshift-replay-WO-48213.json")
	if code, _, stderr := cli("export", "--fixture", filepath.Join("..", "..", "internal", "fixtures", "reverse.json"), "--choose", "B", "-o", out); code != 0 {
		t.Fatalf("export: %d %s", code, stderr)
	}
	code, text, stderr := cli("text", out)
	if code != 0 {
		t.Fatalf("text: %d %s", code, stderr)
	}
	for _, want := range []string{"Converged: yes", "status: needs_parts", "filter_code: F7", "replacement_count: 2", "Conflicts: none."} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	if code, stdout, _ := cli("version"); code != 0 || !strings.Contains(stdout, "core: splitshift-core") {
		t.Fatalf("version: %d %q", code, stdout)
	}
}
