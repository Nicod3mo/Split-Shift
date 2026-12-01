// Command splitshift replays two offline device logs through automerge and
// shows how their changes sync, conflict and converge: in this terminal
// (tui), in a browser (serve), or as files (export, text).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
	"github.com/Nicod3mo/Split-Shift/app/internal/fixtures"
	"github.com/Nicod3mo/Split-Shift/app/internal/ui"
	"github.com/Nicod3mo/Split-Shift/app/internal/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// openEngine compiles the core; tests replace it with a fake.
var openEngine = func(ctx context.Context) (engine.Engine, func(), error) {
	core, err := engine.New(ctx)
	if err != nil {
		return nil, nil, err
	}
	return core, func() { _ = core.Close(context.Background()) }, nil
}

const usage = `Split Shift replays two offline device logs through automerge and shows how
their changes sync, conflict and converge.

Usage:
  splitshift tui [FILE]                 interactive replay in this terminal
  splitshift serve                      web adapter and browser UI
  splitshift export [--fixture FILE] [--choose A|B] [-o FILE]
                                        write a splitshift.replay.v1 export
  splitshift text [--choose A|B] [FILE] print the accessible final work order
  splitshift healthcheck                GET http://127.0.0.1:$PORT/healthz
  splitshift version                    print the app and core versions

FILE is a fixture (splitshift.fixture.v1) or an exported replay
(splitshift.replay.v1); the default is the built-in seed fixture.

serve reads PORT (default 8080) and STATIC_DIR (default ../web/dist).
The core wasm comes from $SPLITSHIFT_CORE_WASM, from the binary when built
with -tags embedcore, or from splitshift-core.wasm next to the executable.
`

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "tui":
		return runTUI(ctx, rest, stderr)
	case "serve":
		return runServe(ctx, rest, stderr)
	case "export":
		return runExport(ctx, rest, stdout, stderr)
	case "text":
		return runText(ctx, rest, stdout, stderr)
	case "healthcheck":
		return runHealthcheck(ctx, rest, stderr)
	case "version", "--version", "-version":
		return runVersion(ctx, stdout)
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "splitshift: unknown command %q\n\n%s", cmd, usage)
	return 2
}

func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("splitshift "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	return fs
}

func fail(stderr io.Writer, cmd string, err error) int {
	fmt.Fprintf(stderr, "splitshift %s: %v\n", cmd, err)
	return 1
}

// readDocument reads a fixture or replay file, at most 256 KiB.
func readDocument(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, engine.MaxDocumentBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > engine.MaxDocumentBytes {
		return nil, fmt.Errorf("%s is larger than %d KiB", path, engine.MaxDocumentBytes>>10)
	}
	return data, nil
}

// document returns the file named by the single optional argument, or the
// seed fixture.
func document(fs *flag.FlagSet) ([]byte, error) {
	switch fs.NArg() {
	case 0:
		return fixtures.Seed(), nil
	case 1:
		return readDocument(fs.Arg(0))
	}
	return nil, fmt.Errorf("expected at most one FILE, got %d arguments", fs.NArg())
}

func parseChoice(s string) (string, error) {
	switch strings.ToUpper(s) {
	case "":
		return "", nil
	case "A", "B":
		return strings.ToUpper(s), nil
	}
	return "", fmt.Errorf("--choose must be A or B, not %q", s)
}

func runTUI(ctx context.Context, args []string, stderr io.Writer) int {
	fs := newFlags("tui", stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	doc, err := document(fs)
	if err != nil {
		return fail(stderr, "tui", err)
	}
	eng, closeEngine, err := openEngine(ctx)
	if err != nil {
		return fail(stderr, "tui", err)
	}
	defer closeEngine()
	// Check the document before taking over the screen, so a bad file is
	// reported plainly.
	if _, err := engine.Run(ctx, eng, doc, ""); err != nil {
		return fail(stderr, "tui", err)
	}
	m := ui.New(ui.Options{Engine: eng, Document: doc, Native: true, ExportDir: "."})
	if _, err := tea.NewProgram(m, tea.WithContext(ctx)).Run(); err != nil && !errors.Is(err, tea.ErrProgramKilled) {
		return fail(stderr, "tui", err)
	}
	return 0
}

func runExport(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("export", stderr)
	fixture := fs.String("fixture", "", "fixture or replay JSON to run (default: the built-in seed fixture)")
	choose := fs.String("choose", "", "resolve the conflict with device A or B")
	out := fs.String("o", "", "write the replay to this file instead of stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "splitshift export: unexpected argument %q (use --fixture FILE)\n", fs.Arg(0))
		return 2
	}
	choice, err := parseChoice(*choose)
	if err != nil {
		fmt.Fprintf(stderr, "splitshift export: %v\n", err)
		return 2
	}
	doc := fixtures.Seed()
	if *fixture != "" {
		if doc, err = readDocument(*fixture); err != nil {
			return fail(stderr, "export", err)
		}
	}
	eng, closeEngine, err := openEngine(ctx)
	if err != nil {
		return fail(stderr, "export", err)
	}
	defer closeEngine()
	res, err := engine.Run(ctx, eng, doc, choice)
	if err != nil {
		return fail(stderr, "export", err)
	}
	data := engine.IndentExport(res.Export)
	if *out == "" || *out == "-" {
		if _, err := stdout.Write(data); err != nil {
			return fail(stderr, "export", err)
		}
		return 0
	}
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		return fail(stderr, "export", err)
	}
	fmt.Fprintf(stderr, "splitshift export: wrote %s (%d bytes)\n", *out, len(data))
	return 0
}

func runText(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("text", stderr)
	choose := fs.String("choose", "", "resolve the conflict with device A or B first")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	choice, err := parseChoice(*choose)
	if err != nil {
		fmt.Fprintf(stderr, "splitshift text: %v\n", err)
		return 2
	}
	doc, err := document(fs)
	if err != nil {
		return fail(stderr, "text", err)
	}
	eng, closeEngine, err := openEngine(ctx)
	if err != nil {
		return fail(stderr, "text", err)
	}
	defer closeEngine()
	res, err := engine.Run(ctx, eng, doc, choice)
	if err != nil {
		return fail(stderr, "text", err)
	}
	meta, err := engine.ParseReplayMeta(res.Export)
	if err != nil {
		return fail(stderr, "text", err)
	}
	fmt.Fprintln(stdout, ui.FinalText(res, meta))
	return 0
}

func port() (string, error) {
	p := os.Getenv("PORT")
	if p == "" {
		return "8080", nil
	}
	if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("PORT must be a number from 1 to 65535, not %q", p)
	}
	return p, nil
}

func runServe(ctx context.Context, args []string, stderr io.Writer) int {
	fs := newFlags("serve", stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	p, err := port()
	if err != nil {
		return fail(stderr, "serve", err)
	}
	static := os.Getenv("STATIC_DIR")
	if static == "" {
		static = "../web/dist"
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	srv := web.New(web.Config{StaticDir: static, Logger: log})

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Compile the core in the background; /healthz turns ok once it has run
	// the seed fixture.
	go func() {
		start := time.Now()
		eng, closeEngine, err := openEngine(context.Background())
		if err == nil {
			if _, err = engine.Run(ctx, eng, fixtures.Seed(), ""); err != nil {
				closeEngine()
				eng = nil
			}
		}
		srv.SetEngine(eng, err)
		if err != nil {
			log.Error("replay engine unavailable", "err", err)
			return
		}
		log.Info("replay engine ready", "took", time.Since(start).Round(time.Millisecond))
	}()
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if n := srv.Sweep(); n > 0 {
					log.Info("expired idle sessions", "count", n, "live", srv.Sessions())
				}
			}
		}
	}()

	hs := &http.Server{
		Addr:              ":" + p,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	log.Info("listening", "addr", hs.Addr, "static", static, "version", version)
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return fail(stderr, "serve", err)
		}
	case <-ctx.Done():
		log.Info("shutting down")
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := hs.Shutdown(shutdown); err != nil {
			return fail(stderr, "serve", err)
		}
	}
	return 0
}

func runHealthcheck(ctx context.Context, args []string, stderr io.Writer) int {
	fs := newFlags("healthcheck", stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	p, err := port()
	if err != nil {
		return fail(stderr, "healthcheck", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+p+"/healthz", nil)
	if err != nil {
		return fail(stderr, "healthcheck", err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fail(stderr, "healthcheck", err)
	}
	defer res.Body.Close()
	var body struct {
		Status string `json:"status"`
	}
	_ = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&body)
	if res.StatusCode != http.StatusOK || body.Status != "ok" {
		return fail(stderr, "healthcheck", fmt.Errorf("HTTP %d, status %q", res.StatusCode, body.Status))
	}
	return 0
}

func runVersion(ctx context.Context, stdout io.Writer) int {
	fmt.Fprintf(stdout, "splitshift %s\n", version)
	core, err := engine.New(ctx)
	if err != nil {
		fmt.Fprintf(stdout, "core: unavailable (%v)\n", err)
		return 0
	}
	defer core.Close(context.Background())
	v, err := core.Version(ctx)
	if err != nil {
		fmt.Fprintf(stdout, "core: unavailable (%v)\n", err)
		return 0
	}
	fmt.Fprintf(stdout, "core: %s (%s)\n", v, core.Source())
	return 0
}
