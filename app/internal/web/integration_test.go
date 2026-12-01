package web

// Integration tests of the web adapter with the real core. They run when
// SPLITSHIFT_CORE_WASM names the built wasm or with -tags embedcore.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
)

var (
	realOnce sync.Once
	realEng  *engine.Core
	realErr  error
)

func realEngine(t *testing.T) engine.Engine {
	t.Helper()
	if os.Getenv(engine.EnvWasm) == "" && !engine.Embedded() {
		t.Skip("real core not available: set SPLITSHIFT_CORE_WASM or build with -tags embedcore")
	}
	realOnce.Do(func() { realEng, realErr = engine.New(context.Background()) })
	if realErr != nil {
		t.Fatalf("load the core: %v", realErr)
	}
	return realEng
}

func TestRealCoreThroughTheWebAdapter(t *testing.T) {
	h := newHarness(t, Config{}, realEngine(t))

	first := h.create(`{"cols":100,"rows":30}`)
	if first.Index != 0 || first.Count != 11 || first.Kind != engine.KindBase {
		t.Fatalf("new session: %s", first.raw)
	}
	last := h.act(first.Session, `{"type":"last"}`)
	for _, want := range []string{"complete", "needs_parts", "≠ 2 concurrent values"} {
		if !strings.Contains(last.Frame, want) {
			t.Errorf("last frame lacks %q", want)
		}
	}
	for _, want := range []string{
		"Converged: yes",
		"status: conflict, 2 concurrent values",
		"- complete, from device A (Technician tablet)",
		"- needs_parts, from device B (Dispatch console)",
		"filter_code: F7, from device A (Technician tablet)",
		"replacement_count: 2, from device B (Dispatch console)",
	} {
		if !strings.Contains(last.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, last.Text)
		}
	}
	if len(last.Conflicts) != 1 || last.Conflicts[0].Key != "status" || len(last.Conflicts[0].Values) != 2 {
		t.Fatalf("conflicts = %+v", last.Conflicts)
	}
	unresolved := last.Text

	resolved := h.act(first.Session, `{"type":"resolve","choose":"B"}`)
	if resolved.Resolution == nil || *resolved.Resolution != "B" || resolved.Count != 14 || resolved.Index != 10 || resolved.Kind != engine.KindResolve {
		t.Fatalf("resolve B from the summary should land on the resolve step: %s", resolved.raw)
	}
	resolved = h.act(first.Session, `{"type":"last"}`)
	if !resolved.Converged || len(resolved.Conflicts) != 0 || resolved.Connection != engine.ConnConverged {
		t.Fatalf("outcome of resolve B: %s", resolved.raw)
	}
	for _, want := range []string{"status: needs_parts", "filter_code: F7", "replacement_count: 2", "Converged: yes", "Resolution: device B chosen"} {
		if !strings.Contains(resolved.Text, want) {
			t.Errorf("resolved text lacks %q:\n%s", want, resolved.Text)
		}
	}

	exp := h.act(first.Session, `{"type":"export"}`)
	var replay struct {
		Schema     string             `json:"schema"`
		Resolution *engine.Resolution `json:"resolution"`
	}
	if err := json.Unmarshal(exp.Replay, &replay); err != nil || replay.Schema != engine.ReplaySchema || replay.Resolution == nil || replay.Resolution.Choose != "B" {
		t.Fatalf("export: %v %s", err, exp.Replay)
	}

	// A new session (another browser tab) imports the exported replay.
	second := h.create("")
	h.act(second.Session, `{"type":"load","document":`+string(exp.Replay)+`}`)
	loaded := h.act(second.Session, `{"type":"last"}`)
	if loaded.Error != nil || loaded.Text != exp.Text || loaded.Resolution == nil || *loaded.Resolution != "B" || !loaded.Converged || loaded.Count != exp.Count {
		t.Fatalf("imported replay differs:\n%s\nvs\n%s", loaded.raw, exp.raw)
	}
	if again := h.act(first.Session, `{"type":"first"}`); again.Index != 0 || again.Resolution == nil {
		t.Fatalf("first session lost its state: %s", again.raw)
	}

	// Reverse and duplicate delivery end in the same final work order, with
	// and without the resolution.
	for _, name := range []string{"reverse", "duplicate"} {
		s := h.create("").Session
		r := h.act(s, `{"type":"load","document":`+doc(t, name)+`}`)
		if r.Error != nil || r.Text != unresolved {
			t.Errorf("%s: final text differs from the seed:\n%s\nvs\n%s", name, r.Text, unresolved)
		}
		r = h.act(s, `{"type":"resolve","choose":"B"}`)
		if r.Text != resolved.Text {
			t.Errorf("%s resolved with B: final text differs from the seed:\n%s\nvs\n%s", name, r.Text, resolved.Text)
		}
	}

	// A tampered replay is refused and the session keeps what it had.
	tampered := strings.Replace(string(exp.Replay), `"choose":"B"`, `"choose":"A"`, 1)
	bad := h.act(second.Session, `{"type":"load","document":`+tampered+`}`)
	if bad.Error == nil || bad.Error.Code != engine.CodeReplayMismatch || bad.Text != exp.Text {
		t.Fatalf("tampered replay: %s", bad.raw)
	}
}
