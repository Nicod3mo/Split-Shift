package ui

import (
	"strings"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
)

// The timeline is a grid with one column per step and four or five rows:
//
//	rowLabel   step labels (current step highlighted, future steps dimmed)
//	rowA       device A's lane
//	rowM       the shared lane while the devices are connected or converged,
//	           and the gap the delivery connectors cross while they are apart
//	rowB       device B's lane
//	rowPtr     "↑" under the current step
//
// The shared lane splits into A and B at the disconnect and rejoins when a
// step reports the replicas converged. Edits are dots on their own lane;
// deliveries are vertical connectors from the sending lane to the receiving
// one, with a distinct head (and dashed connector) for queued and duplicate
// deliveries; the resolution change starts between the lanes.
const (
	rowLabel = iota
	rowA
	rowM
	rowB
	rowPtr
)

type cell struct {
	s string
	look
}

type grid struct {
	cells [][]cell
}

func newGrid(w, h int) *grid {
	g := &grid{cells: make([][]cell, h)}
	for y := range g.cells {
		row := make([]cell, w)
		for x := range row {
			row[x] = cell{s: " "}
		}
		g.cells[y] = row
	}
	return g
}

func (g *grid) set(x, y int, s string, l look) {
	if y < 0 || y >= len(g.cells) || x < 0 || x >= len(g.cells[y]) {
		return
	}
	g.cells[y][x] = cell{s: s, look: l}
}

// text writes one single-width rune per cell.
func (g *grid) text(x, y int, s string, l look) {
	for _, r := range s {
		ch := string(r)
		if width(ch) != 1 {
			ch = "?"
		}
		g.set(x, y, ch, l)
		x++
	}
}

// line renders a row, merging runs of equal style into one styled span.
func (g *grid) line(y int) string {
	row := g.cells[y]
	end := len(row)
	for end > 0 && row[end-1].s == " " && !row[end-1].reverse {
		end--
	}
	var b strings.Builder
	for i := 0; i < end; {
		j := i
		var run strings.Builder
		for j < end && row[j].look == row[i].look {
			run.WriteString(row[j].s)
			j++
		}
		b.WriteString(row[i].look.render(run.String()))
		i = j
	}
	return b.String()
}

func joinedState(c string) bool {
	return c == engine.ConnConnected || c == engine.ConnConverged
}

func laneRow(device string) (int, bool) {
	switch device {
	case engine.DeviceA:
		return rowA, true
	case engine.DeviceB:
		return rowB, true
	}
	return rowM, false
}

// timeline renders the lanes, windowed around the current step when the
// replay is too long for the width.
func (m *Model) timeline(w int, pointer bool) []string {
	frames := m.res.Frames
	n, cur := len(frames), m.index
	last := m.res.Last()
	nameA := clean(last.Replicas[engine.DeviceA].Label)
	nameB := clean(last.Replicas[engine.DeviceB].Label)

	// The gutter names the lanes. It gives way (down to the bare letters)
	// when that keeps columns wide enough for labels like "A1→B".
	const roomy = 5
	gutter := 3
	if w >= 72 {
		gutter = min(2+max(width(nameA), width(nameB)), 20) + 2
		if (w-gutter)/n < roomy && (w-3)/n >= roomy {
			gutter = max(3, w-roomy*n)
		}
	}
	avail := w - gutter
	cw := avail / n
	windowed := cw < 4
	if windowed {
		cw = 5
		if avail < 40 {
			cw = 4
		}
	}
	cw = min(cw, 8)
	start, count, off := 0, n, 0
	if windowed {
		count = max(1, (avail-2)/cw)
		start = max(0, min(cur-count/2, n-count))
		off = 1
	}
	end := start + count
	gw := off + count*cw + off
	rows := 4
	if pointer {
		rows = 5
	}
	g := newGrid(gw, rows)
	p := (cw - 1) / 2

	for i := start; i < end; i++ {
		f := frames[i]
		x0 := off + (i-start)*cw
		jIn := joinedState(frames[max(i-1, 0)].Connection)
		jOut := joinedState(f.Connection)
		base := look{faint: i > cur, bold: i == cur}
		shared := base
		shared.tone = toneMuted
		if f.Connection == engine.ConnConverged {
			shared.tone = toneOK
		}
		prevShared := base
		prevShared.tone = toneMuted
		if i > 0 && frames[i-1].Connection == engine.ConnConverged {
			prevShared.tone = toneOK
		}
		laneA, laneB := base, base
		laneA.tone, laneB.tone = toneA, toneB
		hline := func(y, from, to int, l look) {
			for x := from; x <= to; x++ {
				g.set(x0+x, y, "─", l)
			}
		}

		switch {
		case jIn && jOut && f.Kind == engine.KindBase && i == 0: // the lane starts here
			hline(rowM, p, cw-1, shared)
		case jIn && jOut && f.Kind == engine.KindSummary: // and ends here
			hline(rowM, 0, p, shared)
		case jIn && jOut:
			hline(rowM, 0, cw-1, shared)
		case jIn && !jOut: // disconnect: the shared lane splits in two
			g.set(x0, rowA, "╭", laneA)
			g.set(x0, rowM, "┤", prevShared)
			g.set(x0, rowB, "╰", laneB)
			hline(rowA, 1, cw-1, laneA)
			hline(rowB, 1, cw-1, laneB)
		case !jIn && !jOut:
			hline(rowA, 0, cw-1, laneA)
			hline(rowB, 0, cw-1, laneB)
		default: // converged: the lanes rejoin after this step's event
			q := 0
			if laneEvent(f) {
				q = min(max(p+1, cw-2), cw-1)
			}
			if q > 0 {
				hline(rowA, 0, q-1, laneA)
				hline(rowB, 0, q-1, laneB)
			}
			g.set(x0+q, rowA, "╮", laneA)
			g.set(x0+q, rowM, "├", shared)
			g.set(x0+q, rowB, "╯", laneB)
			stop := cw - 1
			if f.Kind == engine.KindSummary {
				stop = p
			}
			hline(rowM, q+1, stop, shared)
		}
		drawEvent(g, f, x0+p, jIn && jOut, base, shared)

		label := look{faint: i > cur}
		if i == cur {
			label = look{tone: toneStrong, reverse: true}
		}
		text := columnLabel(f, cw-1)
		lw := width(text)
		lx := min(max(x0, x0+p-(lw-1)/2), x0+cw-1-lw) // centred on the mark
		if jIn != jOut && !laneEvent(f) {
			lx = x0 // a bare split or rejoin: align with its junction
		}
		g.text(lx, rowLabel, text, label)
		if pointer && i == cur {
			g.set(x0+p, rowPtr, "↑", look{tone: toneStrong})
		}
	}
	if windowed {
		if start > 0 {
			g.set(0, rowLabel, "‹", look{tone: toneMuted})
		}
		if end < n {
			g.set(gw-1, rowLabel, "›", look{tone: toneMuted})
		}
	}

	gutterText := make([]string, rows)
	if gutter >= 6 {
		gutterText[rowA] = paintBold(toneA, "A") + " " + paint(toneA, nameA)
		gutterText[rowB] = paintBold(toneB, "B") + " " + paint(toneB, nameB)
	} else {
		gutterText[rowA] = paintBold(toneA, "A")
		gutterText[rowB] = paintBold(toneB, "B")
	}
	out := make([]string, rows)
	for y := range rows {
		out[y] = fit(gutterText[y], gutter-1) + " " + g.line(y)
	}
	return out
}

// laneEvent reports whether the step draws on the separate lanes.
func laneEvent(f engine.Frame) bool {
	return f.Event != nil && (f.Kind == engine.KindDeliver || f.Kind == engine.KindEdit)
}

func drawEvent(g *grid, f engine.Frame, x int, joined bool, base, shared look) {
	ev := f.Event
	switch f.Kind {
	case engine.KindBase:
		l := shared
		l.bold = true
		g.set(x, rowM, "●", l)
	case engine.KindEdit:
		if ev == nil {
			return
		}
		l := base
		l.tone = deviceTone(ev.Device)
		y, ok := laneRow(ev.Device)
		if !ok || joined {
			y = rowM
		}
		g.set(x, y, "●", l)
	case engine.KindDeliver:
		if ev == nil {
			return
		}
		dst, ok := laneRow(ev.To)
		if !ok || ev.To == ev.Device {
			return
		}
		l := base
		l.tone = deliveryTone(ev)
		head := headGlyph(ev.Outcome, dst)
		if joined {
			g.set(x, rowM, head, l)
			return
		}
		connector := "│"
		if ev.Outcome != engine.OutcomeApplied {
			connector = "╎"
		}
		src, fromLane := laneRow(ev.Device)
		if fromLane {
			sl := base
			sl.tone = deviceTone(ev.Device)
			stub := "┴"
			if src == rowA {
				stub = "┬"
			}
			g.set(x, src, stub, sl)
		} else {
			g.set(x, rowM, connector, l) // the resolver sits between the lanes
		}
		for y := min(src, dst) + 1; y < max(src, dst); y++ {
			g.set(x, y, connector, l)
		}
		g.set(x, dst, head, l)
	case engine.KindResolve:
		l := base
		l.tone, l.bold = toneResolver, true
		g.set(x, rowM, "◆", l)
	case engine.KindSummary:
		if joined || joinedState(f.Connection) {
			l := shared
			l.bold = true
			g.set(x, rowM, "●", l)
			return
		}
		l := base
		l.tone = toneMuted
		g.set(x, rowA, "○", l)
		g.set(x, rowB, "○", l)
	}
}

func deliveryTone(ev *engine.Event) tone {
	switch ev.Outcome {
	case engine.OutcomeQueued:
		return toneQueued
	case engine.OutcomeDuplicate:
		return toneMuted
	}
	return deviceTone(ev.Device)
}

func headGlyph(outcome string, dst int) string {
	switch outcome {
	case engine.OutcomeApplied:
		if dst == rowA {
			return "▲"
		}
		return "▼"
	case engine.OutcomeQueued:
		if dst == rowA {
			return "△"
		}
		return "▽"
	case engine.OutcomeDuplicate:
		return "×"
	}
	return "●"
}

func columnLabel(f engine.Frame, maxw int) string {
	var s string
	switch f.Kind {
	case engine.KindBase:
		s = "base"
	case engine.KindFork:
		s = "fork"
	case engine.KindSummary:
		s = "end"
	default:
		if f.Event == nil {
			return ""
		}
		s = clean(f.Event.Change)
		if f.Kind == engine.KindDeliver {
			if full := s + "→" + clean(f.Event.To); width(full) <= maxw {
				s = full
			}
		}
	}
	return truncateNoTail(s, maxw)
}

func truncateNoTail(s string, w int) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= w {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}
