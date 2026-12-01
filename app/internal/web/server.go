// Package web is the browser adapter for Split Shift: a small JSON API over
// the same ui.Model the native terminal program runs.
//
// Each browser tab creates a session (its own replay), sends actions from a
// closed set, and gets back the rendered frame plus the state around it.
// There is no shell and no PTY: the only way in is the action set, and the
// only thing out is sanitised text in which nothing but printable
// characters, newlines and SGR colour sequences can reach the browser
// terminal.
package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
	"github.com/Nicod3mo/Split-Shift/app/internal/fixtures"
	"github.com/Nicod3mo/Split-Shift/app/internal/safetext"
	"github.com/Nicod3mo/Split-Shift/app/internal/ui"
)

// Defaults and limits.
const (
	DefaultTTL         = 30 * time.Minute
	DefaultMaxSessions = 500
	MaxBodyBytes       = 512 << 10
	DefaultCols        = 100
	DefaultRows        = 30
	// engineWait bounds how long a request waits for the engine to finish
	// compiling at startup.
	engineWait = 20 * time.Second
)

// Config configures a Server. Zero values select the defaults.
type Config struct {
	StaticDir   string           // built web client; "" serves no UI
	Seed        []byte           // fixture each new session opens
	TTL         time.Duration    // idle time before a session expires
	MaxSessions int              // cap; the least recently used is evicted
	Now         func() time.Time // clock, for tests
	Logger      *slog.Logger
}

// Server is the web adapter. It is an http.Handler.
type Server struct {
	cfg      Config
	log      *slog.Logger
	mux      *http.ServeMux
	sessions *store
	staticFS fs.FS

	ready   chan struct{}
	setOnce sync.Once
	eng     engine.Engine
	engErr  error
}

// New returns a Server. Call SetEngine once the engine is ready (or failed);
// until then /healthz reports 503 and new sessions wait for it.
func New(cfg Config) *Server {
	if len(cfg.Seed) == 0 {
		cfg.Seed = fixtures.Seed()
	}
	if cfg.TTL <= 0 {
		cfg.TTL = DefaultTTL
	}
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = DefaultMaxSessions
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	s := &Server{
		cfg:      cfg,
		log:      cfg.Logger,
		mux:      http.NewServeMux(),
		sessions: newStore(cfg.TTL, cfg.MaxSessions, cfg.Now),
		ready:    make(chan struct{}),
	}
	if cfg.StaticDir != "" {
		s.staticFS = os.DirFS(cfg.StaticDir)
	}
	s.mux.HandleFunc("/healthz", s.handleHealth)
	s.mux.HandleFunc("/api/", s.handleAPI)
	s.mux.HandleFunc("/", s.handleStatic)
	return s
}

// SetEngine records the engine, or why it is unavailable. Only the first
// call has an effect.
func (s *Server) SetEngine(e engine.Engine, err error) {
	s.setOnce.Do(func() {
		if err == nil && e == nil {
			err = errors.New("no engine")
		}
		s.eng, s.engErr = e, err
		close(s.ready)
	})
}

// Sweep drops expired sessions; the serve command calls it periodically.
func (s *Server) Sweep() int { return s.sessions.sweep() }

// Sessions reports how many sessions are live.
func (s *Server) Sessions() int { return s.sessions.len() }

func (s *Server) engine(ctx context.Context) (engine.Engine, error) {
	t := time.NewTimer(engineWait)
	defer t.Stop()
	select {
	case <-s.ready:
		return s.eng, s.engErr
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.C:
		return nil, errors.New("the replay engine is still starting")
	}
}

// ServeHTTP adds the common headers and turns panics into 500s.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	defer func() {
		if v := recover(); v != nil {
			if v == http.ErrAbortHandler {
				panic(v)
			}
			s.log.Error("panic serving request", "path", r.URL.Path, "panic", v, "stack", string(debug.Stack()))
			writeError(w, http.StatusInternalServerError, engine.CodeInternal, "internal error")
		}
	}()
	s.mux.ServeHTTP(w, r)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	select {
	case <-s.ready:
		if s.engErr != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "error": "the replay engine is unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	default:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "starting"})
	}
}

func (s *Server) handleAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rest := strings.TrimPrefix(r.URL.Path, "/api/")
	parts := strings.Split(rest, "/")
	switch {
	case rest == "sessions":
		if !allowPost(w, r) {
			return
		}
		s.createSession(w, r)
	case len(parts) == 3 && parts[0] == "sessions" && parts[2] == "actions":
		if !allowPost(w, r) {
			return
		}
		s.handleAction(w, r, parts[1])
	default:
		writeError(w, http.StatusNotFound, "not_found", "no such API route")
	}
}

func allowPost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodPost {
		return true
	}
	w.Header().Set("Allow", "POST")
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
	return false
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	cols, rows, rerr := parseSize(body)
	if rerr != nil {
		writeError(w, rerr.status, rerr.code, rerr.message)
		return
	}
	eng, err := s.engine(r.Context())
	if err != nil {
		s.log.Warn("session refused: engine unavailable", "err", err)
		writeError(w, http.StatusServiceUnavailable, engine.CodeUnavailable, "the replay engine is unavailable; try again shortly")
		return
	}
	sess := &session{
		id:    newID(),
		model: ui.New(ui.Options{Engine: eng, Document: s.cfg.Seed, Seed: s.cfg.Seed, Width: cols, Height: rows}),
	}
	drive(sess.model, runCmd(sess.model.Init(), 0))
	if snap := sess.model.Snapshot(); !snap.Ready {
		s.log.Error("seed replay failed", "err", snap.Err)
		writeError(w, http.StatusServiceUnavailable, engine.CodeUnavailable, "the replay engine could not run the seed fixture")
		return
	}
	s.sessions.add(sess)
	s.writeRender(w, sess, nil)
}

func (s *Server) handleAction(w http.ResponseWriter, r *http.Request, id string) {
	if !validID(id) {
		writeError(w, http.StatusNotFound, "unknown_session", "unknown or expired session")
		return
	}
	sess, ok := s.sessions.get(id)
	if !ok {
		writeError(w, http.StatusNotFound, "unknown_session", "unknown or expired session")
		return
	}
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	a, rerr := parseAction(body)
	if rerr != nil {
		writeError(w, rerr.status, rerr.code, rerr.message)
		return
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.apply(a.message())
	var replay json.RawMessage
	if a.Type == "export" {
		if data, _, ok := sess.model.TakeExport(); ok {
			var buf bytes.Buffer
			if json.Compact(&buf, data) == nil {
				replay = buf.Bytes()
			}
		}
	}
	s.writeRender(w, sess, replay)
}

// render is the response to every successful session request.
type render struct {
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
	Replay     json.RawMessage   `json:"replay,omitempty"`
}

// writeRender answers with the session's current frame and state. Call it
// with the session lock held.
func (s *Server) writeRender(w http.ResponseWriter, sess *session, replay json.RawMessage) {
	snap := sess.model.Snapshot()
	out := render{
		Session:    sess.id,
		Frame:      safetext.SanitizeFrame(sess.model.View().Content),
		Index:      snap.Index,
		Count:      snap.Count,
		Kind:       snap.Kind,
		Connection: snap.Connection,
		Converged:  snap.Converged,
		Conflicts:  snap.Conflicts,
		View:       snap.Mode,
		Text:       snap.Text,
		Error:      s.publicError(snap.Err),
		Replay:     replay,
	}
	if out.Conflicts == nil {
		out.Conflicts = []engine.Conflict{}
	}
	if snap.Resolution != "" {
		out.Resolution = &snap.Resolution
	}
	writeJSON(w, http.StatusOK, out)
}

// publicError hides internal details from the browser and logs them.
func (s *Server) publicError(e *engine.Error) *engine.Error {
	if e == nil {
		return nil
	}
	if e.Code == engine.CodeInternal {
		s.log.Error("replay engine failure", "err", e.Message)
		return &engine.Error{Code: e.Code, Message: "the replay engine failed; see the server log"}
	}
	return e
}

// readBody reads at most MaxBodyBytes, answering 413 beyond that.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the request body is larger than 512 KiB")
		} else {
			writeError(w, http.StatusBadRequest, "invalid_request", "could not read the request body")
		}
		return nil, false
	}
	return body, true
}

var contentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".json":  "application/json",
	".map":   "application/json",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".ico":   "image/x-icon",
	".txt":   "text/plain; charset=utf-8",
	".woff2": "font/woff2",
	".wasm":  "application/wasm",
}

// handleStatic serves the built web client, falling back to index.html for
// client-side routes. Missing assets (paths with an extension) are 404s.
func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.staticFS == nil {
		http.Error(w, "the web client is not configured (set STATIC_DIR)", http.StatusNotFound)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	for _, seg := range strings.Split(name, "/") {
		if strings.HasPrefix(seg, ".") {
			http.NotFound(w, r)
			return
		}
	}
	if info, err := fs.Stat(s.staticFS, name); err != nil || info.IsDir() {
		if path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		name = "index.html" // client-side route
	}
	if _, err := fs.Stat(s.staticFS, name); err != nil {
		http.Error(w, "the web client is not built (STATIC_DIR has no index.html)", http.StatusNotFound)
		return
	}
	if ct, ok := contentTypes[path.Ext(name)]; ok {
		w.Header().Set("Content-Type", ct)
	}
	if name == "index.html" {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeFileFS(w, r, s.staticFS, name)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		http.Error(w, `{"error":{"code":"internal","message":"could not encode the response"}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]*engine.Error{"error": {Code: code, Message: message}})
}
