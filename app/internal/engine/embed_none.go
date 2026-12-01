//go:build !embedcore

package engine

// embeddedWasm is empty without the embedcore build tag; the core is then
// found through SPLITSHIFT_CORE_WASM or next to the executable.
var embeddedWasm []byte
