package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

const (
	// DefaultTimeout bounds one core run.
	DefaultTimeout = 10 * time.Second
	// DefaultConcurrency bounds simultaneous core runs.
	DefaultConcurrency = 4
	// memoryLimitPages caps the module's linear memory at 256 MiB.
	memoryLimitPages = 256 << 20 >> 16
	maxStdoutBytes   = 64 << 20
	maxStderrBytes   = 16 << 10
	programName      = "splitshift-core"
)

// Config tunes a Core. Zero values select the defaults.
type Config struct {
	Timeout     time.Duration
	Concurrency int
}

// Core runs the compiled core module. The module is compiled once; every call
// instantiates it afresh with its own stdin and stdout, so calls are isolated
// and safe to make concurrently.
type Core struct {
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	source   string
	timeout  time.Duration
	slots    chan struct{}
}

var _ Engine = (*Core)(nil)

// New locates the core wasm (see LocateWasm), compiles it and returns a Core.
func New(ctx context.Context) (*Core, error) {
	return NewWithConfig(ctx, Config{})
}

// NewWithConfig is New with explicit settings.
func NewWithConfig(ctx context.Context, cfg Config) (*Core, error) {
	wasm, source, err := LocateWasm()
	if err != nil {
		return nil, err
	}
	return Compile(ctx, wasm, source, cfg)
}

// Compile compiles wasm (a WASI preview1 command) into a Core. source
// describes where the bytes came from, for messages.
func Compile(ctx context.Context, wasm []byte, source string, cfg Config) (*Core, error) {
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = DefaultConcurrency
	}
	rc := wazero.NewRuntimeConfig().
		WithMemoryLimitPages(memoryLimitPages).
		WithCloseOnContextDone(true)
	rt := wazero.NewRuntimeWithConfig(ctx, rc)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("instantiate WASI: %w", err)
	}
	compiled, err := rt.CompileModule(ctx, wasm)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("compile core wasm from %s: %w", source, err)
	}
	return &Core{
		runtime:  rt,
		compiled: compiled,
		source:   source,
		timeout:  cfg.Timeout,
		slots:    make(chan struct{}, cfg.Concurrency),
	}, nil
}

// Source describes where the wasm came from.
func (c *Core) Source() string { return c.source }

// Close releases the compiled module and runtime.
func (c *Core) Close(ctx context.Context) error { return c.runtime.Close(ctx) }

// Replay runs a fixture with an optional resolution ("", "A" or "B").
func (c *Core) Replay(ctx context.Context, fixture []byte, choose string) (*Result, error) {
	req, err := replayRequest(fixture, choose)
	if err != nil {
		return nil, err
	}
	return c.call(ctx, req)
}

// Load re-runs and verifies an exported replay.
func (c *Core) Load(ctx context.Context, replay []byte) (*Result, error) {
	req, err := loadRequest(replay)
	if err != nil {
		return nil, err
	}
	return c.call(ctx, req)
}

// Selftest runs the acceptance checks built into the core. It returns the
// checks, and an error when the run failed or any check did not pass.
func (c *Core) Selftest(ctx context.Context) ([]Check, error) {
	out, err := c.exec(ctx, []byte(`{"command":"selftest"}`))
	if err != nil {
		return nil, err
	}
	var w struct {
		OK     bool    `json:"ok"`
		Checks []Check `json:"checks"`
		Error  *Error  `json:"error"`
	}
	if jerr := json.Unmarshal(bytes.TrimSpace(out.stdout), &w); jerr != nil {
		return nil, out.internal("selftest output is not JSON")
	}
	if w.Error != nil {
		return w.Checks, w.Error
	}
	var failed []string
	for _, ch := range w.Checks {
		if !ch.Passed {
			failed = append(failed, ch.Name)
		}
	}
	switch {
	case len(w.Checks) == 0:
		return nil, out.internal("selftest reported no checks")
	case len(failed) > 0 || !w.OK || out.code != 0:
		return w.Checks, &Error{Code: CodeInternal, Message: fmt.Sprintf("selftest failed (exit %d): %s", out.code, strings.Join(failed, ", "))}
	}
	return w.Checks, nil
}

// Version returns the output of `splitshift-core --version`.
func (c *Core) Version(ctx context.Context) (string, error) {
	out, err := c.exec(ctx, nil, "--version")
	if err != nil {
		return "", err
	}
	if out.code != 0 {
		return "", out.internal("--version failed")
	}
	return strings.TrimSpace(string(out.stdout)), nil
}

type choice struct {
	Choose string `json:"choose"`
}

func replayRequest(fixture []byte, choose string) ([]byte, error) {
	if !validChoice(choose) {
		return nil, &Error{Code: CodeInvalidRequest, Message: fmt.Sprintf("resolution must be A or B, not %q", choose)}
	}
	if err := checkDocument(fixture); err != nil {
		return nil, err
	}
	req := struct {
		Command    string          `json:"command"`
		Fixture    json.RawMessage `json:"fixture"`
		Resolution *choice         `json:"resolution"`
	}{Command: "replay", Fixture: fixture}
	if choose != "" {
		req.Resolution = &choice{Choose: choose}
	}
	return json.Marshal(req)
}

func loadRequest(replay []byte) ([]byte, error) {
	if err := checkDocument(replay); err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Command string          `json:"command"`
		Replay  json.RawMessage `json:"replay"`
	}{Command: "replay", Replay: replay})
}

func checkDocument(doc []byte) error {
	if len(doc) > MaxDocumentBytes {
		return &Error{Code: CodeTooLarge, Message: fmt.Sprintf("document is %d bytes; the limit is %d", len(doc), MaxDocumentBytes)}
	}
	if !json.Valid(doc) {
		return &Error{Code: CodeInvalidJSON, Message: "document is not valid JSON"}
	}
	return nil
}

func (c *Core) call(ctx context.Context, req []byte) (*Result, error) {
	out, err := c.exec(ctx, req)
	if err != nil {
		return nil, err
	}
	return out.decode()
}

// execResult is one finished run of the module.
type execResult struct {
	stdout []byte
	stderr []byte
	code   uint32
}

// exec instantiates the module once with stdin and args, waits for it to
// exit and collects its output.
func (c *Core) exec(ctx context.Context, stdin []byte, args ...string) (execResult, error) {
	if len(stdin) > MaxInputBytes {
		return execResult{}, &Error{Code: CodeTooLarge, Message: fmt.Sprintf("request is %d bytes; the limit is %d", len(stdin), MaxInputBytes)}
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return execResult{}, timeoutError(ctx)
	}

	stdout := &capped{limit: maxStdoutBytes}
	stderr := &capped{limit: maxStderrBytes, quiet: true}
	cfg := wazero.NewModuleConfig().
		WithName(""). // anonymous, so concurrent instances never collide
		WithArgs(append([]string{programName}, args...)...).
		WithStdin(bytes.NewReader(stdin)).
		WithStdout(stdout).
		WithStderr(stderr)

	mod, err := c.runtime.InstantiateModule(ctx, c.compiled, cfg)
	if mod != nil {
		_ = mod.Close(context.WithoutCancel(ctx))
	}
	res := execResult{stdout: stdout.buf.Bytes(), stderr: stderr.buf.Bytes()}
	if err != nil {
		var exit *sys.ExitError
		switch {
		case errors.As(err, &exit) && (exit.ExitCode() == sys.ExitCodeDeadlineExceeded || exit.ExitCode() == sys.ExitCodeContextCanceled):
			return execResult{}, timeoutError(ctx)
		case errors.As(err, &exit):
			res.code = exit.ExitCode()
		case ctx.Err() != nil:
			return execResult{}, timeoutError(ctx)
		default:
			return execResult{}, res.internal(fmt.Sprintf("core trapped: %v", err))
		}
	}
	if stdout.overflow {
		return execResult{}, res.internal(fmt.Sprintf("core output exceeds %d bytes", maxStdoutBytes))
	}
	return res, nil
}

func timeoutError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return &Error{Code: CodeTimeout, Message: "core run was cancelled"}
	}
	return &Error{Code: CodeTimeout, Message: "core run timed out"}
}

// wireResponse is the core's stdout for replay commands.
type wireResponse struct {
	OK     bool            `json:"ok"`
	Frames []Frame         `json:"frames"`
	Final  json.RawMessage `json:"final"`
	Export json.RawMessage `json:"export"`
	Error  *Error          `json:"error"`
}

func (r execResult) decode() (*Result, error) {
	var w wireResponse
	if err := json.Unmarshal(bytes.TrimSpace(r.stdout), &w); err != nil {
		return nil, r.internal("core output is not a JSON response")
	}
	switch {
	case w.Error != nil:
		if w.Error.Code == "" {
			w.Error.Code = CodeInternal
		}
		return nil, w.Error
	case !w.OK || r.code != 0:
		return nil, r.internal("core reported failure without an error")
	case len(w.Frames) == 0:
		return nil, r.internal("core returned no frames")
	case len(bytes.TrimSpace(w.Export)) == 0:
		return nil, r.internal("core returned no replay export")
	}
	return &Result{Frames: w.Frames, Final: w.Final, Export: w.Export}, nil
}

// internal builds an internal error that carries the exit code and the tail
// of stderr, which is where the core reports panics.
func (r execResult) internal(msg string) *Error {
	msg = fmt.Sprintf("%s (exit %d)", msg, r.code)
	if tail := strings.TrimSpace(string(r.stderr)); tail != "" {
		if len(tail) > 400 {
			tail = "…" + tail[len(tail)-400:]
		}
		msg += ": " + strings.Join(strings.Fields(tail), " ")
	}
	return &Error{Code: CodeInternal, Message: msg}
}

// capped is an io.Writer that keeps at most limit bytes. Past the limit it
// either fails (stdout: the run is rejected) or drops the excess quietly
// (stderr: only the tail end matters for messages).
type capped struct {
	buf      bytes.Buffer
	limit    int
	quiet    bool
	overflow bool
}

func (w *capped) Write(p []byte) (int, error) {
	room := w.limit - w.buf.Len()
	if len(p) <= room {
		return w.buf.Write(p)
	}
	if w.quiet {
		// Keep the most recent bytes: shift out the oldest.
		w.buf.Write(p)
		b := w.buf.Bytes()
		keep := append([]byte(nil), b[len(b)-w.limit:]...)
		w.buf.Reset()
		w.buf.Write(keep)
		return len(p), nil
	}
	w.overflow = true
	if room > 0 {
		w.buf.Write(p[:room])
	}
	return 0, errors.New("output limit exceeded")
}
