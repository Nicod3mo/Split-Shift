// Package fixtures embeds the seed fixtures so the native binary and the web
// adapter work without any files on disk.
//
// The JSON files in this directory are byte-for-byte copies of the canonical
// fixtures in the repository's top-level fixtures/ directory; a test keeps
// them identical.
package fixtures

import (
	_ "embed"
	"slices"
)

var (
	//go:embed reconnect.json
	reconnect []byte
	//go:embed reverse.json
	reverse []byte
	//go:embed duplicate.json
	duplicate []byte
)

// Names lists the embedded fixtures, seed first.
func Names() []string { return []string{"reconnect", "reverse", "duplicate"} }

// Get returns a copy of the named fixture ("reconnect", "reverse" or
// "duplicate").
func Get(name string) ([]byte, bool) {
	switch name {
	case "reconnect":
		return slices.Clone(reconnect), true
	case "reverse":
		return slices.Clone(reverse), true
	case "duplicate":
		return slices.Clone(duplicate), true
	}
	return nil, false
}

// Seed returns a copy of the seed fixture (reconnect.json).
func Seed() []byte { return slices.Clone(reconnect) }
