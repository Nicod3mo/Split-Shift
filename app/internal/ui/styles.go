package ui

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
	"github.com/Nicod3mo/Split-Shift/app/internal/safetext"
)

// Colour carries meaning, and every meaning also has a glyph or a word, so
// the screen still reads without colour (NO_COLOR, monochrome terminals,
// colour-blind users). The tones are mid-range so they hold up on both dark
// and light backgrounds; device A and B use the colour-blind-safe blue and
// orange pair.
var (
	colorA        = lipgloss.Color("#3D8BFD") // device A
	colorB        = lipgloss.Color("#DB6D28") // device B
	colorConflict = lipgloss.Color("#E5534B") // concurrent values
	colorQueued   = lipgloss.Color("#C69026") // queued delivery, offline
	colorOK       = lipgloss.Color("#2EA043") // converged
	colorResolver = lipgloss.Color("#986EE2") // resolution change
	colorMuted    = lipgloss.Color("#848D97") // duplicates, secondary text
)

type tone int

const (
	toneNone tone = iota
	toneStrong
	toneMuted
	toneA
	toneB
	toneConflict
	toneQueued
	toneOK
	toneResolver
)

func (t tone) color() color.Color {
	switch t {
	case toneMuted:
		return colorMuted
	case toneA:
		return colorA
	case toneB:
		return colorB
	case toneConflict:
		return colorConflict
	case toneQueued:
		return colorQueued
	case toneOK:
		return colorOK
	case toneResolver:
		return colorResolver
	}
	return nil
}

// look is a complete text style.
type look struct {
	tone      tone
	bold      bool
	faint     bool
	reverse   bool
	underline bool
}

func (l look) plain() bool {
	return l.tone == toneNone && !l.bold && !l.faint && !l.reverse && !l.underline
}

func (l look) render(s string) string {
	if s == "" || l.plain() {
		return s
	}
	st := lipgloss.NewStyle()
	if c := l.tone.color(); c != nil {
		st = st.Foreground(c)
	}
	if l.bold || l.tone == toneStrong {
		st = st.Bold(true)
	}
	if l.faint {
		st = st.Faint(true)
	}
	if l.reverse {
		st = st.Reverse(true)
	}
	if l.underline {
		st = st.Underline(true)
	}
	return st.Render(s)
}

func paint(t tone, s string) string     { return look{tone: t}.render(s) }
func paintBold(t tone, s string) string { return look{tone: t, bold: true}.render(s) }

// deviceTone maps a device name from the core to its tone.
func deviceTone(device string) tone {
	switch device {
	case engine.DeviceA:
		return toneA
	case engine.DeviceB:
		return toneB
	case engine.DeviceResolver:
		return toneResolver
	}
	return toneMuted
}

// clean makes untrusted text (anything from a fixture or the core) safe to
// draw: no control characters, no escape sequences.
func clean(s string) string { return safetext.Clean(s) }

// width is the display width of s, ignoring escape sequences.
func width(s string) int { return ansi.StringWidth(s) }

// truncate cuts s to at most w cells, ending with an ellipsis when cut.
func truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return ansi.Truncate(s, w, "…")
}

// fit truncates or pads s to exactly w cells.
func fit(s string, w int) string {
	s = truncate(s, w)
	if d := w - width(s); d > 0 {
		s += strings.Repeat(" ", d)
	}
	return s
}

// spread places left and right on one line of width w, right-aligned.
func spread(left, right string, w int) string {
	gap := w - width(left) - width(right)
	if gap < 1 {
		return truncate(left+" "+right, w)
	}
	return left + strings.Repeat(" ", gap) + right
}

// wrap word-wraps plain or styled text to w cells.
func wrap(s string, w int) []string {
	if w < 1 {
		w = 1
	}
	return strings.Split(ansi.Wrap(s, w, ""), "\n")
}
