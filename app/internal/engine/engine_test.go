package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func compile(t *testing.T, wasm []byte, cfg Config) *Core {
	t.Helper()
	c, err := Compile(context.Background(), wasm, "test module", cfg)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func wantCode(t *testing.T, err error, code string) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error = %v (%T), want code %s", err, err, code)
	}
	if e.Code != code {
		t.Fatalf("error code = %s (%s), want %s", e.Code, e.Message, code)
	}
	return e
}

const okResponse = `{"ok":true,"frames":[{"index":0,"kind":"base","title":"Base","detail":"d","connection":"connected","event":null,
"replicas":{"A":{"label":"Tablet","heads":["aa"],"changes":["base"],"queued":[],"work_order":[{"key":"id","value":"WO-1","values":[{"value":"WO-1","device":"base","op":"1@d0"}]}]},
"B":{"label":"Console","heads":["aa"],"changes":["base"],"queued":[],"work_order":[{"key":"id","value":"WO-1","values":[{"value":"WO-1","device":"base","op":"1@d0"}]}]}},
"conflicts":[],"converged":true}],"final":{"converged":true},"export":{"schema":"splitshift.replay.v1","fixture":{"title":"T","work_order":{"id":"WO-1"}},"resolution":null}}`

func TestExecPassesStdinAndCollectsStdout(t *testing.T) {
	c := compile(t, echoModule(), Config{})
	in := []byte(`{"command":"selftest","note":"echo me"}`)
	out, err := c.exec(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.stdout, in) || out.code != 0 {
		t.Fatalf("stdout = %q (exit %d), want %q", out.stdout, out.code, in)
	}
}

func TestRequestsFollowTheProtocol(t *testing.T) {
	fx := []byte(`{ "schema": "splitshift.fixture.v1" }`)
	cases := []struct {
		got  func() ([]byte, error)
		want string
	}{
		{func() ([]byte, error) { return replayRequest(fx, "") }, `{"command":"replay","fixture":{"schema":"splitshift.fixture.v1"},"resolution":null}`},
		{func() ([]byte, error) { return replayRequest(fx, "B") }, `{"command":"replay","fixture":{"schema":"splitshift.fixture.v1"},"resolution":{"choose":"B"}}`},
		{func() ([]byte, error) { return loadRequest([]byte(`{"schema":"splitshift.replay.v1"}`)) }, `{"command":"replay","replay":{"schema":"splitshift.replay.v1"}}`},
	}
	for _, tc := range cases {
		got, err := tc.got()
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("request = %s, want %s", got, tc.want)
		}
	}
	// The echo module proves the request reaches the core unchanged.
	c := compile(t, echoModule(), Config{})
	req, _ := replayRequest(fx, "A")
	out, err := c.exec(context.Background(), req)
	if err != nil || !bytes.Equal(out.stdout, req) {
		t.Fatalf("echo = %q, %v", out.stdout, err)
	}
	if _, err := replayRequest(fx, "C"); err == nil {
		t.Fatal("resolution C must be rejected")
	}
	wantCode(t, func() error { _, err := replayRequest([]byte(`{`), ""); return err }(), CodeInvalidJSON)
}

func TestReplayDecodesSuccess(t *testing.T) {
	c := compile(t, writerModule(okResponse, 0), Config{})
	res, err := c.Replay(context.Background(), []byte(`{}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Frames) != 1 || res.Frames[0].Replicas["B"].Label != "Console" || !res.Last().Converged {
		t.Fatalf("decoded %+v", res.Frames)
	}
	meta, err := ParseReplayMeta(res.Export)
	if err != nil || meta.WorkOrderID != "WO-1" || meta.Title != "T" || meta.Resolution != nil {
		t.Fatalf("meta = %+v, %v", meta, err)
	}
}

func TestCoreErrorsKeepTheirCode(t *testing.T) {
	c := compile(t, writerModule(`{"ok":false,"error":{"code":"invalid_fixture","message":"edits[0].device must be A or B"}}`, 2), Config{})
	_, err := c.Replay(context.Background(), []byte(`{}`), "")
	e := wantCode(t, err, CodeInvalidFixture)
	if !strings.Contains(e.Message, "edits[0]") {
		t.Fatalf("message = %q", e.Message)
	}
}

func TestInternalFailures(t *testing.T) {
	t.Run("exit 1 without JSON", func(t *testing.T) {
		c := compile(t, writerModule("thread main panicked", 1), Config{})
		_, err := c.Load(context.Background(), []byte(`{}`))
		e := wantCode(t, err, CodeInternal)
		if !strings.Contains(e.Message, "exit 1") {
			t.Fatalf("message = %q", e.Message)
		}
	})
	t.Run("no output", func(t *testing.T) {
		c := compile(t, emptyModule(), Config{})
		_, err := c.Replay(context.Background(), []byte(`{}`), "")
		wantCode(t, err, CodeInternal)
	})
	t.Run("ok without frames", func(t *testing.T) {
		c := compile(t, writerModule(`{"ok":true,"frames":[],"final":{},"export":{}}`, 0), Config{})
		_, err := c.Replay(context.Background(), []byte(`{}`), "")
		wantCode(t, err, CodeInternal)
	})
}

func TestTimeout(t *testing.T) {
	c := compile(t, loopModule(), Config{Timeout: 150 * time.Millisecond})
	start := time.Now()
	_, err := c.Replay(context.Background(), []byte(`{}`), "")
	wantCode(t, err, CodeTimeout)
	if time.Since(start) > 5*time.Second {
		t.Fatalf("timeout took %v", time.Since(start))
	}
}

func TestInputLimits(t *testing.T) {
	c := compile(t, echoModule(), Config{})
	big := []byte(`{"pad":"` + strings.Repeat("x", MaxDocumentBytes) + `"}`)
	_, err := c.Replay(context.Background(), big, "")
	wantCode(t, err, CodeTooLarge)
	_, err = c.Load(context.Background(), big)
	wantCode(t, err, CodeTooLarge)
	_, err = c.exec(context.Background(), make([]byte, MaxInputBytes+1))
	wantCode(t, err, CodeTooLarge)
}

func TestConcurrentCalls(t *testing.T) {
	c := compile(t, writerModule(okResponse, 0), Config{Concurrency: 3})
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Go(func() {
			if _, err := c.Replay(context.Background(), []byte(`{}`), ""); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestSelftestParsing(t *testing.T) {
	pass := compile(t, writerModule(`{"ok":true,"checks":[{"name":"both_edits_survive","passed":true,"detail":"ok"}]}`, 0), Config{})
	checks, err := pass.Selftest(context.Background())
	if err != nil || len(checks) != 1 || !checks[0].Passed {
		t.Fatalf("checks = %+v, %v", checks, err)
	}
	fail := compile(t, writerModule(`{"ok":false,"checks":[{"name":"a","passed":true},{"name":"converges","passed":false,"detail":"no"}]}`, 1), Config{})
	checks, err = fail.Selftest(context.Background())
	if err == nil || len(checks) != 2 || !strings.Contains(err.Error(), "converges") {
		t.Fatalf("checks = %+v, %v", checks, err)
	}
}

func TestVersion(t *testing.T) {
	c := compile(t, writerModule("splitshift-core 0.1.0\n", 0), Config{})
	v, err := c.Version(context.Background())
	if err != nil || v != "splitshift-core 0.1.0" {
		t.Fatalf("version = %q, %v", v, err)
	}
}

func TestLocateWasm(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "core.wasm")
	if err := os.WriteFile(good, emptyModule(), 0o644); err != nil {
		t.Fatal(err)
	}
	notWasm := filepath.Join(dir, "core.txt")
	if err := os.WriteFile(notWasm, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv(EnvWasm, good)
	wasm, src, err := LocateWasm()
	if err != nil || src != good || !bytes.Equal(wasm, emptyModule()) {
		t.Fatalf("env source: %q %v", src, err)
	}
	if c, err := NewWithConfig(context.Background(), Config{}); err != nil {
		t.Fatalf("New with env wasm: %v", err)
	} else {
		_ = c.Close(context.Background())
	}

	t.Setenv(EnvWasm, filepath.Join(dir, "missing.wasm"))
	if _, _, err := LocateWasm(); err == nil || !strings.Contains(err.Error(), EnvWasm) {
		t.Fatalf("missing env file: %v", err)
	}
	t.Setenv(EnvWasm, notWasm)
	if _, _, err := LocateWasm(); err == nil || !strings.Contains(err.Error(), "not a WebAssembly module") {
		t.Fatalf("non-wasm env file: %v", err)
	}

	t.Setenv(EnvWasm, "")
	if Embedded() {
		if _, src, err := LocateWasm(); err != nil || src != "embedded core" {
			t.Fatalf("embedded: %q %v", src, err)
		}
		return
	}
	if _, _, err := LocateWasm(); !errors.Is(err, ErrNoWasm) {
		t.Fatalf("no source: %v, want ErrNoWasm", err)
	}
	if _, err := New(context.Background()); !errors.Is(err, ErrNoWasm) {
		t.Fatalf("New without wasm: %v, want ErrNoWasm", err)
	}
}

func TestCompileRejectsGarbage(t *testing.T) {
	if _, err := Compile(context.Background(), []byte("\x00asm\x01\x00\x00\x00\xff"), "bad", Config{}); err == nil {
		t.Fatal("garbage module compiled")
	}
}

// recorder is an Engine that records how Run routed a document.
type recorder struct {
	calls []string
	res   *Result
}

func (r *recorder) Replay(_ context.Context, fixture []byte, choose string) (*Result, error) {
	r.calls = append(r.calls, "replay:"+choose+":"+string(fixture))
	return r.res, nil
}

func (r *recorder) Load(_ context.Context, replay []byte) (*Result, error) {
	r.calls = append(r.calls, "load")
	return r.res, nil
}

func TestRunRoutesBySchema(t *testing.T) {
	export := `{"schema":"splitshift.replay.v1","fixture":{"schema":"splitshift.fixture.v1","title":"T","work_order":{"id":7}},"resolution":{"choose":"A","keys":["status"],"change":"R1"}}`
	rec := &recorder{res: &Result{Export: json.RawMessage(export)}}
	ctx := context.Background()

	if _, err := Run(ctx, rec, []byte(`{"schema":"splitshift.fixture.v1"}`), "B"); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, rec, []byte(export), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, rec, []byte(export), "B"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`replay:B:{"schema":"splitshift.fixture.v1"}`,
		"load",
		"load",
		`replay:B:{"schema":"splitshift.fixture.v1","title":"T","work_order":{"id":7}}`,
	}
	if strings.Join(rec.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(rec.calls, "\n"), strings.Join(want, "\n"))
	}
	for doc, code := range map[string]string{
		`[1,2]`:  CodeInvalidJSON,
		`"text"`: CodeInvalidJSON,
		`{"a":`:  CodeInvalidJSON,
		``:       CodeInvalidJSON,
		`{"pad":"` + strings.Repeat("x", MaxDocumentBytes) + `"}`: CodeTooLarge,
	} {
		_, err := Run(ctx, rec, []byte(doc), "")
		wantCode(t, err, code)
	}
	meta, err := ParseReplayMeta(json.RawMessage(export))
	if err != nil || meta.WorkOrderID != "7" || meta.Resolution == nil || meta.Resolution.Choose != "A" {
		t.Fatalf("meta = %+v, %v", meta, err)
	}
	if _, err := ParseReplayMeta(json.RawMessage(`{"fixture":null}`)); err == nil {
		t.Fatal("export without fixture accepted")
	}
}

func TestFormatValue(t *testing.T) {
	cases := map[string]string{
		`"F7"`: "F7", `2`: "2", `2.5`: "2.5", `true`: "true", `null`: "null", `""`: `""`, ``: "null",
		`"a\nb"`: "a\nb",
	}
	for in, want := range cases {
		if got := FormatValue(json.RawMessage(in)); got != want {
			t.Errorf("FormatValue(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestAsError(t *testing.T) {
	if AsError(nil) != nil {
		t.Fatal("nil error must stay nil")
	}
	if e := AsError(errors.New("boom")); e.Code != CodeInternal {
		t.Fatalf("plain error -> %+v", e)
	}
	wrapped := errors.Join(errors.New("ctx"), &Error{Code: CodeNoConflict, Message: "m"})
	if e := AsError(wrapped); e.Code != CodeNoConflict {
		t.Fatalf("wrapped error -> %+v", e)
	}
}
