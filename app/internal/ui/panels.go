package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
)

// panels draws the two replica panels side by side. Rows are aligned by key,
// so the same field sits on the same line in both panels and differences
// stand out. maxLines > 0 caps the height, cutting field rows first.
func (m *Model) panels(f engine.Frame, w int, lv layout, maxLines int) []string {
	a, b := f.Replicas[engine.DeviceA], f.Replicas[engine.DeviceB]
	var pw, inner int
	if lv.borders {
		pw = (w - 2) / 2
		inner = pw - 4
	} else {
		pw = (w - 3) / 2
		inner = pw
	}
	if inner < 8 {
		inner, pw = 8, 8
	}

	keys := unionKeys(a, b)
	keyW := 4
	for _, k := range keys {
		keyW = max(keyW, width(clean(k)))
	}
	keyW = min(keyW, max(6, inner*9/20))
	cols := columns{inner: inner, key: keyW, wide: inner >= 40, narrow: inner < 30}
	cols.tag = 1
	for _, r := range []engine.Replica{a, b} {
		for _, fl := range r.WorkOrder {
			for _, v := range fl.Values {
				cols.tag = max(cols.tag, width(cols.tagFor(v.Device)))
			}
		}
	}

	hl := highlights(f)
	var blocks []block
	for _, k := range keys {
		fa, okA := fieldOf(a, k)
		fb, okB := fieldOf(b, k)
		bl := block{left: cols.field(k, fa, okA), right: cols.field(k, fb, okB), prio: priority(fa, fb)}
		for len(bl.left) < len(bl.right) {
			bl.left = append(bl.left, "")
		}
		for len(bl.right) < len(bl.left) {
			bl.right = append(bl.right, "")
		}
		blocks = append(blocks, bl)
	}
	metaL := cols.meta(a, hl[engine.DeviceA], lv)
	metaR := cols.meta(b, hl[engine.DeviceB], lv)

	chrome := 1 // title line
	if lv.borders {
		chrome = 2
	}
	rows := 0
	for _, bl := range blocks {
		rows += len(bl.left)
	}
	if avail := max(maxLines-chrome, 1); maxLines > 0 && rows+len(metaL) > avail {
		keepMeta := len(metaL)
		if avail-keepMeta < 2 {
			keepMeta = 0
		}
		metaL, metaR = metaL[:keepMeta], metaR[:keepMeta]
		blocks = squeeze(blocks, max(avail-keepMeta-1, 0), rows)
	}
	var left, right []string
	for _, bl := range blocks {
		left, right = append(left, bl.left...), append(right, bl.right...)
	}
	left, right = append(left, metaL...), append(right, metaR...)

	titleA := paintBold(toneA, "A") + paint(toneA, " · "+clean(a.Label))
	titleB := paintBold(toneB, "B") + paint(toneB, " · "+clean(b.Label))
	var out []string
	if lv.borders {
		out = append(out, boxTop(titleA, pw, toneA)+"  "+boxTop(titleB, pw, toneB))
		for i := range left {
			out = append(out, boxRow(left[i], inner, toneA)+"  "+boxRow(right[i], inner, toneB))
		}
		out = append(out, boxBottom(pw, toneA)+"  "+boxBottom(pw, toneB))
		return out
	}
	divider := " " + paint(toneMuted, "│") + " "
	out = append(out, fit(titleA, pw)+divider+fit(titleB, pw))
	for i := range left {
		out = append(out, fit(left[i], pw)+divider+fit(right[i], pw))
	}
	return out
}

// block is one key's rows in both panels.
type block struct {
	left, right []string
	prio        int
}

// priority ranks a key for small screens: concurrent values first, then
// values edited since the base, then untouched base values.
func priority(fields ...engine.Field) int {
	p := 0
	for _, f := range fields {
		if f.Conflict() {
			return 2
		}
		if len(f.Values) == 1 && f.Values[0].Device != engine.DeviceBase && f.Values[0].Device != "" {
			p = 1
		}
	}
	return p
}

// squeeze keeps the most important blocks that fit in room rows (in their
// original order) and adds a line counting the rows left out.
func squeeze(blocks []block, room, total int) []block {
	keep := make([]bool, len(blocks))
	used := 0
	for prio := 2; prio >= 0; prio-- {
		for i, bl := range blocks {
			if bl.prio == prio && !keep[i] && used+len(bl.left) <= room {
				keep[i] = true
				used += len(bl.left)
			}
		}
	}
	var out []block
	for i, bl := range blocks {
		if keep[i] {
			out = append(out, bl)
		}
	}
	more := paint(toneMuted, fmt.Sprintf("… %d more rows · t for the text view", total-used))
	return append(out, block{left: []string{more}, right: []string{""}})
}

func boxTop(title string, pw int, t tone) string {
	title = truncate(title, pw-5)
	fill := max(pw-5-width(title), 0)
	return paint(t, "╭─ ") + title + paint(t, " "+strings.Repeat("─", fill)+"╮")
}

func boxRow(content string, inner int, t tone) string {
	return paint(t, "│") + " " + fit(content, inner) + " " + paint(t, "│")
}

func boxBottom(pw int, t tone) string {
	return paint(t, "╰"+strings.Repeat("─", max(pw-2, 0))+"╯")
}

// columns lays out one field row: key, value and, right-aligned, the device
// that wrote the value. Rows without a tag give the value the full width.
type columns struct {
	inner, key, tag int
	wide, narrow    bool
}

// row joins a key cell (key+1 cells wide), a value and an optional tag.
func (c columns) row(keyCell, val, tag string) string {
	return c.rowAfter(keyCell, c.key+1, val, tag)
}

func (c columns) field(key string, f engine.Field, ok bool) []string {
	name := clean(key)
	if !ok {
		return []string{fit(paint(toneMuted, name), c.key) + " " + paint(toneMuted, "—")}
	}
	if !f.Conflict() {
		by := ""
		if len(f.Values) == 1 {
			by = f.Values[0].Device
		}
		val := clean(engine.FormatValue(f.Value))
		valLook := look{}
		if by != "" && by != engine.DeviceBase {
			valLook.bold = true // edited since the base: stands out without colour
		}
		return []string{c.row(fit(name, c.key)+" ", valLook.render(val), c.tagFor(by))}
	}

	room := c.inner - c.key - 1
	head := fmt.Sprintf("≠ %d concurrent values", len(f.Values))
	if width(head) > room {
		head = fmt.Sprintf("≠ %d values", len(f.Values))
	}
	if width(head) > room {
		head = fmt.Sprintf("≠ %d", len(f.Values))
	}
	lines := []string{fit(paintBold(toneConflict, name), c.key) + " " + paintBold(toneConflict, head)}
	winner := winnerIndex(f)
	for i, v := range f.Values {
		branch := "├"
		if i == len(f.Values)-1 {
			branch = "└"
		}
		// Wide: the value lines up under the other values. Narrow: the
		// value starts right after the branch so it stays readable.
		lead, leadW := "  "+paintBold(toneConflict, branch)+paint(toneMuted, strings.Repeat("─", max(c.key-3, 0)))+" ", c.key+1
		if c.narrow {
			lead, leadW = paintBold(toneConflict, branch)+" ", 2
		}
		val := clean(engine.FormatValue(v.Value))
		tag := c.tagFor(v.Device)
		if i == winner {
			// automerge's default value: the one a plain get returns.
			if width(val)+8 <= c.valueWidthAfter(leadW, tag) {
				val += paint(toneMuted, " (shown)")
			} else {
				val += " *"
			}
		}
		lines = append(lines, c.rowAfter(lead, leadW, val, tag))
	}
	return lines
}

// valueWidth is the room for a value after the key column.
func (c columns) valueWidth(tag string) int { return c.valueWidthAfter(c.key+1, tag) }

// valueWidthAfter is the room for a value after a lead of leadW cells.
func (c columns) valueWidthAfter(leadW int, tag string) int {
	if tag == "" {
		return max(c.inner-leadW, 1)
	}
	return max(c.inner-leadW-c.tag-1, 1)
}

// rowAfter is row with a lead of any width.
func (c columns) rowAfter(lead string, leadW int, val, tag string) string {
	if tag == "" {
		return lead + fit(val, c.valueWidthAfter(leadW, tag))
	}
	return lead + fit(val, c.valueWidthAfter(leadW, tag)) + " " + fit(strings.Repeat(" ", max(c.tag-width(tag), 0))+tag, c.tag)
}

// tagFor names the device that wrote a value; values from the base work
// order carry no tag.
func (c columns) tagFor(device string) string {
	if device == "" || device == engine.DeviceBase {
		return ""
	}
	short, long := clean(device), "from "+clean(device)
	if device == engine.DeviceResolver {
		short, long = "R", "resolved"
	}
	if c.wide {
		return paintBold(deviceTone(device), long)
	}
	return paintBold(deviceTone(device), short)
}

// meta are the rows under the fields: changes, queued changes and heads.
func (c columns) meta(r engine.Replica, highlight string, lv layout) []string {
	label := func(s string) string { return fit(paint(toneMuted, s), c.key) + " " }
	var chs []string
	for _, ch := range r.Changes {
		name := clean(ch)
		if ch == highlight && highlight != "" {
			name = look{tone: toneStrong, underline: true}.render(name)
		}
		chs = append(chs, name)
	}
	queued := paint(toneMuted, "none")
	if len(r.Queued) > 0 {
		var q []string
		for _, id := range r.Queued {
			q = append(q, clean(id))
		}
		queued = paintBold(toneQueued, strings.Join(q, " ")+" · waiting for deps")
	}
	rows := []string{label("changes") + strings.Join(chs, " ")}
	if lv.queued {
		rows = append(rows, label("queued")+queued)
	} else if len(r.Queued) > 0 {
		rows[0] += " " + paintBold(toneQueued, "+queued")
	}
	if lv.heads {
		var hs []string
		for _, h := range r.Heads {
			h = clean(h)
			if len(h) > 7 {
				h = h[:7]
			}
			hs = append(hs, h)
		}
		rows = append(rows, label("heads")+paint(toneMuted, strings.Join(hs, " ")))
	}
	return rows
}

// highlights names, per replica, the change that this step added to it.
func highlights(f engine.Frame) map[string]string {
	out := map[string]string{}
	ev := f.Event
	if ev == nil {
		return out
	}
	switch {
	case f.Kind == engine.KindEdit:
		out[ev.Device] = ev.Change
	case f.Kind == engine.KindDeliver && ev.Outcome == engine.OutcomeApplied:
		out[ev.To] = ev.Change
	}
	return out
}

func unionKeys(a, b engine.Replica) []string {
	var keys []string
	for _, r := range []engine.Replica{a, b} {
		for _, f := range r.WorkOrder {
			if !slices.Contains(keys, f.Key) {
				keys = append(keys, f.Key)
			}
		}
	}
	return keys
}

func fieldOf(r engine.Replica, key string) (engine.Field, bool) {
	for _, f := range r.WorkOrder {
		if f.Key == key {
			return f, true
		}
	}
	return engine.Field{}, false
}

// winnerIndex finds automerge's default value among the concurrent values.
func winnerIndex(f engine.Field) int {
	want := compactJSON(f.Value)
	for i, v := range f.Values {
		if bytes.Equal(compactJSON(v.Value), want) {
			return i
		}
	}
	return -1
}

func compactJSON(raw json.RawMessage) []byte {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return raw
	}
	return b.Bytes()
}
