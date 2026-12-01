package ui

import (
	"fmt"
	"strings"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
)

// Render returns the screen as styled text: at most height lines, each at
// most width cells. Styling is SGR only.
func (m *Model) Render() string {
	w, h := m.size()
	var lines []string
	switch {
	case m.res == nil:
		lines = m.renderEmpty(w)
	case m.mode == ModeText:
		lines = m.renderText(w, h)
	default:
		lines = m.renderLanes(w, h)
	}
	if len(lines) > h {
		lines = lines[:h]
	}
	for i, l := range lines {
		lines[i] = truncate(l, w)
	}
	return strings.Join(lines, "\n")
}

// layout holds the optional parts of the lanes screen. When the terminal is
// short, parts are dropped in order until everything fits.
type layout struct {
	spacers bool // blank lines between sections
	legend  bool // glyph legend above the timeline
	pointer bool // "↑" under the current step
	detail  int  // lines of step detail
	borders bool // boxed replica panels
	heads   bool // heads row in the panels
	queued  bool // separate queued row in the panels
}

func (m *Model) renderLanes(w, h int) []string {
	boxed := w >= 64
	levels := []layout{
		{spacers: true, legend: true, pointer: true, detail: 3, borders: boxed, heads: true, queued: true},
		{legend: true, pointer: true, detail: 3, borders: boxed, heads: true, queued: true},
		{pointer: true, detail: 3, borders: boxed, heads: true, queued: true},
		{pointer: true, detail: 2, borders: boxed, queued: true},
		{detail: 2, borders: boxed, queued: true},
		{detail: 1, borders: boxed, queued: true},
		{detail: 1, queued: true},
		{detail: 1},
	}
	for _, lv := range levels {
		if lines := m.composeLanes(w, h, lv, false); len(lines) <= h {
			return lines
		}
	}
	return m.composeLanes(w, h, levels[len(levels)-1], true)
}

// composeLanes builds the lanes screen. With squeeze, the replica panels are
// cut to the rows left over.
func (m *Model) composeLanes(w, h int, lv layout, squeeze bool) []string {
	f := m.frame()
	var out []string
	gap := func() {
		if lv.spacers {
			out = append(out, "")
		}
	}
	out = append(out, m.header(w)...)
	gap()
	if lv.legend {
		out = append(out, legend(w))
	}
	out = append(out, m.timeline(w, lv.pointer)...)
	gap()
	out = append(out, m.stepBlock(f, w, lv.detail)...)
	gap()

	tail := append(m.statusLines(w), m.helpLine(w))
	room := 0
	if squeeze {
		room = max(h-len(out)-len(tail), 3)
	}
	if m.help {
		body := m.helpBlock(w)
		if squeeze && len(body) > room {
			body = body[:room]
		}
		out = append(out, body...)
	} else {
		out = append(out, m.panels(f, w, lv, room)...)
	}
	return append(out, tail...)
}

func (m *Model) header(w int) []string {
	f := m.frame()
	n := len(m.res.Frames)
	app := paintBold(toneStrong, "SPLIT SHIFT")
	title := clean(m.meta.Title)
	if title == "" {
		title = "work order " + clean(m.meta.WorkOrderID)
	}

	conn := connectionBadge(f.Connection)
	res := m.resolutionBadge(false)
	// Steps are numbered like the frames: 0 is the base, n-1 the summary
	// (the browser client shows the same "step i / last").
	right := fmt.Sprintf("step %d/%d", m.index, n-1) + "  " + conn + "  " + res
	if width(app)+2+width(title)+2+width(right) <= w {
		return []string{spread(app+"  "+title, right, w)}
	}
	if width(title)+2+width(right) <= w { // the title matters more than the name
		return []string{spread(paintBold(toneStrong, title), right, w)}
	}
	short := fmt.Sprintf("%d/%d", m.index, n-1) + " " + conn + " " + m.resolutionBadge(true)
	if width(app)+1+width(right) > w {
		right = short
	}
	return []string{spread(app, right, w), truncate(paint(toneMuted, title), w)}
}

func connectionBadge(c string) string {
	switch c {
	case engine.ConnConnected:
		return paintBold(toneMuted, "CONNECTED")
	case engine.ConnOffline:
		return paintBold(toneQueued, "OFFLINE")
	case engine.ConnSyncing:
		return paintBold(toneStrong, "SYNCING")
	case engine.ConnConverged:
		return paintBold(toneOK, "CONVERGED")
	}
	return paintBold(toneMuted, strings.ToUpper(clean(c)))
}

func (m *Model) resolutionBadge(short bool) string {
	label := "resolution: "
	if short {
		label = "res "
	}
	if m.resolution == "" {
		return paint(toneMuted, label+"none")
	}
	return paintBold(deviceTone(m.resolution), label+clean(m.resolution))
}

func legend(w int) string {
	full := []string{
		paintBold(toneStrong, "●") + " edit",
		paintBold(toneStrong, "▲▼") + " applied",
		paintBold(toneQueued, "△▽") + " queued",
		paintBold(toneMuted, "×") + " duplicate",
		paintBold(toneResolver, "◆") + " resolution",
		paintBold(toneStrong, "↑") + " current step",
	}
	line := strings.Join(full, "   ")
	if width(line) <= w {
		return line
	}
	line = strings.Join(full[:5], "  ")
	if width(line) <= w {
		return line
	}
	return strings.Join([]string{
		paintBold(toneStrong, "●") + "edit", paintBold(toneStrong, "▲") + "applied",
		paintBold(toneQueued, "△") + "queued", paintBold(toneMuted, "×") + "dup", paintBold(toneResolver, "◆") + "res",
	}, " ")
}

// stepBlock is the current step's title, outcome and detail.
func (m *Model) stepBlock(f engine.Frame, w, detail int) []string {
	title := paintBold(toneStrong, clean(f.Title))
	badge := outcomeBadge(f)
	first := spread("▸ "+title, badge, w)
	if width("▸ "+clean(f.Title))+2+width(badge) > w {
		first = truncate("▸ "+title, w)
	}
	out := []string{first}
	if detail <= 0 || strings.TrimSpace(f.Detail) == "" {
		return out
	}
	lines := wrap(clean(f.Detail), max(w-2, 10))
	if len(lines) > detail {
		lines = lines[:detail]
		lines[detail-1] = truncate(lines[detail-1]+" …", max(w-2, 10))
	}
	for _, l := range lines {
		out = append(out, "  "+l)
	}
	return out
}

func outcomeBadge(f engine.Frame) string {
	ev := f.Event
	switch f.Kind {
	case engine.KindBase:
		return paintBold(toneMuted, "BASE")
	case engine.KindFork:
		return paintBold(toneQueued, "DISCONNECT")
	case engine.KindSummary:
		if f.Converged {
			return paintBold(toneOK, "CONVERGED")
		}
		return paintBold(toneConflict, "DIVERGED")
	}
	if ev == nil {
		return ""
	}
	switch {
	case f.Kind == engine.KindResolve:
		return paintBold(toneResolver, "RESOLUTION "+clean(ev.Change))
	case f.Kind == engine.KindEdit:
		return paintBold(deviceTone(ev.Device), "OFFLINE EDIT on "+clean(ev.Device))
	case ev.Outcome == engine.OutcomeApplied:
		s := "APPLIED on " + clean(ev.To)
		if len(ev.Released) > 0 {
			s += " · released " + clean(strings.Join(ev.Released, ", "))
		}
		return paintBold(deviceTone(ev.Device), s)
	case ev.Outcome == engine.OutcomeQueued:
		s := "QUEUED on " + clean(ev.To)
		if len(ev.Missing) > 0 {
			s += " · needs " + clean(strings.Join(ev.Missing, ", "))
		}
		return paintBold(toneQueued, s)
	case ev.Outcome == engine.OutcomeDuplicate:
		return paintBold(toneMuted, "DUPLICATE on "+clean(ev.To)+" · no-op")
	}
	return paintBold(toneMuted, strings.ToUpper(clean(ev.Outcome)))
}

func (m *Model) statusLines(w int) []string {
	switch {
	case m.busy:
		return []string{paint(toneMuted, "Working…")}
	case m.err != nil:
		msg := paintBold(toneConflict, "error "+clean(m.err.Code)) + " " + m.errorMessage()
		lines := wrap(msg, w)
		if len(lines) > 2 {
			lines = lines[:2]
		}
		return lines
	case m.notice != "":
		text := m.notice
		if m.hintEnd && m.index < len(m.res.Frames)-1 {
			text += " End shows the outcome."
		}
		return []string{paint(toneOK, clean(text))}
	}
	return nil
}

// errorMessage is the last error's message for display. Internal failures
// keep their details in the native program (they help debugging) but not in
// browser frames, which may be on a shared screen; the server logs them.
func (m *Model) errorMessage() string {
	if !m.native && m.err.Code == engine.CodeInternal {
		return "the replay engine failed; see the server log"
	}
	return clean(m.err.Message)
}

type keyHint struct{ keys, what string }

func (m *Model) hints() []keyHint {
	h := []keyHint{
		{"←/→", "step"}, {"[ ]", "scrub"}, {"a/b", "resolve"}, {"x", "clear"}, {"t", "text view"}, {"e", "export"},
	}
	if m.native {
		h = append(h, keyHint{"?", "help"}, keyHint{"q", "quit"})
	}
	return append(h, keyHint{"home/end", "first/last"})
}

func (m *Model) helpLine(w int) string {
	var line string
	for _, h := range m.hints() {
		part := paintBold(toneStrong, h.keys) + " " + paint(toneMuted, h.what)
		next := part
		if line != "" {
			next = line + "  " + part
		}
		if width(next) > w {
			break
		}
		line = next
	}
	return line
}

func (m *Model) helpBlock(w int) []string {
	k := func(keys, what string) string { return "  " + fit(paintBold(toneStrong, keys), 16) + " " + what }
	lines := []string{
		paintBold(toneStrong, "Keys"),
		k("← → or h l", "step back / forward"),
		k("home end, g G", "first / last step"),
		k("[ ]", fmt.Sprintf("scrub %d steps back / forward", ScrubStep)),
		k("a b", "resolve the conflict with device A / B"),
		k("x", "clear the resolution"),
		k("t", "text view of the final work order"),
		k("e", "export the replay as JSON"),
	}
	if m.native {
		lines = append(lines, k("? esc", "close this help"), k("q ctrl+c", "quit"))
	}
	lines = append(lines,
		paintBold(toneStrong, "Timeline"),
		"  One lane: the devices are connected or converged. Two lanes: offline or syncing.",
		"  "+paintBold(toneStrong, "●")+" edit  "+paintBold(toneStrong, "▲▼")+" delivered and applied  "+
			paintBold(toneQueued, "△▽")+" queued (missing dependency)  "+paintBold(toneMuted, "×")+" duplicate (no-op)  "+
			paintBold(toneResolver, "◆")+" resolution",
		paintBold(toneStrong, "Panels"),
		"  "+paintBold(toneConflict, "≠")+" the key holds concurrent values; each is listed with the device that wrote it.",
		"  "+paintBold(toneA, "A")+" "+paintBold(toneB, "B")+" "+paintBold(toneResolver, "R")+
			" wrote the value (device A, device B, the resolution); (shown) or * marks automerge's default value.",
	)
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, wrap(l, w)...)
	}
	return out
}

// renderEmpty is shown before the first replay arrives or when it failed.
func (m *Model) renderEmpty(w int) []string {
	out := []string{paintBold(toneStrong, "SPLIT SHIFT"), ""}
	switch {
	case m.err != nil:
		out = append(out, paintBold(toneConflict, "The replay could not run."))
		out = append(out, wrap(clean(m.err.Code)+": "+m.errorMessage(), w)...)
	default:
		out = append(out, paint(toneMuted, "Loading the replay…"))
	}
	if m.native {
		out = append(out, "", paint(toneMuted, "q quit"))
	}
	return out
}

// renderText is the accessible text view: plain text only, no colour and no
// box drawing, wrapped to the screen.
func (m *Model) renderText(w, h int) []string {
	head := "Text view of the final work order."
	if m.native {
		head += " Press t to return to the lanes."
	}
	out := wrap(head, w)
	out = append(out, "")
	for _, l := range strings.Split(m.text, "\n") {
		out = append(out, wrap(l, w)...)
	}
	if len(out) > h && h > 1 {
		hidden := len(out) - (h - 1)
		out = append(out[:h-1], fmt.Sprintf("(%d more lines; run splitshift text FILE for the full text)", hidden))
	}
	return out
}
