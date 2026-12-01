// Package enginetest provides Fake, a deterministic in-memory engine.Engine
// that mimics the Split Shift core closely enough for UI and web tests that
// run without the real wasm: offline edits, delivery with dependency queueing
// and duplicates, every concurrent value of a key, a resolution change
// delivered to both devices, replay export and verified loading.
package enginetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
)

const (
	baseActor     = "d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0"
	resolverActor = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	resolutionID  = "R1"
)

// Fake is an engine.Engine for tests.
type Fake struct {
	// Hook, when set, may modify every successful result before it is
	// returned (for example to inject hostile text).
	Hook func(*engine.Result)
	// FailWith, when set, is returned by every call instead of a result.
	FailWith error

	mu    sync.Mutex
	calls int
}

var _ engine.Engine = (*Fake)(nil)

// Calls reports how many Replay and Load calls were made.
func (f *Fake) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *Fake) begin() error {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	return f.FailWith
}

// Replay simulates a fixture run.
func (f *Fake) Replay(ctx context.Context, fixture []byte, choose string) (*engine.Result, error) {
	if err := f.begin(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, &engine.Error{Code: engine.CodeTimeout, Message: err.Error()}
	}
	if choose != "" && choose != engine.DeviceA && choose != engine.DeviceB {
		return nil, &engine.Error{Code: engine.CodeInvalidRequest, Message: "resolution must be A or B"}
	}
	fx, err := parseFixture(fixture)
	if err != nil {
		return nil, err
	}
	res, err := simulate(fx, choose)
	if err != nil {
		return nil, err
	}
	if f.Hook != nil {
		f.Hook(res)
	}
	return res, nil
}

// Load re-runs a replay export and verifies its recorded changes and final
// state, like the core.
func (f *Fake) Load(ctx context.Context, replay []byte) (*engine.Result, error) {
	if err := f.begin(); err != nil {
		return nil, err
	}
	var r struct {
		Schema     string             `json:"schema"`
		Fixture    json.RawMessage    `json:"fixture"`
		Resolution *engine.Resolution `json:"resolution"`
		Changes    json.RawMessage    `json:"changes"`
		Final      json.RawMessage    `json:"final"`
	}
	dec := json.NewDecoder(bytes.NewReader(replay))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, &engine.Error{Code: engine.CodeInvalidReplay, Message: err.Error()}
	}
	if r.Schema != engine.ReplaySchema {
		return nil, &engine.Error{Code: engine.CodeInvalidReplay, Message: "schema must be " + engine.ReplaySchema}
	}
	choose := ""
	if r.Resolution != nil {
		choose = r.Resolution.Choose
	}
	fx, err := parseFixture(r.Fixture)
	if err != nil {
		return nil, err
	}
	res, err := simulate(fx, choose)
	if err != nil {
		return nil, err
	}
	var recomputed struct {
		Changes json.RawMessage `json:"changes"`
		Final   json.RawMessage `json:"final"`
	}
	_ = json.Unmarshal(res.Export, &recomputed)
	if !jsonEqual(recomputed.Changes, r.Changes) || !jsonEqual(recomputed.Final, r.Final) {
		return nil, &engine.Error{Code: engine.CodeReplayMismatch, Message: "recomputed changes or final state differ from the recording"}
	}
	if f.Hook != nil {
		f.Hook(res)
	}
	return res, nil
}

func jsonEqual(a, b json.RawMessage) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return false
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}

// ---- fixture ----

type kv struct {
	key string
	val json.RawMessage
}

type device struct {
	Label string `json:"label"`
	Actor string `json:"actor"`
}

type change struct {
	id     string
	device string
	actor  string
	deps   []string
	set    []kv
	op     int
}

type delivery struct {
	Change string `json:"change"`
	To     string `json:"to"`
}

type fixture struct {
	raw      json.RawMessage
	title    string
	order    []kv
	devices  map[string]device
	edits    []*change
	byID     map[string]*change
	delivery []delivery
}

func invalid(format string, args ...any) error {
	return &engine.Error{Code: engine.CodeInvalidFixture, Message: fmt.Sprintf(format, args...)}
}

func parseFixture(doc []byte) (*fixture, error) {
	if !json.Valid(doc) {
		return nil, &engine.Error{Code: engine.CodeInvalidJSON, Message: "fixture is not valid JSON"}
	}
	var top struct {
		Schema    string            `json:"schema"`
		Title     string            `json:"title"`
		WorkOrder json.RawMessage   `json:"work_order"`
		Devices   map[string]device `json:"devices"`
		Edits     []struct {
			ID     string          `json:"id"`
			Device string          `json:"device"`
			At     string          `json:"at"`
			Set    json.RawMessage `json:"set"`
		} `json:"edits"`
		Delivery []delivery `json:"delivery"`
	}
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&top); err != nil {
		return nil, invalid("%v", err)
	}
	if top.Schema != engine.FixtureSchema {
		return nil, invalid("schema must be %s", engine.FixtureSchema)
	}
	order, err := orderedObject(top.WorkOrder)
	if err != nil {
		return nil, invalid("work_order: %v", err)
	}
	idAt := slices.IndexFunc(order, func(p kv) bool { return p.key == "id" })
	if idAt < 0 {
		return nil, invalid("work_order must contain id")
	}
	order = append([]kv{order[idAt]}, slices.Delete(slices.Clone(order), idAt, idAt+1)...)
	for _, d := range []string{engine.DeviceA, engine.DeviceB} {
		if _, ok := top.Devices[d]; !ok || len(top.Devices) != 2 {
			return nil, invalid("devices must be exactly A and B")
		}
	}
	fx := &fixture{title: top.Title, order: order, devices: top.Devices, byID: map[string]*change{}, delivery: top.Delivery}
	var compact bytes.Buffer
	_ = json.Compact(&compact, doc)
	fx.raw = compact.Bytes()
	last := map[string]string{}
	for i, e := range top.Edits {
		if _, dup := fx.byID[e.ID]; dup || e.ID == "" {
			return nil, invalid("edit id %q must be unique", e.ID)
		}
		dev, ok := top.Devices[e.Device]
		if !ok {
			return nil, invalid("edit %s: unknown device %q", e.ID, e.Device)
		}
		set, err := orderedObject(e.Set)
		if err != nil || len(set) == 0 {
			return nil, invalid("edit %s: set must be a non-empty object", e.ID)
		}
		dep := "base"
		if prev, ok := last[e.Device]; ok {
			dep = prev
		}
		last[e.Device] = e.ID
		c := &change{id: e.ID, device: e.Device, actor: dev.Actor, deps: []string{dep}, set: set, op: 100 + i}
		fx.edits = append(fx.edits, c)
		fx.byID[e.ID] = c
	}
	for _, d := range fx.delivery {
		c, ok := fx.byID[d.Change]
		if !ok {
			return nil, invalid("delivery names unknown change %q", d.Change)
		}
		if d.To != engine.DeviceA && d.To != engine.DeviceB {
			return nil, invalid("delivery target %q must be A or B", d.To)
		}
		if c.device == d.To {
			return nil, invalid("change %s cannot be delivered to its own device", d.Change)
		}
	}
	return fx, nil
}

func orderedObject(raw json.RawMessage) ([]kv, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("expected an object")
	}
	var out []kv
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, kv{key, v})
	}
	return out, nil
}

// ---- simulation ----

type replica struct {
	name    string
	label   string
	present map[string]bool
	changes []string
	queued  []*change
}

type sim struct {
	fx       *fixture
	reps     map[string]*replica
	r1       *change
	resolved map[string]json.RawMessage
	frames   []engine.Frame
}

func simulate(fx *fixture, choose string) (*engine.Result, error) {
	s := &sim{fx: fx, reps: map[string]*replica{}}
	for _, d := range []string{engine.DeviceA, engine.DeviceB} {
		s.reps[d] = &replica{name: d, label: fx.devices[d].Label, present: map[string]bool{"base": true}, changes: []string{"base"}}
	}
	id := engine.FormatValue(fx.order[0].val)
	s.add(engine.KindBase, "Base work order "+id, "Actor d0d0… creates the common work order both devices start from.", nil)
	s.add(engine.KindFork, "Fork: both devices go offline", "Each device forks the base document and edits it offline.", nil)
	for _, c := range fx.edits {
		rep := s.reps[c.device]
		rep.present[c.id] = true
		rep.changes = append(rep.changes, c.id)
		s.add(engine.KindEdit, fmt.Sprintf("%s on %s: %s", c.id, rep.label, describe(c.set)),
			fmt.Sprintf("%s commits one change (%s) while offline.", c.device, c.id),
			&engine.Event{Change: c.id, Device: c.device, Outcome: engine.OutcomeAuthored})
	}
	for _, d := range fx.delivery {
		s.deliver(fx.byID[d.Change], d.To)
	}
	if choose != "" {
		if err := s.resolve(choose); err != nil {
			return nil, err
		}
	}
	conv := s.converged()
	title, detail := "Summary: converged", "Both devices hold the same changes."
	if !conv {
		title, detail = "Summary: not converged", "The devices still differ."
	}
	s.add(engine.KindSummary, title, detail, nil)
	return s.result(choose)
}

func describe(set []kv) string {
	parts := make([]string, len(set))
	for i, p := range set {
		parts[i] = p.key + " = " + engine.FormatValue(p.val)
	}
	return strings.Join(parts, ", ")
}

func (s *sim) deliver(c *change, to string) {
	rep := s.reps[to]
	ev := &engine.Event{Change: c.id, Device: c.device, To: to}
	title := fmt.Sprintf("Deliver %s (%s) to %s", c.id, describe(c.set), to)
	switch {
	case rep.present[c.id]:
		ev.Outcome = engine.OutcomeDuplicate
		s.add(engine.KindDeliver, title, fmt.Sprintf("%s already has %s; the duplicate is a no-op.", to, c.id), ev)
		return
	case len(s.missing(rep, c)) > 0:
		ev.Outcome = engine.OutcomeQueued
		ev.Missing = s.missing(rep, c)
		if !slices.Contains(rep.queued, c) {
			rep.queued = append(rep.queued, c)
		}
		s.add(engine.KindDeliver, title, fmt.Sprintf("%s queued %s until %s arrives.", to, c.id, strings.Join(ev.Missing, ", ")), ev)
		return
	}
	ev.Outcome = engine.OutcomeApplied
	s.apply(rep, c)
	s.add(engine.KindDeliver, title, fmt.Sprintf("%s applied %s.", to, c.id), ev)
}

func (s *sim) missing(rep *replica, c *change) []string {
	var out []string
	for _, d := range c.deps {
		if !rep.present[d] {
			out = append(out, d)
		}
	}
	return out
}

func (s *sim) apply(rep *replica, c *change) {
	rep.present[c.id] = true
	rep.changes = append(rep.changes, c.id)
	for progress := true; progress; {
		progress = false
		for i, q := range rep.queued {
			if len(s.missing(rep, q)) == 0 {
				rep.queued = slices.Delete(rep.queued, i, i+1)
				rep.present[q.id] = true
				rep.changes = append(rep.changes, q.id)
				progress = true
				break
			}
		}
	}
}

func (s *sim) resolve(choose string) error {
	var keys []string
	vals := map[string]json.RawMessage{}
	for _, p := range s.fx.order {
		a, okA := s.latest(nil, engine.DeviceA, p.key)
		b, okB := s.latest(nil, engine.DeviceB, p.key)
		if okA && okB {
			keys = append(keys, p.key)
			if choose == engine.DeviceA {
				vals[p.key] = a.Value
			} else {
				vals[p.key] = b.Value
			}
		}
	}
	if len(keys) == 0 {
		return &engine.Error{Code: engine.CodeNoConflict, Message: "no key has concurrent values"}
	}
	var deps []string
	for _, d := range []string{engine.DeviceA, engine.DeviceB} {
		for i := len(s.fx.edits) - 1; i >= 0; i-- {
			if s.fx.edits[i].device == d {
				deps = append(deps, s.fx.edits[i].id)
				break
			}
		}
	}
	s.r1 = &change{id: resolutionID, device: engine.DeviceResolver, actor: resolverActor, deps: deps, op: 900}
	for _, k := range keys {
		s.r1.set = append(s.r1.set, kv{k, vals[k]})
	}
	s.resolved = vals
	s.add(engine.KindResolve, fmt.Sprintf("Resolve with %s: %s", choose, describe(s.r1.set)),
		"The resolver has seen every concurrent value and writes one change, R1.",
		&engine.Event{Change: resolutionID, Device: engine.DeviceResolver, Outcome: engine.OutcomeAuthored})
	s.deliver(s.r1, engine.DeviceA)
	s.deliver(s.r1, engine.DeviceB)
	return nil
}

// latest returns the newest value device d wrote for key among the changes
// present in rep (all edits when rep is nil).
func (s *sim) latest(rep *replica, d, key string) (engine.FieldValue, bool) {
	for i := len(s.fx.edits) - 1; i >= 0; i-- {
		c := s.fx.edits[i]
		if c.device != d || (rep != nil && !rep.present[c.id]) {
			continue
		}
		for _, p := range c.set {
			if p.key == key {
				return engine.FieldValue{Value: p.val, Device: d, Op: fmt.Sprintf("%d@%s", c.op, c.actor)}, true
			}
		}
	}
	return engine.FieldValue{}, false
}

func (s *sim) keys() []kv {
	out := slices.Clone(s.fx.order)
	for _, c := range s.fx.edits {
		for _, p := range c.set {
			if !slices.ContainsFunc(out, func(o kv) bool { return o.key == p.key }) {
				out = append(out, kv{p.key, json.RawMessage("null")})
			}
		}
	}
	return out
}

func (s *sim) field(rep *replica, base kv) engine.Field {
	if s.r1 != nil && rep.present[resolutionID] {
		if v, ok := s.resolved[base.key]; ok {
			fv := engine.FieldValue{Value: v, Device: engine.DeviceResolver, Op: "900@" + resolverActor}
			return engine.Field{Key: base.key, Value: v, Values: []engine.FieldValue{fv}}
		}
	}
	var vals []engine.FieldValue
	for _, d := range []string{engine.DeviceA, engine.DeviceB} {
		if v, ok := s.latest(rep, d, base.key); ok {
			vals = append(vals, v)
		}
	}
	if len(vals) == 0 {
		vals = []engine.FieldValue{{Value: base.val, Device: engine.DeviceBase, Op: "1@" + baseActor}}
	}
	winner := vals[0]
	for _, v := range vals[1:] {
		if s.fx.devices[v.Device].Actor > s.fx.devices[winner.Device].Actor {
			winner = v
		}
	}
	return engine.Field{Key: base.key, Value: winner.Value, Values: vals}
}

func (s *sim) snapshot(rep *replica) engine.Replica {
	r := engine.Replica{Label: rep.label, Changes: slices.Clone(rep.changes), Queued: []string{}, Heads: []string{s.heads(rep)}}
	for _, q := range rep.queued {
		r.Queued = append(r.Queued, q.id)
	}
	for _, p := range s.keys() {
		r.WorkOrder = append(r.WorkOrder, s.field(rep, p))
	}
	return r
}

func (s *sim) heads(rep *replica) string {
	ids := make([]string, 0, len(rep.present))
	for id := range rep.present {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:])
}

func (s *sim) converged() bool {
	a, b := s.reps[engine.DeviceA], s.reps[engine.DeviceB]
	return s.heads(a) == s.heads(b) && len(a.queued) == 0 && len(b.queued) == 0
}

func (s *sim) add(kind, title, detail string, ev *engine.Event) {
	a, b := s.snapshot(s.reps[engine.DeviceA]), s.snapshot(s.reps[engine.DeviceB])
	conv := s.converged()
	conn := engine.ConnSyncing
	switch {
	case kind == engine.KindBase:
		conn = engine.ConnConnected
	case kind == engine.KindFork || kind == engine.KindEdit:
		conn = engine.ConnOffline
	case conv:
		conn = engine.ConnConverged
	}
	conflicts := []engine.Conflict{}
	for i, f := range a.WorkOrder {
		pick := f
		if !f.Conflict() {
			pick = b.WorkOrder[i]
		}
		if pick.Conflict() {
			c := engine.Conflict{Key: pick.Key}
			for _, v := range pick.Values {
				c.Values = append(c.Values, engine.ConflictValue{Value: v.Value, Device: v.Device})
			}
			conflicts = append(conflicts, c)
		}
	}
	s.frames = append(s.frames, engine.Frame{
		Index: len(s.frames), Kind: kind, Title: title, Detail: detail, Connection: conn, Event: ev,
		Replicas:  map[string]engine.Replica{engine.DeviceA: a, engine.DeviceB: b},
		Conflicts: conflicts, Converged: conv,
	})
}

func (s *sim) result(choose string) (*engine.Result, error) {
	last := s.frames[len(s.frames)-1]
	var final bytes.Buffer
	final.WriteString(`{"converged":`)
	final.WriteString(fmt.Sprint(last.Converged))
	heads, _ := json.Marshal(last.Replicas[engine.DeviceA].Heads)
	final.WriteString(`,"heads":`)
	final.Write(heads)
	final.WriteString(`,"work_order":{`)
	for i, f := range last.Replicas[engine.DeviceA].WorkOrder {
		if i > 0 {
			final.WriteByte(',')
		}
		k, _ := json.Marshal(f.Key)
		final.Write(k)
		final.WriteByte(':')
		final.Write(f.Value)
	}
	final.WriteString(`}}`)

	type exportChange struct {
		Label string   `json:"label"`
		Actor string   `json:"actor"`
		Hash  string   `json:"hash"`
		Deps  []string `json:"deps"`
	}
	changes := []exportChange{{Label: "base", Actor: baseActor, Hash: hash("base"), Deps: []string{}}}
	all := slices.Clone(s.fx.edits)
	if s.r1 != nil {
		all = append(all, s.r1)
	}
	for _, c := range all {
		changes = append(changes, exportChange{Label: c.id, Actor: c.actor, Hash: hash(c.id + describe(c.set)), Deps: c.deps})
	}
	var resolution *engine.Resolution
	if choose != "" {
		resolution = &engine.Resolution{Choose: choose, Change: resolutionID}
		for _, p := range s.r1.set {
			resolution.Keys = append(resolution.Keys, p.key)
		}
	}
	export, err := json.Marshal(struct {
		Schema     string             `json:"schema"`
		Fixture    json.RawMessage    `json:"fixture"`
		Resolution *engine.Resolution `json:"resolution"`
		Changes    []exportChange     `json:"changes"`
		Final      json.RawMessage    `json:"final"`
	}{engine.ReplaySchema, s.fx.raw, resolution, changes, final.Bytes()})
	if err != nil {
		return nil, err
	}
	return &engine.Result{Frames: s.frames, Final: final.Bytes(), Export: export}, nil
}

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
