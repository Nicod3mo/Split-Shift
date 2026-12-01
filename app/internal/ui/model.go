// Package ui is the Split Shift operator interface: one Bubble Tea v2 model
// and Lip Gloss v2 views, used unchanged by the native terminal program and
// by the browser adapter.
//
// Every operator action is an ActionMsg. Keys map onto ActionMsg values, and
// the web adapter sends the same messages, so both front ends run exactly the
// same Update and View code. The view only ever sets tea.View.Content: it
// never changes the window title, colours, screen mode, mouse or keyboard
// modes of the terminal that displays it.
package ui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
	"github.com/Nicod3mo/Split-Shift/app/internal/fixtures"
)

// ActionKind names an operator action.
type ActionKind string

// The closed set of operator actions.
const (
	ActFirst   ActionKind = "first"
	ActPrev    ActionKind = "prev"
	ActNext    ActionKind = "next"
	ActLast    ActionKind = "last"
	ActSeek    ActionKind = "seek"
	ActResolve ActionKind = "resolve"
	ActClear   ActionKind = "clear_resolution"
	ActView    ActionKind = "view"
	ActHelp    ActionKind = "help"
	ActExport  ActionKind = "export"
	ActLoad    ActionKind = "load"
	ActReset   ActionKind = "reset"
	ActQuit    ActionKind = "quit"
)

// View modes.
const (
	ModeLanes = "lanes"
	ModeText  = "text"
)

// ScrubStep is how far [ and ] jump.
const ScrubStep = 5

// Default screen size until the terminal reports its own.
const (
	DefaultWidth  = 100
	DefaultHeight = 30
)

// callTimeout bounds one engine call, including waiting for a free slot.
const callTimeout = 30 * time.Second

// ActionMsg is one operator action.
type ActionMsg struct {
	Kind     ActionKind
	Index    int    // ActSeek: target step, clamped to the replay
	Choose   string // ActResolve: "A" or "B"
	Mode     string // ActView: ModeLanes or ModeText
	Document []byte // ActLoad: fixture or replay JSON
}

// Options configures a Model.
type Options struct {
	// Engine runs replays. Required.
	Engine engine.Engine
	// Document is the fixture or replay opened first (default: Seed).
	Document []byte
	// Seed is what reset returns to (default: the embedded seed fixture).
	Seed []byte
	// Native enables quitting and writes exports to ExportDir.
	Native bool
	// ExportDir is where native exports are written (default ".").
	ExportDir string
	// Width and Height set the initial size; a tea.WindowSizeMsg updates it.
	Width, Height int
}

// op is what an engine call was for; it decides where the result lands.
type op int

const (
	opOpen op = iota
	opLoad
	opResolve
	opClear
	opReset
)

// resultMsg carries an engine result back into Update.
type resultMsg struct {
	seq    int
	op     op
	schema string
	res    *engine.Result
	err    error
}

// Model is the Split Shift operator model.
type Model struct {
	eng       engine.Engine
	native    bool
	exportDir string
	seed      []byte
	open      []byte

	res        *engine.Result
	meta       engine.ReplayMeta
	text       string
	index      int
	resolution string

	mode   string
	help   bool
	width  int
	height int

	busy   bool
	seq    int
	notice string
	// hintEnd adds "End shows the outcome." to the notice while the
	// current step is before the end (set after resolving).
	hintEnd bool
	err     *engine.Error

	exportData []byte
	exportName string
}

var _ tea.Model = (*Model)(nil)

// New returns a model; Init starts the first replay.
func New(o Options) *Model {
	seed := bytes.Clone(o.Seed)
	if len(seed) == 0 {
		seed = fixtures.Seed()
	}
	doc := bytes.Clone(o.Document)
	if len(doc) == 0 {
		doc = seed
	}
	dir := o.ExportDir
	if dir == "" {
		dir = "."
	}
	return &Model{
		eng: o.Engine, native: o.Native, exportDir: dir, seed: seed, open: doc,
		mode: ModeLanes, width: o.Width, height: o.Height,
	}
}

// Init runs the opening document.
func (m *Model) Init() tea.Cmd {
	doc := m.open
	return m.run(opOpen, doc, func(ctx context.Context, e engine.Engine) (*engine.Result, error) {
		return engine.Run(ctx, e, doc, "")
	})
}

// Update applies one message.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyPressMsg:
		if a, ok := m.keyAction(msg.String()); ok {
			return m.apply(a)
		}
	case ActionMsg:
		return m.apply(msg)
	case resultMsg:
		m.receive(msg)
	}
	return m, nil
}

// View renders the screen. It sets only Content.
func (m *Model) View() tea.View {
	return tea.NewView(m.Render())
}

// keyAction maps a key to the action it stands for.
func (m *Model) keyAction(key string) (ActionMsg, bool) {
	switch key {
	case "left", "h":
		return ActionMsg{Kind: ActPrev}, true
	case "right", "l":
		return ActionMsg{Kind: ActNext}, true
	case "home", "g":
		return ActionMsg{Kind: ActFirst}, true
	case "end", "G":
		return ActionMsg{Kind: ActLast}, true
	case "[":
		return ActionMsg{Kind: ActSeek, Index: m.index - ScrubStep}, true
	case "]":
		return ActionMsg{Kind: ActSeek, Index: m.index + ScrubStep}, true
	case "a":
		return ActionMsg{Kind: ActResolve, Choose: engine.DeviceA}, true
	case "b":
		return ActionMsg{Kind: ActResolve, Choose: engine.DeviceB}, true
	case "x":
		return ActionMsg{Kind: ActClear}, true
	case "t":
		mode := ModeText
		if m.mode == ModeText {
			mode = ModeLanes
		}
		return ActionMsg{Kind: ActView, Mode: mode}, true
	case "e":
		return ActionMsg{Kind: ActExport}, true
	case "?":
		return ActionMsg{Kind: ActHelp}, true
	case "esc":
		if m.help {
			return ActionMsg{Kind: ActHelp}, true
		}
		if m.mode == ModeText {
			return ActionMsg{Kind: ActView, Mode: ModeLanes}, true
		}
	case "q", "ctrl+c":
		return ActionMsg{Kind: ActQuit}, true
	}
	return ActionMsg{}, false
}

func (m *Model) apply(a ActionMsg) (tea.Model, tea.Cmd) {
	switch a.Kind {
	case ActQuit:
		if m.native {
			return m, tea.Quit
		}
		return m, nil
	case ActHelp:
		if m.mode == ModeText { // help lives on the lanes screen
			m.mode, m.help = ModeLanes, true
			return m, nil
		}
		m.help = !m.help
		return m, nil
	case ActView:
		if a.Mode == ModeLanes || a.Mode == ModeText {
			m.mode = a.Mode
		}
		return m, nil
	}

	m.err = nil
	if !isNavigation(a.Kind) {
		m.hintEnd = false
	}
	switch a.Kind {
	case ActFirst, ActPrev, ActNext, ActLast, ActSeek:
		m.navigate(a)
	case ActResolve:
		if a.Choose != engine.DeviceA && a.Choose != engine.DeviceB {
			m.fail(engine.CodeInvalidRequest, "a resolution chooses device A or B")
			return m, nil
		}
		if m.res == nil {
			m.fail(engine.CodeInvalidRequest, "no replay is loaded yet")
			return m, nil
		}
		fixture, choose := m.meta.Fixture, a.Choose
		m.notice = ""
		return m, m.run(opResolve, nil, func(ctx context.Context, e engine.Engine) (*engine.Result, error) {
			return e.Replay(ctx, fixture, choose)
		})
	case ActClear:
		if m.res == nil {
			return m, nil
		}
		if m.resolution == "" {
			m.notice = "No resolution to clear."
			return m, nil
		}
		fixture := m.meta.Fixture
		m.notice = ""
		return m, m.run(opClear, nil, func(ctx context.Context, e engine.Engine) (*engine.Result, error) {
			return e.Replay(ctx, fixture, "")
		})
	case ActExport:
		m.export()
	case ActLoad:
		doc := bytes.Clone(a.Document)
		m.notice = ""
		return m, m.run(opLoad, doc, func(ctx context.Context, e engine.Engine) (*engine.Result, error) {
			return engine.Run(ctx, e, doc, "")
		})
	case ActReset:
		seed := m.seed
		m.notice = ""
		return m, m.run(opReset, seed, func(ctx context.Context, e engine.Engine) (*engine.Result, error) {
			return engine.Run(ctx, e, seed, "")
		})
	}
	return m, nil
}

func isNavigation(k ActionKind) bool {
	return k == ActFirst || k == ActPrev || k == ActNext || k == ActLast || k == ActSeek
}

func (m *Model) navigate(a ActionMsg) {
	if m.res == nil {
		return
	}
	last := len(m.res.Frames) - 1
	i := m.index
	switch a.Kind {
	case ActFirst:
		i = 0
	case ActPrev:
		i--
	case ActNext:
		i++
	case ActLast:
		i = last
	case ActSeek:
		i = a.Index
	}
	m.index = max(0, min(i, last))
}

func (m *Model) fail(code, msg string) {
	m.err = &engine.Error{Code: code, Message: msg}
}

// run starts an engine call. Results of superseded calls are ignored.
func (m *Model) run(o op, doc []byte, f func(context.Context, engine.Engine) (*engine.Result, error)) tea.Cmd {
	m.seq++
	seq, eng := m.seq, m.eng
	m.busy = true
	schema := ""
	if doc != nil {
		schema, _ = engine.DocumentSchema(doc)
	}
	return func() tea.Msg {
		if eng == nil {
			return resultMsg{seq: seq, op: o, err: &engine.Error{Code: engine.CodeUnavailable, Message: "no replay engine"}}
		}
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		res, err := f(ctx, eng)
		return resultMsg{seq: seq, op: o, schema: schema, res: res, err: err}
	}
}

func (m *Model) receive(msg resultMsg) {
	if msg.seq != m.seq {
		return
	}
	m.busy = false
	if msg.err == nil && (msg.res == nil || len(msg.res.Frames) == 0) {
		msg.err = &engine.Error{Code: engine.CodeInternal, Message: "the engine returned no frames"}
	}
	if msg.err != nil {
		m.err = engine.AsError(msg.err)
		m.notice = ""
		return
	}
	meta, err := engine.ParseReplayMeta(msg.res.Export)
	if err != nil {
		m.fail(engine.CodeInternal, err.Error())
		return
	}
	m.res, m.meta = msg.res, meta
	m.resolution = ""
	if meta.Resolution != nil {
		m.resolution = meta.Resolution.Choose
	}
	m.text = FinalText(m.res, m.meta)
	last := m.res.Last()
	switch msg.op {
	case opOpen:
		m.index = 0
	case opReset:
		m.index, m.mode, m.help = 0, ModeLanes, false
		m.notice = "Reset to the seed fixture."
	case opLoad:
		m.index = len(m.res.Frames) - 1
		what := "fixture"
		if msg.schema == engine.ReplaySchema {
			what = "replay (verified)"
		}
		m.notice = "Loaded " + what + ": " + clean(meta.Title)
	case opResolve:
		// Stay on the current step: from the summary this lands on the new
		// resolve step, ready to walk through R1 reaching each device.
		m.index = min(m.index, len(m.res.Frames)-1)
		state := "not converged"
		if last.Converged {
			state = "converged"
		}
		m.notice = fmt.Sprintf("Resolved with %s: R1 delivered to both devices, %s.", m.resolution, state)
		m.hintEnd = true
	case opClear:
		m.index = min(m.index, len(m.res.Frames)-1)
		m.notice = "Resolution cleared."
	}
}

// export prepares the replay file and, natively, writes it.
func (m *Model) export() {
	if m.res == nil {
		m.fail(engine.CodeInvalidRequest, "nothing to export yet")
		return
	}
	data := engine.IndentExport(m.res.Export)
	name := ExportFileName(m.meta.WorkOrderID)
	m.exportData, m.exportName = data, name
	if !m.native {
		m.notice = "Replay export ready: " + name
		return
	}
	path := filepath.Join(m.exportDir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		m.fail("export_failed", err.Error())
		return
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	m.notice = "Exported replay to " + path
}

// ExportFileName is splitshift-replay-<work order id>.json, with the id
// reduced to characters that are safe in a file name.
func ExportFileName(workOrderID string) string {
	var b strings.Builder
	for _, r := range workOrderID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
		if b.Len() >= 64 {
			break
		}
	}
	id := strings.Trim(b.String(), ".-")
	if id == "" {
		id = "replay"
	}
	return "splitshift-replay-" + id + ".json"
}

// Snapshot is the state the web adapter reports next to the frame.
type Snapshot struct {
	Ready      bool
	Index      int
	Count      int
	Kind       string
	Connection string
	Converged  bool
	Conflicts  []engine.Conflict
	Resolution string
	Mode       string
	Text       string
	Err        *engine.Error
}

// Snapshot describes the current step and the last action's outcome.
func (m *Model) Snapshot() Snapshot {
	s := Snapshot{Ready: m.res != nil, Index: m.index, Resolution: m.resolution, Mode: m.mode, Text: m.text, Err: m.err}
	if m.res != nil {
		f := m.frame()
		s.Count = len(m.res.Frames)
		s.Kind, s.Connection, s.Converged, s.Conflicts = f.Kind, f.Connection, f.Converged, f.Conflicts
	}
	return s
}

// TakeExport returns the replay prepared by the last export action, once.
func (m *Model) TakeExport() (data []byte, name string, ok bool) {
	data, name = m.exportData, m.exportName
	m.exportData, m.exportName = nil, ""
	return data, name, data != nil
}

// Text is the accessible plain-text view of the final work order.
func (m *Model) Text() string { return m.text }

func (m *Model) frame() engine.Frame {
	if m.res == nil || len(m.res.Frames) == 0 {
		return engine.Frame{}
	}
	return m.res.Frames[max(0, min(m.index, len(m.res.Frames)-1))]
}

func (m *Model) size() (int, int) {
	w, h := m.width, m.height
	if w <= 0 {
		w = DefaultWidth
	}
	if h <= 0 {
		h = DefaultHeight
	}
	return max(w, 20), max(h, 5)
}
