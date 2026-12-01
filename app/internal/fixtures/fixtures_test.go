package fixtures

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// canonicalDir is the repository's fixtures/ directory, relative to this
// package directory.
var canonicalDir = filepath.Join("..", "..", "..", "fixtures")

// TestCopiesMatchCanonicalFixtures keeps the embedded copies byte-for-byte
// identical to the canonical fixtures when the repository layout is present.
func TestCopiesMatchCanonicalFixtures(t *testing.T) {
	if _, err := os.Stat(canonicalDir); errors.Is(err, fs.ErrNotExist) {
		t.Skipf("canonical fixtures directory %s not present", canonicalDir)
	}
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join(canonicalDir, name+".json"))
			if errors.Is(err, fs.ErrNotExist) {
				t.Skipf("canonical %s.json not present", name)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("app/internal/fixtures/%s.json differs from fixtures/%s.json; copy the canonical file over the embedded one", name, name)
			}
			embedded, _ := Get(name)
			if !bytes.Equal(embedded, want) {
				t.Fatalf("embedded %s differs from fixtures/%s.json", name, name)
			}
		})
	}
}

type fixtureShape struct {
	Schema    string                     `json:"schema"`
	Title     string                     `json:"title"`
	WorkOrder map[string]json.RawMessage `json:"work_order"`
	Devices   map[string]struct {
		Label string `json:"label"`
		Actor string `json:"actor"`
	} `json:"devices"`
	Edits []struct {
		ID     string                     `json:"id"`
		Device string                     `json:"device"`
		At     string                     `json:"at"`
		Set    map[string]json.RawMessage `json:"set"`
	} `json:"edits"`
	Delivery []delivery `json:"delivery"`
}

type delivery struct {
	Change string `json:"change"`
	To     string `json:"to"`
}

func decode(t *testing.T, name string) fixtureShape {
	t.Helper()
	data, ok := Get(name)
	if !ok {
		t.Fatalf("fixture %s missing", name)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f fixtureShape
	if err := dec.Decode(&f); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return f
}

func TestSeedFixturesFollowTheScenario(t *testing.T) {
	seed := decode(t, "reconnect")
	if seed.Schema != "splitshift.fixture.v1" {
		t.Fatalf("schema = %q", seed.Schema)
	}
	if string(seed.WorkOrder["id"]) != `"WO-48213"` {
		t.Fatalf("work order id = %s", seed.WorkOrder["id"])
	}
	if seed.Devices["A"].Actor == seed.Devices["B"].Actor {
		t.Fatal("device actors must differ")
	}
	wantSeed := []delivery{{"A1", "B"}, {"A2", "B"}, {"B1", "A"}, {"B2", "A"}}
	if !slices.Equal(seed.Delivery, wantSeed) {
		t.Fatalf("seed delivery = %v", seed.Delivery)
	}

	reverse := decode(t, "reverse")
	wantReverse := []delivery{{"B2", "A"}, {"B1", "A"}, {"A2", "B"}, {"A1", "B"}}
	if !slices.Equal(reverse.Delivery, wantReverse) {
		t.Fatalf("reverse delivery = %v", reverse.Delivery)
	}

	dup := decode(t, "duplicate")
	count := 0
	for _, d := range dup.Delivery {
		if d == (delivery{"A2", "B"}) {
			count++
		}
	}
	if count != 2 || len(dup.Delivery) != len(seed.Delivery)+1 {
		t.Fatalf("duplicate delivery = %v", dup.Delivery)
	}

	// Variants differ from the seed only in their delivery order.
	for _, v := range []fixtureShape{reverse, dup} {
		v.Delivery, seed.Delivery = nil, nil
		a, _ := json.Marshal(v)
		b, _ := json.Marshal(seed)
		if !bytes.Equal(a, b) {
			t.Fatalf("variant differs from the seed outside delivery:\n%s\n%s", a, b)
		}
	}
}

func TestGetReturnsCopies(t *testing.T) {
	a := Seed()
	a[0] = 'x'
	if b := Seed(); b[0] != '{' {
		t.Fatal("Seed must return a copy")
	}
	if _, ok := Get("nope"); ok {
		t.Fatal("unknown fixture must not be found")
	}
}
