package ui

import (
	"fmt"
	"strings"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
)

// FinalText is the accessible view of the final work order: plain text with
// no colour and no box drawing, short lines, one "key: value" per line,
// concurrent values spelled out with the device that wrote each, and an
// explicit statement of convergence. It is what the text view shows, what
// the web adapter returns as "text", and what `splitshift text` prints.
func FinalText(res *engine.Result, meta engine.ReplayMeta) string {
	if res == nil || len(res.Frames) == 0 {
		return "No replay is loaded."
	}
	last := res.Last()
	a, b := last.Replicas[engine.DeviceA], last.Replicas[engine.DeviceB]
	labels := map[string]string{engine.DeviceA: clean(a.Label), engine.DeviceB: clean(b.Label)}

	var lines []string
	add := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }

	add("Split Shift final work order")
	if t := clean(meta.Title); t != "" {
		add("Replay: %s", t)
	}
	if meta.WorkOrderID != "" {
		add("Work order: %s", clean(meta.WorkOrderID))
	}
	if last.Converged {
		add("Converged: yes. Both devices hold the same changes.")
	} else {
		add("Converged: no. The devices still differ.")
	}
	if r := meta.Resolution; r != nil {
		change := clean(r.Change)
		if change == "" {
			change = "R1"
		}
		add("Resolution: device %s chosen. Change %s was delivered to both devices.", clean(r.Choose), change)
	} else {
		add("Resolution: none chosen.")
	}
	var conflicted []string
	for _, c := range last.Conflicts {
		conflicted = append(conflicted, clean(c.Key))
	}
	switch len(conflicted) {
	case 0:
		add("Conflicts: none.")
	case 1:
		add("Conflicts: 1 key has concurrent values: %s.", conflicted[0])
	default:
		add("Conflicts: %d keys have concurrent values: %s.", len(conflicted), strings.Join(conflicted, ", "))
	}

	add("")
	if last.Converged {
		add("Work order on both devices:")
		lines = append(lines, fieldLines(a, labels)...)
	} else {
		add("Work order on device A (%s):", labels[engine.DeviceA])
		lines = append(lines, fieldLines(a, labels)...)
		add("")
		add("Work order on device B (%s):", labels[engine.DeviceB])
		lines = append(lines, fieldLines(b, labels)...)
	}
	for _, d := range []string{engine.DeviceA, engine.DeviceB} {
		if q := last.Replicas[d].Queued; len(q) > 0 {
			ids := make([]string, len(q))
			for i, id := range q {
				ids[i] = clean(id)
			}
			add("Queued on device %s, waiting for dependencies: %s.", d, strings.Join(ids, ", "))
		}
	}
	return strings.Join(lines, "\n")
}

func fieldLines(r engine.Replica, labels map[string]string) []string {
	var out []string
	for _, f := range r.WorkOrder {
		key := clean(f.Key)
		if f.Conflict() {
			out = append(out, fmt.Sprintf("%s: conflict, %d concurrent values", key, len(f.Values)))
			winner := winnerIndex(f)
			for i, v := range f.Values {
				line := fmt.Sprintf("- %s, %s", clean(engine.FormatValue(v.Value)), whoWrote(v.Device, labels))
				if i == winner {
					line += ", shown by default"
				}
				out = append(out, line)
			}
			continue
		}
		line := key + ": " + clean(engine.FormatValue(f.Value))
		if len(f.Values) == 1 && f.Values[0].Device != engine.DeviceBase {
			line += ", " + whoWrote(f.Values[0].Device, labels)
		}
		out = append(out, line)
	}
	return out
}

func whoWrote(device string, labels map[string]string) string {
	switch device {
	case engine.DeviceA, engine.DeviceB:
		if l := labels[device]; l != "" {
			return fmt.Sprintf("from device %s (%s)", device, l)
		}
		return "from device " + device
	case engine.DeviceResolver:
		return "set by the resolution"
	case engine.DeviceBase:
		return "from the base work order"
	}
	return "from " + clean(device)
}
