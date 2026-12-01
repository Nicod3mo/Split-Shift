package ui

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
	"github.com/Nicod3mo/Split-Shift/app/internal/engine/enginetest"
	"github.com/Nicod3mo/Split-Shift/app/internal/fixtures"
	"github.com/Nicod3mo/Split-Shift/app/internal/safetext"
)

// drive runs cmd and feeds every resulting message back into the model,
// like the Bubble Tea runtime (and the web adapter) would.
func drive(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for steps := 0; len(queue) > 0; steps++ {
		if steps > 32 {
			t.Fatal("command chain did not settle")
		}
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		switch msg := c().(type) {
		case nil, tea.QuitMsg:
		case tea.BatchMsg:
			queue = append(queue, msg...)
		default:
			_, next := m.Update(msg)
			queue = append(queue, next)
		}
	}
}

func open(t *testing.T, o Options) *Model {
	t.Helper()
	if o.Engine == nil {
		o.Engine = &enginetest.Fake{}
	}
	m := New(o)
	drive(t, m, m.Init())
	if !m.Snapshot().Ready {
		t.Fatalf("replay did not open: %+v", m.Snapshot().Err)
	}
	return m
}

func key(k string) tea.KeyPressMsg {
	switch k {
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	case "home":
		return tea.KeyPressMsg{Code: tea.KeyHome}
	case "end":
		return tea.KeyPressMsg{Code: tea.KeyEnd}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	}
	return tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
}

func press(t *testing.T, m *Model, keys ...string) {
	t.Helper()
	for _, k := range keys {
		_, cmd := m.Update(key(k))
		drive(t, m, cmd)
	}
}

func act(t *testing.T, m *Model, a ActionMsg) {
	t.Helper()
	_, cmd := m.Update(a)
	drive(t, m, cmd)
}

func TestOpensAtTheFirstStep(t *testing.T) {
	m := open(t, Options{})
	s := m.Snapshot()
	if s.Index != 0 || s.Count != 11 || s.Kind != engine.KindBase || s.Connection != engine.ConnConnected || s.Resolution != "" {
		t.Fatalf("snapshot = %+v", s)
	}
	if !strings.Contains(m.Render(), "step 0/10") {
		t.Fatalf("header does not show the step:\n%s", ansi.Strip(m.Render()))
	}
}

func TestSteppingAndScrubbingStayInBounds(t *testing.T) {
	m := open(t, Options{})
	idx := func() int { return m.Snapshot().Index }
	steps := []struct {
		keys []string
		want int
	}{
		{[]string{"left"}, 0},
		{[]string{"h"}, 0},
		{[]string{"right", "l"}, 2},
		{[]string{"]"}, 7},
		{[]string{"]"}, 10},
		{[]string{"right"}, 10},
		{[]string{"["}, 5},
		{[]string{"[", "["}, 0},
		{[]string{"end"}, 10},
		{[]string{"home"}, 0},
		{[]string{"G"}, 10},
		{[]string{"g"}, 0},
	}
	for _, s := range steps {
		press(t, m, s.keys...)
		if idx() != s.want {
			t.Fatalf("after %v index = %d, want %d", s.keys, idx(), s.want)
		}
	}
	for target, want := range map[int]int{-3: 0, 4: 4, 99: 10} {
		act(t, m, ActionMsg{Kind: ActSeek, Index: target})
		if idx() != want {
			t.Fatalf("seek %d -> %d, want %d", target, idx(), want)
		}
	}
	for kind, want := range map[ActionKind]int{ActFirst: 0, ActNext: 1, ActLast: 10, ActPrev: 9} {
		act(t, m, ActionMsg{Kind: ActSeek, Index: map[ActionKind]int{ActFirst: 5, ActNext: 0, ActLast: 0, ActPrev: 10}[kind]})
		act(t, m, ActionMsg{Kind: kind})
		if idx() != want {
			t.Fatalf("%s -> %d, want %d", kind, idx(), want)
		}
	}
}

func TestResolveAndClear(t *testing.T) {
	m := open(t, Options{})
	_, cmd := m.Update(key("b"))
	if cmd == nil {
		t.Fatal("resolve did not start an engine call")
	}
	if !strings.Contains(m.Render(), "Working") {
		t.Fatal("no busy indicator while resolving")
	}
	drive(t, m, cmd)
	s := m.Snapshot()
	if s.Resolution != "B" || s.Count != 14 || s.Index != 0 || !strings.Contains(ansi.Strip(m.Render()), "End shows the outcome") {
		t.Fatalf("after resolve B the step stays put, with a hint: %+v\n%s", s, ansi.Strip(m.Render()))
	}
	press(t, m, "end")
	s = m.Snapshot()
	if s.Index != 13 || !s.Converged || len(s.Conflicts) != 0 {
		t.Fatalf("outcome of resolve B: %+v", s)
	}
	if out := ansi.Strip(m.Render()); !strings.Contains(out, "Resolved with B") || strings.Contains(out, "End shows the outcome") {
		t.Fatalf("at the end the hint should go, the notice stay:\n%s", out)
	}
	if !strings.Contains(s.Text, "status: needs_parts") || !strings.Contains(s.Text, "Resolution: device B chosen") {
		t.Fatalf("text after resolve B:\n%s", s.Text)
	}
	if !strings.Contains(m.Render(), "resolution: B") {
		t.Fatal("header does not show the resolution")
	}

	press(t, m, "a")
	if s := m.Snapshot(); s.Resolution != "A" || !strings.Contains(s.Text, "status: complete") {
		t.Fatalf("after resolve A: %+v\n%s", s, s.Text)
	}

	press(t, m, "x")
	s = m.Snapshot()
	if s.Resolution != "" || s.Count != 11 || s.Index != 10 || len(m.res.Last().Conflicts) != 1 {
		t.Fatalf("after clear (the step is clamped to the shorter replay): %+v", s)
	}

	_, cmd = m.Update(key("x"))
	if cmd != nil || !strings.Contains(m.notice, "No resolution") {
		t.Fatalf("clearing nothing: cmd=%v notice=%q", cmd != nil, m.notice)
	}

	// From the summary, resolving lands on the new resolve step.
	press(t, m, "end", "b")
	if s := m.Snapshot(); s.Index != 10 || s.Kind != engine.KindResolve {
		t.Fatalf("resolve from the summary: %+v", s)
	}
}

func TestResolveWithoutConflictReportsAndKeepsTheReplay(t *testing.T) {
	noConflict := bytes.Replace(fixtures.Seed(), []byte(`"set": { "status": "needs_parts" }`), []byte(`"set": { "technician": "R. Ortiz" }`), 1)
	m := open(t, Options{Document: noConflict})
	before := m.Snapshot()
	press(t, m, "b")
	s := m.Snapshot()
	if s.Err == nil || s.Err.Code != engine.CodeNoConflict {
		t.Fatalf("err = %+v", s.Err)
	}
	if s.Count != before.Count || s.Resolution != "" {
		t.Fatalf("replay changed after a failed resolve: %+v", s)
	}
	if !strings.Contains(ansi.Strip(m.Render()), "error no_conflict") {
		t.Fatal("error not shown")
	}
	press(t, m, "right")
	if m.Snapshot().Err != nil {
		t.Fatal("the error should clear on the next action")
	}
}

func TestSupersededResultsAreIgnored(t *testing.T) {
	m := open(t, Options{})
	_, first := m.Update(key("a"))
	_, second := m.Update(key("b"))
	drive(t, m, second)
	drive(t, m, first) // arrives late
	if r := m.Snapshot().Resolution; r != "B" {
		t.Fatalf("resolution = %q, want the latest request (B)", r)
	}
}

func TestTextViewIsPlainAndComplete(t *testing.T) {
	m := open(t, Options{Width: 72, Height: 40})
	press(t, m, "t")
	out := m.Render()
	if strings.ContainsRune(out, '\x1b') {
		t.Fatal("text view contains escape sequences")
	}
	for _, r := range out {
		if r >= 0x2500 && r <= 0x257f {
			t.Fatalf("text view contains box drawing %q", r)
		}
	}
	for _, want := range []string{
		"Converged: yes",
		"Resolution: none chosen.",
		"status: conflict, 2 concurrent values",
		"- complete, from device A (Technician tablet)",
		"- needs_parts, from device B (Dispatch console), shown by default",
		"filter_code: F7, from device A (Technician tablet)",
		"replacement_count: 2, from device B (Dispatch console)",
		"id: WO-48213",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("text view lacks %q:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if width(line) > 72 {
			t.Errorf("line wider than the screen: %q", line)
		}
	}
	if m.Snapshot().Mode != ModeText {
		t.Fatal("mode not text")
	}
	press(t, m, "t")
	if !strings.Contains(m.Render(), "╭") {
		t.Fatal("t did not return to the lanes")
	}
	press(t, m, "t", "esc")
	if m.Snapshot().Mode != ModeLanes {
		t.Fatal("esc did not leave the text view")
	}
}

func TestFinalTextWhenTheDevicesDiffer(t *testing.T) {
	// Deliver only A1 to B: the replicas never converge.
	partial := bytes.Replace(fixtures.Seed(), []byte(`,
    { "change": "A2", "to": "B" },
    { "change": "B1", "to": "A" },
    { "change": "B2", "to": "A" }`), nil, 1)
	m := open(t, Options{Document: partial})
	text := m.Snapshot().Text
	for _, want := range []string{"Converged: no", "Work order on device A (Technician tablet):", "Work order on device B (Dispatch console):", "Conflicts: none."} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	press(t, m, "end")
	if !strings.Contains(m.Render(), "DIVERGED") {
		t.Error("summary does not say the devices diverged")
	}
}

func TestViewSetsOnlyContent(t *testing.T) {
	check := func(label string, v tea.View) {
		t.Helper()
		if v.Content == "" {
			t.Fatalf("%s: empty content", label)
		}
		rv := reflect.ValueOf(v)
		for i := range rv.NumField() {
			name := rv.Type().Field(i).Name
			if name != "Content" && !rv.Field(i).IsZero() {
				t.Errorf("%s: View sets %s; only Content may be set", label, name)
			}
		}
	}
	loading := New(Options{Engine: &enginetest.Fake{}})
	check("loading", loading.View())
	m := open(t, Options{Native: true})
	check("lanes", m.View())
	press(t, m, "?")
	check("help", m.View())
	press(t, m, "?", "t")
	check("text", m.View())
	failed := New(Options{Engine: &enginetest.Fake{FailWith: errors.New("boom")}})
	drive(t, failed, failed.Init())
	check("error", failed.View())
}

func TestEveryScreenIsSafeAndFits(t *testing.T) {
	sizes := [][2]int{{100, 30}, {60, 30}, {80, 24}, {40, 15}, {120, 40}, {300, 120}, {20, 5}}
	for _, name := range fixtures.Names() {
		doc, _ := fixtures.Get(name)
		for _, choose := range []string{"", "B"} {
			m := open(t, Options{Document: doc, Native: true})
			if choose != "" {
				press(t, m, "b")
			}
			for _, sz := range sizes {
				_, _ = m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
				for i := range m.Snapshot().Count {
					act(t, m, ActionMsg{Kind: ActSeek, Index: i})
					for _, mode := range []string{"lanes", "help", "text"} {
						m.help, m.mode = mode == "help", map[bool]string{true: ModeText, false: ModeLanes}[mode == "text"]
						assertScreen(t, m.Render(), sz[0], sz[1], name, choose, i, mode)
					}
				}
			}
			m.help, m.mode = false, ModeLanes
		}
	}
}

func assertScreen(t *testing.T, out string, w, h int, ctx ...any) {
	t.Helper()
	if err := safetext.VerifyFrame(out); err != nil {
		t.Fatalf("%v: unsafe frame: %v", ctx, err)
	}
	lines := strings.Split(out, "\n")
	if len(lines) > h {
		t.Fatalf("%v: %d lines on a %d-line screen", ctx, len(lines), h)
	}
	for _, l := range lines {
		if width(l) > w {
			t.Fatalf("%v: line of width %d on a %d-column screen: %q", ctx, width(l), w, ansi.Strip(l))
		}
	}
}

func TestHostileTextIsCleaned(t *testing.T) {
	evil := "\x1b]0;owned\x07\x1b[2J\x1b[?1049h" + string(rune(0x9b)) + "6n" + string(rune(0x202e)) + "x"
	fake := &enginetest.Fake{Hook: func(r *engine.Result) {
		for i := range r.Frames {
			f := &r.Frames[i]
			f.Title, f.Detail, f.Connection = evil, evil, evil
			if f.Event != nil {
				f.Event.Change, f.Event.Outcome = evil, evil
			}
			for d, rep := range f.Replicas {
				rep.Label = evil
				rep.Changes = append(rep.Changes, evil)
				rep.Queued = []string{evil}
				rep.Heads = []string{evil}
				for j := range rep.WorkOrder {
					rep.WorkOrder[j].Key = evil
					raw, _ := json.Marshal(evil)
					rep.WorkOrder[j].Value = raw
					for k := range rep.WorkOrder[j].Values {
						rep.WorkOrder[j].Values[k].Value = raw
						rep.WorkOrder[j].Values[k].Device = evil
					}
				}
				f.Replicas[d] = rep
			}
		}
	}}
	m := open(t, Options{Engine: fake, Native: true})
	for i := range m.Snapshot().Count {
		act(t, m, ActionMsg{Kind: ActSeek, Index: i})
		for _, mode := range []string{ModeLanes, ModeText} {
			m.mode = mode
			out := m.Render()
			assertScreen(t, out, DefaultWidth, DefaultHeight, "hostile", i, mode)
		}
	}
	if err := safetext.VerifyFrame(m.Snapshot().Text); err != nil || strings.Contains(m.Snapshot().Text, "\n\x1b") {
		t.Fatalf("text not clean: %v", err)
	}
}

func TestLanesSplitOnDisconnectAndRejoinWhenConverged(t *testing.T) {
	rows := func(m *Model) []string {
		return strings.Split(ansi.Strip(strings.Join(m.timeline(100, true), "\n")), "\n")
	}
	m := open(t, Options{})
	r := rows(m)
	if !strings.Contains(r[rowLabel], "base") || !strings.Contains(r[rowLabel], "A1→B") {
		t.Fatalf("labels: %q", r[rowLabel])
	}
	if !strings.Contains(r[rowA], "Technician tablet") || !strings.Contains(r[rowB], "Dispatch console") {
		t.Fatalf("lanes are not labelled: %q / %q", r[rowA], r[rowB])
	}
	for row, glyphs := range map[int]string{rowA: "╭●┬▲╮", rowM: "●┤│├", rowB: "╰●▼┴╯"} {
		for _, g := range glyphs {
			if !strings.ContainsRune(r[row], g) {
				t.Errorf("row %d lacks %q: %q", row, g, r[row])
			}
		}
	}
	// The shared lane splits before the first edit and rejoins after the
	// delivery that converges the replicas.
	col := func(s, glyph string, last bool) int {
		i := strings.Index(s, glyph)
		if last {
			i = strings.LastIndex(s, glyph)
		}
		return width(s[:max(i, 0)])
	}
	if col(r[rowM], "┤", false) > col(r[rowA], "●", false) || col(r[rowM], "├", false) < col(r[rowA], "▲", true) {
		t.Errorf("split/rejoin out of place:\n%s", strings.Join(r, "\n"))
	}
	if !strings.Contains(r[rowPtr], "↑") {
		t.Error("no current-step pointer")
	}

	rev, _ := fixtures.Get("reverse")
	r = rows(open(t, Options{Document: rev}))
	if !strings.ContainsRune(r[rowA], '△') || !strings.ContainsRune(r[rowB], '▽') || !strings.ContainsRune(r[rowM], '╎') {
		t.Errorf("queued deliveries not marked:\n%s", strings.Join(r, "\n"))
	}
	dup, _ := fixtures.Get("duplicate")
	r = rows(open(t, Options{Document: dup}))
	if !strings.ContainsRune(r[rowB], '×') {
		t.Errorf("duplicate delivery not marked:\n%s", strings.Join(r, "\n"))
	}
	m = open(t, Options{})
	press(t, m, "b")
	r = rows(m)
	if !strings.ContainsRune(r[rowM], '◆') || strings.Count(r[rowM], "├") != 2 || strings.Count(r[rowM], "┤") != 2 {
		t.Errorf("resolution should rejoin, split for R1 and rejoin again:\n%s", strings.Join(r, "\n"))
	}
}

func TestPanelsShowEveryConcurrentValue(t *testing.T) {
	m := open(t, Options{})
	press(t, m, "end")
	out := ansi.Strip(m.Render())
	for _, want := range []string{"A · Technician tablet", "B · Dispatch console", "≠ 2 concurrent values", "complete", "needs_parts (shown)", "from A", "from B"} {
		if !strings.Contains(out, want) {
			t.Errorf("panels lack %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "≠ 2 concurrent values") != 2 {
		t.Error("both replicas should show the conflict")
	}
	// Small screens keep the conflict and drop untouched fields first.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 40, Height: 15})
	small := ansi.Strip(m.Render())
	if !strings.Contains(small, "needs_parts") || !strings.Contains(small, "more rows") {
		t.Errorf("small screen lost the conflict:\n%s", small)
	}
}

func TestExportNativeWritesTheFile(t *testing.T) {
	dir := t.TempDir()
	m := open(t, Options{Native: true, ExportDir: dir})
	press(t, m, "b", "e")
	path := filepath.Join(dir, "splitshift-replay-WO-48213.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Schema     string             `json:"schema"`
		Resolution *engine.Resolution `json:"resolution"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || doc.Schema != engine.ReplaySchema || doc.Resolution == nil || doc.Resolution.Choose != "B" {
		t.Fatalf("export = %s (%v)", data, err)
	}
	if !strings.Contains(m.notice, "splitshift-replay-WO-48213.json") {
		t.Fatalf("notice = %q", m.notice)
	}
	// Loading the export back gives the same final text.
	text := m.Snapshot().Text
	act(t, m, ActionMsg{Kind: ActLoad, Document: data})
	if s := m.Snapshot(); s.Text != text || s.Resolution != "B" || s.Index != s.Count-1 || !strings.Contains(m.notice, "replay (verified)") {
		t.Fatalf("reloaded export: %+v notice=%q", s, m.notice)
	}
}

func TestExportForTheWebIsTakenOnce(t *testing.T) {
	m := open(t, Options{})
	if _, _, ok := m.TakeExport(); ok {
		t.Fatal("export before asking")
	}
	act(t, m, ActionMsg{Kind: ActExport})
	data, name, ok := m.TakeExport()
	if !ok || name != "splitshift-replay-WO-48213.json" || !json.Valid(data) {
		t.Fatalf("export = %v %q", ok, name)
	}
	if _, _, ok := m.TakeExport(); ok {
		t.Fatal("export returned twice")
	}
}

func TestQuitOnlyNatively(t *testing.T) {
	for _, k := range []string{"q", "ctrl+c"} {
		native := open(t, Options{Native: true})
		_, cmd := native.Update(key(k))
		if cmd == nil {
			t.Fatalf("%s: native model did not quit", k)
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatalf("%s: command is not tea.Quit", k)
		}
		web := open(t, Options{})
		if _, cmd := web.Update(key(k)); cmd != nil {
			t.Fatalf("%s: web model must not quit", k)
		}
	}
}

func TestLoadAndReset(t *testing.T) {
	m := open(t, Options{})
	rev, _ := fixtures.Get("reverse")
	act(t, m, ActionMsg{Kind: ActLoad, Document: rev})
	if s := m.Snapshot(); s.Index != s.Count-1 || !strings.Contains(m.notice, "Loaded fixture") {
		t.Fatalf("load: %+v %q", s, m.notice)
	}
	act(t, m, ActionMsg{Kind: ActLoad, Document: []byte(`{"not":`)})
	if s := m.Snapshot(); s.Err == nil || s.Err.Code != engine.CodeInvalidJSON || s.Count != 11 {
		t.Fatalf("bad load: %+v", s)
	}
	press(t, m, "b", "t")
	act(t, m, ActionMsg{Kind: ActReset})
	if s := m.Snapshot(); s.Index != 0 || s.Resolution != "" || s.Mode != ModeLanes || s.Err != nil {
		t.Fatalf("reset: %+v", s)
	}
}

func TestHelp(t *testing.T) {
	m := open(t, Options{Native: true})
	press(t, m, "?")
	if out := ansi.Strip(m.Render()); !strings.Contains(out, "Keys") || !strings.Contains(out, "quit") {
		t.Fatalf("help not shown:\n%s", out)
	}
	press(t, m, "esc")
	if m.help {
		t.Fatal("esc did not close help")
	}
	press(t, m, "t", "?")
	if !m.help || m.Snapshot().Mode != ModeLanes {
		t.Fatal("? in the text view should open help on the lanes screen")
	}
	web := open(t, Options{})
	if strings.Contains(ansi.Strip(web.Render()), "quit") {
		t.Fatal("the web help line must not offer quit")
	}
}

func TestOpeningFailureIsShown(t *testing.T) {
	m := New(Options{Engine: &enginetest.Fake{FailWith: &engine.Error{Code: engine.CodeUnavailable, Message: "no core"}}})
	if !strings.Contains(m.Render(), "Loading") {
		t.Fatal("no loading screen before the first result")
	}
	drive(t, m, m.Init())
	out := ansi.Strip(m.Render())
	if !strings.Contains(out, "could not run") || !strings.Contains(out, "engine_unavailable: no core") || m.Snapshot().Ready {
		t.Fatalf("failure screen:\n%s", out)
	}
	act(t, m, ActionMsg{Kind: ActNext}) // must not panic without a replay
	act(t, m, ActionMsg{Kind: ActExport})
	if m.Snapshot().Err == nil {
		t.Fatal("export without a replay should fail")
	}
}

func TestExportFileName(t *testing.T) {
	cases := map[string]string{
		"WO-48213":         "splitshift-replay-WO-48213.json",
		"../../etc/passwd": "splitshift-replay-etc-passwd.json",
		"a b/c\\d":         "splitshift-replay-a-b-c-d.json",
		"":                 "splitshift-replay-replay.json",
		"...":              "splitshift-replay-replay.json",
		"7":                "splitshift-replay-7.json",
	}
	for in, want := range cases {
		if got := ExportFileName(in); got != want {
			t.Errorf("ExportFileName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := ExportFileName(strings.Repeat("x", 200)); len(got) > len("splitshift-replay-.json")+64 {
		t.Errorf("long id not capped: %q", got)
	}
}

// TestRunsInsideABubbleTeaProgram drives the model through a real program
// with scripted input and checks that it never switches to the alternate
// screen.
func TestRunsInsideABubbleTeaProgram(t *testing.T) {
	m := New(Options{Engine: &enginetest.Fake{}, Native: true})
	var out bytes.Buffer
	p := tea.NewProgram(m,
		tea.WithInput(strings.NewReader("ll]q")),
		tea.WithOutput(&out),
		tea.WithWindowSize(100, 30),
		tea.WithoutSignalHandler(),
	)
	done := make(chan error, 1)
	go func() {
		_, err := p.Run()
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("program: %v", err)
		}
	case <-time.After(10 * time.Second):
		p.Kill()
		t.Fatal("program did not quit on q")
	}
	if bytes.Contains(out.Bytes(), []byte("\x1b[?1049h")) {
		t.Fatal("the program switched to the alternate screen")
	}
}
