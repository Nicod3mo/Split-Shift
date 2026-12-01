package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"

	tea "charm.land/bubbletea/v2"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
	"github.com/Nicod3mo/Split-Shift/app/internal/ui"
)

// Terminal size limits accepted from the browser.
const (
	MinCols, MaxCols = 40, 300
	MinRows, MaxRows = 15, 120
)

// actionFields is the closed action set: each type and the fields it must
// carry. Anything else is rejected.
var actionFields = map[string][]string{
	"first":            nil,
	"prev":             nil,
	"next":             nil,
	"last":             nil,
	"seek":             {"index"},
	"resolve":          {"choose"},
	"clear_resolution": nil,
	"view":             {"mode"},
	"resize":           {"cols", "rows"},
	"load":             {"document"},
	"export":           nil,
	"reset":            nil,
}

// action is one validated browser action.
type action struct {
	Type       string
	Index      int
	Choose     string
	Mode       string
	Cols, Rows int
	Document   []byte
}

// requestError is a rejected request: an HTTP status and a stable code.
type requestError struct {
	status  int
	code    string
	message string
}

func (e *requestError) Error() string { return e.code + ": " + e.message }

func invalidAction(format string, args ...any) *requestError {
	return &requestError{status: 400, code: "invalid_action", message: fmt.Sprintf(format, args...)}
}

// decodeObject decodes exactly one JSON object, keeping numbers exact.
func decodeObject(body []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("expected a JSON object")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON object")
	}
	return obj, nil
}

// parseAction validates a request body against the closed action set.
func parseAction(body []byte) (action, *requestError) {
	obj, err := decodeObject(body)
	if err != nil {
		return action{}, invalidAction("the body must be one JSON object: %v", err)
	}
	var a action
	if raw, ok := obj["type"]; !ok || json.Unmarshal(raw, &a.Type) != nil {
		return action{}, invalidAction(`"type" must be a string`)
	}
	fields, ok := actionFields[a.Type]
	if !ok {
		return action{}, invalidAction("unknown action type %q", a.Type)
	}
	for k := range obj {
		if k != "type" && !slices.Contains(fields, k) {
			return action{}, invalidAction("unknown field %q for action %q", k, a.Type)
		}
	}
	for _, f := range fields {
		if _, ok := obj[f]; !ok {
			return action{}, invalidAction("action %q needs %q", a.Type, f)
		}
	}
	switch a.Type {
	case "seek":
		if a.Index, ok = integer(obj["index"]); !ok {
			return action{}, invalidAction(`"index" must be an integer`)
		}
	case "resolve":
		if json.Unmarshal(obj["choose"], &a.Choose) != nil || (a.Choose != engine.DeviceA && a.Choose != engine.DeviceB) {
			return action{}, invalidAction(`"choose" must be "A" or "B"`)
		}
	case "view":
		if json.Unmarshal(obj["mode"], &a.Mode) != nil || (a.Mode != ui.ModeLanes && a.Mode != ui.ModeText) {
			return action{}, invalidAction(`"mode" must be "lanes" or "text"`)
		}
	case "resize":
		var okC, okR bool
		a.Cols, okC = integer(obj["cols"])
		a.Rows, okR = integer(obj["rows"])
		if !okC || !okR || a.Cols < MinCols || a.Cols > MaxCols || a.Rows < MinRows || a.Rows > MaxRows {
			return action{}, invalidAction("resize needs integer cols %d–%d and rows %d–%d", MinCols, MaxCols, MinRows, MaxRows)
		}
	case "load":
		doc := bytes.TrimSpace(obj["document"])
		if len(doc) == 0 || doc[0] != '{' {
			return action{}, invalidAction(`"document" must be a fixture or replay JSON object`)
		}
		if len(doc) > engine.MaxDocumentBytes {
			return action{}, &requestError{status: 413, code: "too_large", message: fmt.Sprintf("the document is larger than %d bytes", engine.MaxDocumentBytes)}
		}
		a.Document = doc
	}
	return a, nil
}

// parseSize reads the optional {"cols":N,"rows":N} body of a new session.
func parseSize(body []byte) (cols, rows int, rerr *requestError) {
	cols, rows = DefaultCols, DefaultRows
	if len(bytes.TrimSpace(body)) == 0 {
		return cols, rows, nil
	}
	bad := func(format string, args ...any) (int, int, *requestError) {
		return 0, 0, &requestError{status: 400, code: "invalid_request", message: fmt.Sprintf(format, args...)}
	}
	obj, err := decodeObject(body)
	if err != nil {
		return bad("the body must be empty or one JSON object: %v", err)
	}
	for k, raw := range obj {
		n, ok := integer(raw)
		switch {
		case k != "cols" && k != "rows":
			return bad("unknown field %q", k)
		case !ok:
			return bad("%q must be an integer", k)
		case k == "cols" && (n < MinCols || n > MaxCols):
			return bad("cols must be %d–%d", MinCols, MaxCols)
		case k == "rows" && (n < MinRows || n > MaxRows):
			return bad("rows must be %d–%d", MinRows, MaxRows)
		case k == "cols":
			cols = n
		default:
			rows = n
		}
	}
	return cols, rows, nil
}

// integer parses a JSON integer: a bare number token with no fraction or
// exponent (a quoted "3" is a string, not an integer).
func integer(raw json.RawMessage) (int, bool) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || (t[0] != '-' && (t[0] < '0' || t[0] > '9')) {
		return 0, false
	}
	n, err := strconv.ParseInt(string(t), 10, 32)
	if err != nil {
		return 0, false
	}
	return int(n), true
}

// message turns an action into the ui message the keyboard would produce.
func (a action) message() tea.Msg {
	switch a.Type {
	case "first":
		return ui.ActionMsg{Kind: ui.ActFirst}
	case "prev":
		return ui.ActionMsg{Kind: ui.ActPrev}
	case "next":
		return ui.ActionMsg{Kind: ui.ActNext}
	case "last":
		return ui.ActionMsg{Kind: ui.ActLast}
	case "seek":
		return ui.ActionMsg{Kind: ui.ActSeek, Index: a.Index}
	case "resolve":
		return ui.ActionMsg{Kind: ui.ActResolve, Choose: a.Choose}
	case "clear_resolution":
		return ui.ActionMsg{Kind: ui.ActClear}
	case "view":
		return ui.ActionMsg{Kind: ui.ActView, Mode: a.Mode}
	case "resize":
		return tea.WindowSizeMsg{Width: a.Cols, Height: a.Rows}
	case "load":
		return ui.ActionMsg{Kind: ui.ActLoad, Document: a.Document}
	case "export":
		return ui.ActionMsg{Kind: ui.ActExport}
	case "reset":
		return ui.ActionMsg{Kind: ui.ActReset}
	}
	return nil
}
