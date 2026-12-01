//go:build embedcore

package engine

import _ "embed"

// embeddedWasm is the core, copied to internal/engine/splitshift-core.wasm by
// scripts/build.sh, CI and the Dockerfile before building with -tags embedcore.
//
//go:embed splitshift-core.wasm
var embeddedWasm []byte
