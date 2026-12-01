package engine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	// EnvWasm names the environment variable holding a path to the core wasm.
	EnvWasm = "SPLITSHIFT_CORE_WASM"
	// WasmFileName is the core's file name, for embedding and for the copy
	// next to the executable.
	WasmFileName = "splitshift-core.wasm"
	maxWasmBytes = 64 << 20
)

// ErrNoWasm means no core wasm was found in any of the known places.
var ErrNoWasm = errors.New("splitshift core wasm not found: set " + EnvWasm +
	" to the path of " + WasmFileName + ", build with -tags embedcore after copying it to internal/engine/" + WasmFileName +
	", or place " + WasmFileName + " next to the executable")

var wasmMagic = []byte{0x00, 'a', 's', 'm'}

// Embedded reports whether the core wasm was embedded at build time (build
// tag embedcore).
func Embedded() bool { return len(embeddedWasm) > 0 }

// LocateWasm finds the core wasm, in order: the file named by
// SPLITSHIFT_CORE_WASM; the bytes embedded with the embedcore build tag;
// splitshift-core.wasm next to the running executable. It returns the bytes
// and a description of their source.
func LocateWasm() ([]byte, string, error) {
	if path := os.Getenv(EnvWasm); path != "" {
		wasm, err := readWasm(path)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", EnvWasm, err)
		}
		return wasm, path, nil
	}
	if Embedded() {
		return embeddedWasm, "embedded core", nil
	}
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		path := filepath.Join(filepath.Dir(exe), WasmFileName)
		wasm, err := readWasm(path)
		if err == nil {
			return wasm, path, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, "", err
		}
	}
	return nil, "", ErrNoWasm
}

func readWasm(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	wasm, err := io.ReadAll(io.LimitReader(f, maxWasmBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(wasm) > maxWasmBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxWasmBytes)
	}
	if !bytes.HasPrefix(wasm, wasmMagic) {
		return nil, fmt.Errorf("%s is not a WebAssembly module", path)
	}
	return wasm, nil
}
