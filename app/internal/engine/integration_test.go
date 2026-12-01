package engine_test

// Integration tests against the real core. They run when SPLITSHIFT_CORE_WASM
// names the built wasm or when the test binary is built with -tags embedcore
// (CI and the Dockerfile do the latter); otherwise they are skipped.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Nicod3mo/Split-Shift/app/internal/engine"
	"github.com/Nicod3mo/Split-Shift/app/internal/fixtures"
)

var (
	coreOnce sync.Once
	core     *engine.Core
	coreErr  error
)

func realCore(t *testing.T) *engine.Core {
	t.Helper()
	if os.Getenv(engine.EnvWasm) == "" && !engine.Embedded() {
		t.Skip("real core not available: set SPLITSHIFT_CORE_WASM or build with -tags embedcore")
	}
	coreOnce.Do(func() { core, coreErr = engine.New(context.Background()) })
	if coreErr != nil {
		t.Fatalf("load the core: %v", coreErr)
	}
	return core
}

func replay(t *testing.T, c *engine.Core, name, choose string) *engine.Result {
	t.Helper()
	doc, ok := fixtures.Get(name)
	if !ok {
		t.Fatalf("no fixture %s", name)
	}
	res, err := c.Replay(context.Background(), doc, choose)
	if err != nil {
		t.Fatalf("replay %s (choose %q): %v", name, choose, err)
	}
	return res
}

func field(t *testing.T, r engine.Replica, key string) engine.Field {
	t.Helper()
	for _, f := range r.WorkOrder {
		if f.Key == key {
			return f
		}
	}
	t.Fatalf("replica %s has no %s", r.Label, key)
	return engine.Field{}
}

type valueFrom struct{ value, device string }

func values(f engine.Field) []valueFrom {
	var out []valueFrom
	for _, v := range f.Values {
		out = append(out, valueFrom{engine.FormatValue(v.Value), v.Device})
	}
	slices.SortFunc(out, func(a, b valueFrom) int { return strings.Compare(a.device, b.device) })
	return out
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var e *engine.Error
	if !errors.As(err, &e) || e.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

func TestRealSelftestPasses(t *testing.T) {
	c := realCore(t)
	checks, err := c.Selftest(context.Background())
	if err != nil {
		t.Fatalf("selftest: %v (%+v)", err, checks)
	}
	if len(checks) < 5 {
		t.Fatalf("only %d checks", len(checks))
	}
	for _, ch := range checks {
		t.Logf("pass %s: %s", ch.Name, ch.Detail)
	}
	if v, err := c.Version(context.Background()); err != nil || !strings.HasPrefix(v, "splitshift-core ") {
		t.Fatalf("version = %q, %v", v, err)
	}
}

func TestRealSeedKeepsBothEditsAndBothStatusValues(t *testing.T) {
	c := realCore(t)
	res := replay(t, c, "reconnect", "")
	if n := len(res.Frames); n != 11 {
		t.Fatalf("frames = %d, want 11 (base, fork, 4 edits, 4 deliveries, summary)", n)
	}
	kinds := []string{"base", "fork", "edit", "edit", "edit", "edit", "deliver", "deliver", "deliver", "deliver", "summary"}
	for i, f := range res.Frames {
		if f.Index != i || f.Kind != kinds[i] {
			t.Fatalf("frame %d = %s (index %d), want %s", i, f.Kind, f.Index, kinds[i])
		}
	}
	if res.Frames[0].Connection != engine.ConnConnected || res.Frames[1].Connection != engine.ConnOffline {
		t.Fatalf("connection: base %s, fork %s", res.Frames[0].Connection, res.Frames[1].Connection)
	}
	last := res.Last()
	a, b := last.Replicas[engine.DeviceA], last.Replicas[engine.DeviceB]
	for _, rep := range []engine.Replica{a, b} {
		if got := values(field(t, rep, "filter_code")); !reflect.DeepEqual(got, []valueFrom{{"F7", "A"}}) {
			t.Errorf("%s filter_code = %v", rep.Label, got)
		}
		if got := values(field(t, rep, "replacement_count")); !reflect.DeepEqual(got, []valueFrom{{"2", "B"}}) {
			t.Errorf("%s replacement_count = %v", rep.Label, got)
		}
		if got := values(field(t, rep, "status")); !reflect.DeepEqual(got, []valueFrom{{"complete", "A"}, {"needs_parts", "B"}}) {
			t.Errorf("%s status (get_all) = %v, want complete (A) and needs_parts (B)", rep.Label, got)
		}
	}
	if !last.Converged || !slices.Equal(a.Heads, b.Heads) || len(a.Queued)+len(b.Queued) != 0 {
		t.Fatalf("not converged: heads %v vs %v", a.Heads, b.Heads)
	}
	if len(last.Conflicts) != 1 || last.Conflicts[0].Key != "status" || len(last.Conflicts[0].Values) != 2 {
		t.Fatalf("conflicts = %+v", last.Conflicts)
	}
	for _, f := range res.Frames[6:10] {
		if f.Event == nil || f.Event.Outcome != engine.OutcomeApplied {
			t.Fatalf("seed delivery %d: %+v", f.Index, f.Event)
		}
	}
}

func TestRealResolveBConvergesOnNeedsParts(t *testing.T) {
	c := realCore(t)
	res := replay(t, c, "reconnect", "B")
	if n := len(res.Frames); n != 14 {
		t.Fatalf("frames = %d, want 14", n)
	}
	r := res.Frames[10]
	if r.Kind != engine.KindResolve || r.Event == nil || r.Event.Change != "R1" || r.Event.Device != engine.DeviceResolver {
		t.Fatalf("resolve frame = %+v", r)
	}
	targets := []string{res.Frames[11].Event.To, res.Frames[12].Event.To}
	slices.Sort(targets)
	if !slices.Equal(targets, []string{"A", "B"}) || res.Frames[11].Event.Change != "R1" || res.Frames[12].Event.Change != "R1" {
		t.Fatalf("R1 must be delivered to both devices: %+v %+v", res.Frames[11].Event, res.Frames[12].Event)
	}
	last := res.Last()
	a, b := last.Replicas[engine.DeviceA], last.Replicas[engine.DeviceB]
	for _, rep := range []engine.Replica{a, b} {
		st := field(t, rep, "status")
		if len(st.Values) != 1 || engine.FormatValue(st.Value) != "needs_parts" {
			t.Errorf("%s status = %s %+v", rep.Label, st.Value, st.Values)
		}
		if engine.FormatValue(field(t, rep, "filter_code").Value) != "F7" || engine.FormatValue(field(t, rep, "replacement_count").Value) != "2" {
			t.Errorf("%s lost an independent edit", rep.Label)
		}
		if !slices.Contains(rep.Changes, "R1") {
			t.Errorf("%s never received R1: %v", rep.Label, rep.Changes)
		}
	}
	if !last.Converged || !slices.Equal(a.Heads, b.Heads) || len(last.Conflicts) != 0 {
		t.Fatalf("after resolving with B: converged=%v conflicts=%+v", last.Converged, last.Conflicts)
	}
	meta, err := engine.ParseReplayMeta(res.Export)
	if err != nil || meta.Resolution == nil || meta.Resolution.Choose != "B" || !slices.Contains(meta.Resolution.Keys, "status") || meta.Resolution.Change != "R1" {
		t.Fatalf("export resolution = %+v (%v)", meta.Resolution, err)
	}

	resA := replay(t, c, "reconnect", "A")
	if v := engine.FormatValue(field(t, resA.Last().Replicas[engine.DeviceB], "status").Value); v != "complete" {
		t.Fatalf("resolving with A: status = %s", v)
	}
}

// finalState is what must be identical across delivery orders.
type finalState struct {
	Converged bool
	Heads     map[string][]string
	WorkOrder map[string][]engine.Field
	Conflicts []engine.Conflict
}

func stateOf(res *engine.Result) finalState {
	last := res.Last()
	s := finalState{Converged: last.Converged, Heads: map[string][]string{}, WorkOrder: map[string][]engine.Field{}, Conflicts: last.Conflicts}
	for d, r := range last.Replicas {
		s.Heads[d] = r.Heads
		s.WorkOrder[d] = r.WorkOrder
	}
	return s
}

func TestRealReverseAndDuplicateDeliveryEndIdentical(t *testing.T) {
	c := realCore(t)
	for _, choose := range []string{"", "B"} {
		seed := replay(t, c, "reconnect", choose)
		for _, name := range []string{"reverse", "duplicate"} {
			res := replay(t, c, name, choose)
			if !reflect.DeepEqual(stateOf(res), stateOf(seed)) {
				t.Errorf("%s (choose %q) ends differently from the seed:\n%+v\nvs\n%+v", name, choose, stateOf(res), stateOf(seed))
			}
			var a, b struct {
				Final json.RawMessage `json:"final"`
			}
			_ = json.Unmarshal(res.Export, &a)
			_ = json.Unmarshal(seed.Export, &b)
			if !bytes.Equal(a.Final, b.Final) {
				t.Errorf("%s (choose %q): exported final state differs", name, choose)
			}
		}
	}
	rev := replay(t, c, "reverse", "")
	queued := false
	for _, f := range rev.Frames {
		if f.Event != nil && f.Event.Outcome == engine.OutcomeQueued && f.Event.Change == "A2" && slices.Contains(f.Event.Missing, "A1") {
			queued = true
		}
	}
	if !queued {
		t.Error("reverse delivery: A2 should be queued until A1 arrives")
	}
	dup := replay(t, c, "duplicate", "")
	dups := 0
	for _, f := range dup.Frames {
		if f.Event != nil && f.Event.Outcome == engine.OutcomeDuplicate {
			dups++
		}
	}
	if dups != 1 {
		t.Errorf("duplicate delivery: %d duplicate outcomes, want 1", dups)
	}
}

func TestRealExportLoadsBackIdentically(t *testing.T) {
	c := realCore(t)
	for _, choose := range []string{"", "B"} {
		res := replay(t, c, "reconnect", choose)
		loaded, err := c.Load(context.Background(), res.Export)
		if err != nil {
			t.Fatalf("load export (choose %q): %v", choose, err)
		}
		if !reflect.DeepEqual(loaded.Frames, res.Frames) || !bytes.Equal(loaded.Final, res.Final) || !bytes.Equal(loaded.Export, res.Export) {
			t.Fatalf("loaded replay differs from the original (choose %q)", choose)
		}
		// engine.Run routes a replay document to Load.
		viaRun, err := engine.Run(context.Background(), c, engine.IndentExport(res.Export), "")
		if err != nil || !reflect.DeepEqual(viaRun.Frames, res.Frames) {
			t.Fatalf("Run(export) = %v", err)
		}
	}
}

func TestRealTamperedReplayIsRejected(t *testing.T) {
	c := realCore(t)
	res := replay(t, c, "reconnect", "B")
	var exp struct {
		Changes []struct {
			Hash string `json:"hash"`
		} `json:"changes"`
	}
	if err := json.Unmarshal(res.Export, &exp); err != nil || len(exp.Changes) == 0 {
		t.Fatalf("export changes: %v", err)
	}
	h := exp.Changes[0].Hash
	flipped := "0" + h[1:]
	if h[0] == '0' {
		flipped = "1" + h[1:]
	}
	badHash := bytes.Replace(res.Export, []byte(`"`+h+`"`), []byte(`"`+flipped+`"`), 1)
	_, err := c.Load(context.Background(), badHash)
	wantCode(t, err, engine.CodeReplayMismatch)

	i := bytes.LastIndex(res.Export, []byte(`"needs_parts"`))
	badFinal := append(append(bytes.Clone(res.Export[:i]), []byte(`"complete"`)...), res.Export[i+len(`"needs_parts"`):]...)
	_, err = c.Load(context.Background(), badFinal)
	wantCode(t, err, engine.CodeReplayMismatch)
}

func TestRealInputErrors(t *testing.T) {
	c := realCore(t)
	ctx := context.Background()
	seed := fixtures.Seed()

	unknown := bytes.Replace(seed, []byte(`"schema"`), []byte(`"bogus": 1, "schema"`), 1)
	_, err := c.Replay(ctx, unknown, "")
	wantCode(t, err, engine.CodeInvalidFixture)

	own := bytes.Replace(seed, []byte(`{ "change": "A1", "to": "B" }`), []byte(`{ "change": "A1", "to": "A" }`), 1)
	_, err = c.Replay(ctx, own, "")
	wantCode(t, err, engine.CodeInvalidFixture)

	noConflict := bytes.Replace(seed, []byte(`"set": { "status": "needs_parts" }`), []byte(`"set": { "technician": "R. Ortiz" }`), 1)
	if _, err := c.Replay(ctx, noConflict, ""); err != nil {
		t.Fatalf("fixture without conflict: %v", err)
	}
	_, err = c.Replay(ctx, noConflict, "B")
	wantCode(t, err, engine.CodeNoConflict)

	_, err = c.Load(ctx, []byte(`{"schema":"splitshift.replay.v1"}`))
	if err == nil {
		t.Fatal("an empty replay was accepted")
	}
}

func TestRealRunsAreDeterministic(t *testing.T) {
	c := realCore(t)
	a := replay(t, c, "reconnect", "B")
	b := replay(t, c, "reconnect", "B")
	if !bytes.Equal(a.Export, b.Export) || !reflect.DeepEqual(a.Frames, b.Frames) {
		t.Fatal("two runs of the same fixture differ")
	}
}
