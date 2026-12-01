#!/usr/bin/env bash
# Build the native `splitshift` binary with the Rust core embedded.
#
#   ./scripts/build.sh                 -> bin/splitshift (bin/splitshift.exe on Windows)
#
# Steps: compile core/ to wasm32-wasip1, copy the module into the Go engine
# package, then build cmd/splitshift with the `embedcore` build tag so the
# binary needs no other files at run time.
#
# Needs Rust 1.95.0 with the wasm32-wasip1 target (pinned by
# core/rust-toolchain.toml) and Go 1.27.4 (pinned by app/go.mod).
# Optional environment:
#   CARGO_TOOLCHAIN  rustup toolchain to build with, e.g. 1.95.0-x86_64-pc-windows-gnu
#   OUT              output path relative to the repository root
#                    (default bin/splitshift plus the platform's executable suffix)
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

for tool in cargo go; do
  command -v "$tool" >/dev/null 2>&1 || { echo "build: '$tool' is not on PATH" >&2; exit 1; }
done

cargo_cmd=(cargo)
if [[ -n "${CARGO_TOOLCHAIN:-}" ]]; then
  cargo_cmd+=("+${CARGO_TOOLCHAIN}")
fi

wasm="core/target/wasm32-wasip1/release/splitshift-core.wasm"
embedded="app/internal/engine/splitshift-core.wasm"

echo "build: compiling the core to wasm32-wasip1"
(cd core && "${cargo_cmd[@]}" build --release --locked --target wasm32-wasip1)
[[ -s "$wasm" ]] || { echo "build: $wasm was not produced" >&2; exit 1; }

mkdir -p "$(dirname "$embedded")"
cp "$wasm" "$embedded"
echo "build: copied $(wc -c <"$embedded" | tr -d ' ') bytes of wasm to $embedded"

exe="$(cd app && go env GOEXE)"
out="${OUT:-bin/splitshift${exe}}"
case "$out" in
  /* | [A-Za-z]:*) echo "build: OUT must be relative to the repository root" >&2; exit 1 ;;
esac
mkdir -p "$(dirname "$out")"

echo "build: compiling cmd/splitshift (tags: embedcore)"
(cd app && CGO_ENABLED=0 go build -trimpath -tags embedcore -o "../$out" ./cmd/splitshift)

echo "build: ok -> $out"
echo "       try: ./$out tui fixtures/reconnect.json"
