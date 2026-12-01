// Package engine runs the Split Shift replay core, a Rust automerge program
// compiled to wasm32-wasip1, and decodes its JSON protocol.
//
// The core reads one JSON request on stdin and writes one JSON response on
// stdout. Core runs it in-process with wazero (pure Go, no cgo). The Engine
// interface lets the UI and web adapter be tested with fakes.
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Protocol limits.
const (
	// MaxInputBytes caps the request written to the core's stdin.
	MaxInputBytes = 1 << 20
	// MaxDocumentBytes caps a fixture or replay document.
	MaxDocumentBytes = 256 << 10
)

// Document schemas.
const (
	FixtureSchema = "splitshift.fixture.v1"
	ReplaySchema  = "splitshift.replay.v1"
)

// Error codes. The first group comes from the core; the rest are added here.
const (
	CodeInvalidJSON    = "invalid_json"
	CodeInvalidFixture = "invalid_fixture"
	CodeInvalidReplay  = "invalid_replay"
	CodeNoConflict     = "no_conflict"
	CodeReplayMismatch = "replay_mismatch"
	CodeTooLarge       = "too_large"

	CodeInvalidRequest = "invalid_request"
	CodeTimeout        = "timeout"
	CodeInternal       = "internal"
	CodeUnavailable    = "engine_unavailable"
)

// Error is a structured failure with a stable code.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// AsError returns err as an *Error, wrapping unknown errors as internal.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Code: CodeInternal, Message: err.Error()}
}

// Engine runs replays. *Core implements it with the real core.
type Engine interface {
	// Replay runs a fixture. choose is "" (no resolution), "A" or "B".
	Replay(ctx context.Context, fixture []byte, choose string) (*Result, error)
	// Load re-runs an exported replay and verifies it against its recording.
	Load(ctx context.Context, replay []byte) (*Result, error)
}

// Result is a successful replay.
type Result struct {
	Frames []Frame         `json:"frames"`
	Final  json.RawMessage `json:"final"`
	Export json.RawMessage `json:"export"`
}

// Last returns the final frame.
func (r *Result) Last() Frame {
	if r == nil || len(r.Frames) == 0 {
		return Frame{}
	}
	return r.Frames[len(r.Frames)-1]
}

// Frame is one replay step.
type Frame struct {
	Index      int                `json:"index"`
	Kind       string             `json:"kind"`
	Title      string             `json:"title"`
	Detail     string             `json:"detail"`
	Connection string             `json:"connection"`
	Event      *Event             `json:"event"`
	Replicas   map[string]Replica `json:"replicas"`
	Conflicts  []Conflict         `json:"conflicts"`
	Converged  bool               `json:"converged"`
}

// Frame kinds, connection states, delivery outcomes and devices.
const (
	KindBase    = "base"
	KindFork    = "fork"
	KindEdit    = "edit"
	KindDeliver = "deliver"
	KindResolve = "resolve"
	KindSummary = "summary"

	ConnConnected = "connected"
	ConnOffline   = "offline"
	ConnSyncing   = "syncing"
	ConnConverged = "converged"

	OutcomeApplied   = "applied"
	OutcomeQueued    = "queued"
	OutcomeDuplicate = "duplicate"
	OutcomeAuthored  = "authored"

	DeviceA        = "A"
	DeviceB        = "B"
	DeviceBase     = "base"
	DeviceResolver = "resolver"
)

// Event describes what happened in a step. Missing lists, for a queued
// delivery, the changes it waits for; Released lists queued changes that an
// applied delivery made visible.
type Event struct {
	Change   string   `json:"change"`
	Device   string   `json:"device"`
	To       string   `json:"to,omitempty"`
	Outcome  string   `json:"outcome"`
	Missing  []string `json:"missing,omitempty"`
	Released []string `json:"released,omitempty"`
}

// Replica is one device's document at a step.
type Replica struct {
	Label     string   `json:"label"`
	Heads     []string `json:"heads"`
	Changes   []string `json:"changes"`
	Queued    []string `json:"queued"`
	WorkOrder []Field  `json:"work_order"`
}

// Field is one work order key with automerge's default value and every
// concurrent value returned by get_all.
type Field struct {
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value"`
	Values []FieldValue    `json:"values"`
}

// Conflict reports whether the key holds more than one concurrent value.
func (f Field) Conflict() bool { return len(f.Values) > 1 }

// FieldValue is one concurrent value and the device whose op wrote it.
type FieldValue struct {
	Value  json.RawMessage `json:"value"`
	Device string          `json:"device"`
	Op     string          `json:"op,omitempty"`
}

// Conflict is a key with concurrent values, across both replicas.
type Conflict struct {
	Key    string          `json:"key"`
	Values []ConflictValue `json:"values"`
}

// ConflictValue is one value of a conflict.
type ConflictValue struct {
	Value  json.RawMessage `json:"value"`
	Device string          `json:"device"`
}

// Check is one named acceptance check reported by the core's selftest.
type Check struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// FormatValue renders a JSON scalar for display: strings without quotes,
// everything else as written. The result is not sanitised.
func FormatValue(raw json.RawMessage) string {
	t := strings.TrimSpace(string(raw))
	if t == "" {
		return "null"
	}
	if t[0] == '"' {
		var s string
		if err := json.Unmarshal([]byte(t), &s); err == nil {
			if s == "" {
				return `""`
			}
			return s
		}
	}
	return t
}

// Resolution is the resolution recorded in a replay export.
type Resolution struct {
	Choose string   `json:"choose"`
	Keys   []string `json:"keys,omitempty"`
	Change string   `json:"change,omitempty"`
}

// ReplayMeta is what the UI needs from a replay export.
type ReplayMeta struct {
	Fixture     json.RawMessage // normalised fixture, re-run to resolve
	Resolution  *Resolution     // nil when none was chosen
	Title       string
	WorkOrderID string
}

// ParseReplayMeta extracts the fixture, resolution, title and work order id
// from a replay export.
func ParseReplayMeta(export json.RawMessage) (ReplayMeta, error) {
	var e struct {
		Fixture    json.RawMessage `json:"fixture"`
		Resolution *Resolution     `json:"resolution"`
	}
	if err := json.Unmarshal(export, &e); err != nil {
		return ReplayMeta{}, fmt.Errorf("replay export: %w", err)
	}
	if len(bytes.TrimSpace(e.Fixture)) == 0 || bytes.Equal(bytes.TrimSpace(e.Fixture), []byte("null")) {
		return ReplayMeta{}, errors.New("replay export has no fixture")
	}
	var fx struct {
		Title     string                     `json:"title"`
		WorkOrder map[string]json.RawMessage `json:"work_order"`
	}
	if err := json.Unmarshal(e.Fixture, &fx); err != nil {
		return ReplayMeta{}, fmt.Errorf("replay export fixture: %w", err)
	}
	meta := ReplayMeta{Fixture: e.Fixture, Title: fx.Title}
	if id, ok := fx.WorkOrder["id"]; ok {
		meta.WorkOrderID = FormatValue(id)
	}
	if e.Resolution != nil && e.Resolution.Choose != "" {
		meta.Resolution = e.Resolution
	}
	return meta, nil
}

// DocumentSchema returns the "schema" of a fixture or replay document after
// checking its size and that it is a JSON object.
func DocumentSchema(doc []byte) (string, error) {
	if len(doc) > MaxDocumentBytes {
		return "", &Error{Code: CodeTooLarge, Message: fmt.Sprintf("document is %d bytes; the limit is %d", len(doc), MaxDocumentBytes)}
	}
	trimmed := bytes.TrimSpace(doc)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return "", &Error{Code: CodeInvalidJSON, Message: "document must be a JSON object"}
	}
	var probe struct {
		Schema json.RawMessage `json:"schema"`
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return "", &Error{Code: CodeInvalidJSON, Message: err.Error()}
	}
	var schema string
	_ = json.Unmarshal(probe.Schema, &schema)
	return schema, nil
}

// Run executes a fixture or replay document, chosen by its schema. A replay
// is loaded and verified; a non-empty choose then re-runs its fixture with
// that resolution. Anything that is not a replay goes to the core as a
// fixture, which validates it.
func Run(ctx context.Context, e Engine, doc []byte, choose string) (*Result, error) {
	schema, err := DocumentSchema(doc)
	if err != nil {
		return nil, err
	}
	if schema != ReplaySchema {
		return e.Replay(ctx, doc, choose)
	}
	res, err := e.Load(ctx, doc)
	if err != nil || choose == "" {
		return res, err
	}
	meta, err := ParseReplayMeta(res.Export)
	if err != nil {
		return nil, &Error{Code: CodeInternal, Message: err.Error()}
	}
	return e.Replay(ctx, meta.Fixture, choose)
}

// IndentExport formats a replay export for people: indented, with a final
// newline. If indenting would push it past the size limit for loading it
// back, it stays compact.
func IndentExport(export json.RawMessage) []byte {
	var buf bytes.Buffer
	if err := json.Indent(&buf, export, "", "  "); err != nil || buf.Len() > MaxDocumentBytes {
		buf.Reset()
		if err := json.Compact(&buf, export); err != nil {
			return append(bytes.Clone(export), '\n')
		}
	}
	buf.WriteByte('\n')
	return buf.Bytes()
}

// validChoice reports whether choose is a valid resolution choice.
func validChoice(choose string) bool {
	return choose == "" || choose == DeviceA || choose == DeviceB
}
