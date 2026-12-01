# Split Shift

[![CI](https://github.com/Nicod3mo/Split-Shift/actions/workflows/ci.yml/badge.svg)](https://github.com/Nicod3mo/Split-Shift/actions/workflows/ci.yml)

A technician's update "disappeared after reconnect". Split Shift replays that ticket from two
redacted device logs: it rebuilds both replicas of the work order with
[Automerge](https://automerge.org/), delivers the captured changes in the order the logs show,
and lets you step through what each device saw. You can open it in a browser during a customer
call or run it in a terminal on your laptop.

With the seed scenario it shows that nothing was lost: both independent edits survive, both
concurrent `status` values are still there, and choosing one creates a new change that both
devices receive, after which they agree.

## What you see

- **Header**: the fixture title, the current step `i/N` and the connection state
  (connected, offline, syncing, converged).
- **Two labeled lanes**: a single shared lane for the common work order, which splits into lane
  A (Technician tablet) and lane B (Dispatch console) when the devices go offline. Each offline
  edit sits on its device's lane, each delivery is drawn as a connector between the lanes
  (queued and duplicate deliveries are marked differently), and the lanes join again once both
  replicas have converged. The current step is highlighted and future steps are dimmed.
- **Two replica panels**: the work order as each device currently has it. A key in conflict
  lists every concurrent value and the device that wrote it.
- **Step detail**: what happened at this step, for example "B applied A2. status now has 2
  concurrent values: complete (A), needs_parts (B)."
- **Text view** (`t`): the final work order as plain text, one `key: value` per line, with
  conflicts spelled out and convergence stated. In the browser the same text is also always
  shown as HTML next to the terminal, for screen readers.

## Quick start (Docker)

```sh
docker build -t splitshift .
docker run --rm -p 8080:8080 splitshift
# open http://localhost:8080
```

The image serves the browser interface on `$PORT` (default `8080`) and answers `GET /healthz`.
It runs as a non-root user and has a Docker `HEALTHCHECK` (`splitshift healthcheck`).

## Native command

One Go binary with the Rust core embedded; no other files are needed at run time.

```sh
./scripts/build.sh                                  # builds bin/splitshift (bin/splitshift.exe on Windows)
./bin/splitshift tui fixtures/reconnect.json        # interactive replay in this terminal
./bin/splitshift export --fixture fixtures/reconnect.json --choose B -o replay.json
./bin/splitshift text replay.json                   # accessible text view of the final work order
```

`./scripts/build.sh` compiles `core/` to `wasm32-wasip1`, copies the module to
`app/internal/engine/splitshift-core.wasm` and builds `cmd/splitshift` with `-tags embedcore`.
It needs Rust 1.95.0 with the `wasm32-wasip1` target (pinned in `core/rust-toolchain.toml`) and
Go 1.27.4 (pinned in `app/go.mod`). If `scripts/build.sh` is not executable in your checkout, run
it as `bash scripts/build.sh`. To pick a specific rustup toolchain, for example the GNU one on
Windows: `CARGO_TOOLCHAIN=1.95.0-x86_64-pc-windows-gnu ./scripts/build.sh`.

Without the script, after copying the wasm into place (or pointing `SPLITSHIFT_CORE_WASM` at it):

```sh
cd app
go run -tags embedcore ./cmd/splitshift tui                  # the embedded seed fixture
SPLITSHIFT_CORE_WASM=../core/target/wasm32-wasip1/release/splitshift-core.wasm go run ./cmd/splitshift tui
```

| Command | What it does |
|---|---|
| `splitshift tui [FILE]` | Interactive replay. `FILE` is a fixture or an exported replay; default: the built-in seed fixture. |
| `splitshift export [--fixture FILE] [--choose A\|B] [-o FILE]` | Runs a replay non-interactively and writes the `splitshift.replay.v1` export. |
| `splitshift text [--choose A\|B] [FILE]` | Prints the accessible text view of the final work order of a fixture or replay (default: the built-in seed). |
| `splitshift serve` | Web adapter and browser UI. `PORT` (default `8080`), `STATIC_DIR` (default `../web/dist`). |
| `splitshift healthcheck` | `GET http://127.0.0.1:$PORT/healthz`; exit 0 when healthy. Used by the Docker image. |
| `splitshift version` | Prints the app version and the version of the core it is using. |

The core is looked up in this order: the file named by `SPLITSHIFT_CORE_WASM`, the bytes embedded
with `-tags embedcore`, then `splitshift-core.wasm` next to the executable.

### Keys (terminal and browser)

| Key | Action |
|---|---|
| `←` `→` or `h` `l` | previous / next step |
| `Home` `End` or `g` `G` | first / last step |
| `[` `]` | jump 5 steps back / forward (scrub) |
| `a` `b` | resolve the conflict with device A's / B's values |
| `x` | clear the resolution |
| `t` | toggle the text view |
| `e` | export the replay (terminal: `splitshift-replay-<work order id>.json` in the current directory; browser: a download) |
| `?` | help |
| `esc` | close the help or leave the text view (the browser also dismisses a message first) |
| `q` `ctrl+c` | quit (terminal only) |

The terminal UI only writes through Bubble Tea's renderer: it does not switch to the alternate
screen, set the window title, change colours of the host terminal, enable the mouse or touch the
clipboard.

## In the browser

Open the server's URL. The page has a terminal (xterm.js) showing the same frames as the native
TUI, a toolbar and an accessible side panel:

- **First / Prev / Next / Last** and a **scrub** slider move through the steps.
- **Resolve with A / Resolve with B / Clear** choose or drop a resolution.
- **Load file…** loads a fixture or an exported replay (`.json`, up to 256 KiB).
- **Export** downloads `splitshift-replay-<work order id>.json`.
- **Text view** switches the terminal to the plain-text view.
- The status bar shows the step `i / N`, the connection state and the resolution as text, the side
  panel lists the conflicts at the current step, and `#final-text` holds the final work order as
  HTML (`aria-live="polite"`), always in sync with the server.

Every browser tab gets its own replay. The session id is kept in the tab's `sessionStorage`, so a
reload keeps your place and a second tab starts its own replay. If the server no longer knows the
session (idle timeout or restart), the page silently starts a new one. The terminal is display
only: it never sends keystrokes anywhere, and frames are sanitised to printable text and colour
codes before they are drawn.

## Fixture format (`splitshift.fixture.v1`)

The input is a small, editable JSON file. This is the seed, `fixtures/reconnect.json`:

```json
{
  "schema": "splitshift.fixture.v1",
  "title": "WO-48213 · filter swap · update lost after reconnect",
  "work_order": {
    "id": "WO-48213",
    "customer": "[redacted] clinic, site 4",
    "asset": "Rooftop unit RTU-3",
    "status": "dispatched",
    "filter_code": "F3",
    "replacement_count": 0,
    "technician": "[redacted]"
  },
  "devices": {
    "A": { "label": "Technician tablet", "actor": "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1" },
    "B": { "label": "Dispatch console", "actor": "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2" }
  },
  "edits": [
    { "id": "A1", "device": "A", "at": "2026-11-28T14:02:11Z", "set": { "filter_code": "F7" } },
    { "id": "A2", "device": "A", "at": "2026-11-28T14:05:40Z", "set": { "status": "complete" } },
    { "id": "B1", "device": "B", "at": "2026-11-28T14:03:02Z", "set": { "replacement_count": 2 } },
    { "id": "B2", "device": "B", "at": "2026-11-28T14:04:55Z", "set": { "status": "needs_parts" } }
  ],
  "delivery": [
    { "change": "A1", "to": "B" },
    { "change": "A2", "to": "B" },
    { "change": "B1", "to": "A" },
    { "change": "B2", "to": "A" }
  ]
}
```

| Field | Rules |
|---|---|
| `schema` | `"splitshift.fixture.v1"` |
| `title` | 1 to 200 characters |
| `work_order` | flat object of scalars (string, integer, float, boolean, null); must contain `id`; at most 32 keys; keys up to 64 characters; strings up to 500 characters |
| `devices` | exactly `A` and `B`, each with a `label` and an `actor` of 32 lowercase hex characters (16 bytes); the two actors differ from each other and from the base (`d0d0…`) and resolver (`c3c3…`) actors |
| `edits` | at most 64; unique `id` (1 to 16 of `A-Z a-z 0-9 _ -`); `device` `A` or `B`; `at` an RFC 3339 UTC time, used as the change timestamp so the output is deterministic; `set` 1 to 8 scalar keys |
| `delivery` | at most 256; `change` names an edit, `to` is a device; delivering a device's own change to itself is an error; repeating a delivery is allowed |

Unknown fields are rejected (`invalid_fixture`) and the whole document is limited to 256 KiB.
Two variants differ only in `delivery`: `fixtures/reverse.json` (B2, B1, A2, A1, so A2 reaches B
before A1 and waits in the queue) and `fixtures/duplicate.json` (the seed order with A2 delivered
to B twice). Both are loadable in the UI.

## Replay file (`splitshift.replay.v1`)

Export writes the input and the resolution together with every captured change, so the file can
be replayed and checked later:

```json
{
  "schema": "splitshift.replay.v1",
  "fixture": { "schema": "splitshift.fixture.v1", "title": "…", "work_order": { "…": "…" } },
  "resolution": { "choose": "B", "keys": ["status"], "change": "R1" },
  "changes": [
    { "label": "base", "actor": "d0d0…", "seq": 1, "hash": "…", "deps": [], "bytes": "<base64>" },
    { "label": "A1", "actor": "a1a1…", "seq": 1, "hash": "…", "deps": ["…"], "bytes": "<base64>" },
    { "label": "R1", "actor": "c3c3…", "seq": 1, "hash": "…", "deps": ["…", "…"], "bytes": "<base64>" }
  ],
  "final": { "converged": true, "heads": ["…"], "work_order": { "id": "WO-48213", "status": "needs_parts", "…": "…" } }
}
```

`resolution` is `null` when none was chosen. Loading a replay (`tui FILE`, `text FILE` or Load
file in the browser) re-runs it from `fixture` and `resolution`, and checks that every recomputed
change hash and the final state equal the recorded ones. A file that was edited or damaged is
rejected with `replay_mismatch`. Replays are limited to 256 KiB.

## How the replay works

The Rust core (`core/`, crate `splitshift-core`) uses the `automerge` crate:

1. **Base.** Actor `d0d0…` creates a document with a `work_order` map holding the fixture's work
   order, in one change timestamped a minute before the first edit.
2. **Fork.** `A = base.fork().with_actor(A)` and `B = base.fork().with_actor(B)`: both devices
   start from the same work order and go offline. This is where the lanes split.
3. **Offline edits.** Each edit is applied on its device and committed as one change, with the
   edit's `at` as the timestamp and its id as the message. The actual change (bytes, hash, actor,
   seq, deps) is captured from the document.
4. **Delivery.** Captured changes are applied to the other device with `apply_changes`, in the
   fixture's `delivery` order. Each step reports `applied`, `queued` (Automerge holds a change
   whose dependencies are missing; the missing edits are listed) or `duplicate` (already present;
   a no-op).
5. **Conflicts.** For every key of the work order, each replica reads all concurrent values with
   `get_all`. More than one value is a conflict; each value is mapped back to the device that
   wrote it through its operation's actor.
6. **Resolution.** Choosing A or B makes a resolver (actor `c3c3…`) that has seen every captured
   change write that device's value for each conflicting key with `put`, in one new change `R1`.
   `R1` is delivered to A and to B as two more steps, so both devices receive it. Asking for a
   resolution when nothing conflicts is an error (`no_conflict`).

   Before resolution, a plain read of `status` shows `needs_parts`: both writes have the same
   counter, so Automerge breaks the tie by actor ID, and B's sorts higher. Choosing B therefore puts
   the value that already wins, and Automerge records `R1` as superseding A's `complete`. Afterwards
   `get_all` returns only B's original write, so the screens show it "from device B". Choosing A
   writes `complete` again from the resolver's actor.
7. **Convergence.** Both replicas are converged when they have the same heads and nothing queued.

Fixed actors and fixed timestamps make every change hash and frame identical on every run and
platform. The seed proves the ticket's story: `filter_code` F7 (from A) and `replacement_count` 2
(from B) both survive; `status` shows both concurrent values, `complete` (A) and `needs_parts`
(B); choosing B converges both replicas on `needs_parts`. The reverse and duplicate deliveries end
in exactly the same final state (same heads, same work order, same conflicts), with and without
the resolution.

## Web adapter API

The browser talks to a small JSON API; there is no shell session and no PTY on the server. The
server feeds each action to the same Bubble Tea model that the native TUI uses and returns the
rendered frame.

| Route | Purpose |
|---|---|
| `GET /healthz` | `{"status":"ok"}` once the core is compiled (503 before) |
| `POST /api/sessions` | new replay session with the seed fixture; optional body `{"cols":N,"rows":N}`; returns `{"session":"<128-bit hex>", …render}` |
| `POST /api/sessions/{id}/actions` | apply exactly one action and return the render |

The action set is closed; anything else, including unknown fields, is a `400 invalid_action`:

| Action | Meaning |
|---|---|
| `{"type":"first"}` `{"type":"prev"}` `{"type":"next"}` `{"type":"last"}` | step |
| `{"type":"seek","index":N}` | jump to step `N` |
| `{"type":"resolve","choose":"A"}` / `"B"` | resolve with that device's values |
| `{"type":"clear_resolution"}` | drop the resolution |
| `{"type":"view","mode":"lanes"}` / `"text"` | lanes view or text view |
| `{"type":"resize","cols":N,"rows":N}` | terminal size, 40–300 columns × 15–120 rows |
| `{"type":"load","document":{…}}` | load a fixture or an exported replay |
| `{"type":"export"}` | the render plus `"replay":{…}` |
| `{"type":"reset"}` | back to the seed fixture |

A render is:

```json
{
  "session": "…", "frame": "<printable text>", "index": 10, "count": 11, "kind": "summary",
  "connection": "converged", "converged": true,
  "conflicts": [ { "key": "status", "values": [ { "value": "complete", "device": "A" }, { "value": "needs_parts", "device": "B" } ] } ],
  "resolution": null, "text": "<accessible final work order>", "error": null
}
```

`frame` contains only printable characters, `\n` and SGR colour sequences (`ESC [ … m`); every
other control or escape sequence is removed, so a frame cannot change the state of the terminal
that displays it.

| Limit | Value |
|---|---|
| Request body | 512 KiB (`413 too_large`) |
| Fixture or replay document | 256 KiB |
| Sessions | in memory, 30 minutes idle timeout, at most 500 (oldest evicted), one lock per session |
| Unknown session | `404 unknown_session` (the browser starts a new session) |
| Core run | 1 MiB input, 256 MiB memory, 10 s timeout |

Static files are served from `STATIC_DIR` with an SPA fallback. Responses carry
`X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer`; API responses are
`Cache-Control: no-store`.

## Architecture

```
fixtures/*.json ─► Rust core (automerge) ── compiled to wasm32-wasip1 ──► Go app (wazero, pure Go)
                   JSON on stdin → frames,                                ├─ internal/ui: Bubble Tea v2 model + Lip Gloss v2 views
                   final state, replay export on stdout                   ├─ cmd/splitshift tui   (native terminal)
                                                                          └─ cmd/splitshift serve (web adapter) ─► browser: xterm.js
```

- `core/`: the replay engine in Rust (`splitshift-core`, library and command). It reads one JSON
  request on stdin and writes frames, the final state and the replay export on stdout. Requests:
  `replay` with a fixture and optional resolution, `replay` with an exported replay, and
  `selftest` (runs the acceptance checks inside the core).
- `app/`: the Go module `github.com/Nicod3mo/Split-Shift/app`. `internal/engine` runs the core
  with [wazero](https://wazero.io/) (compiled once, a fresh instance per call, WASI preview 1).
  `internal/ui` is one Bubble Tea v2 model with Lip Gloss v2 views (`View() tea.View`, built with
  `tea.NewView`, setting only `Content`), used unchanged by the native TUI and the web adapter;
  keys and web actions become the same messages. `internal/web` is the HTTP adapter.
- `web/`: the Vite + xterm.js client and its Playwright tests.

**Why WebAssembly.** Automerge's `getrandom` dependency could not be linked natively on the
Windows machine this was built on, while `wasm32-wasip1` links with Rust's bundled linker, and
wazero runs the module from Go without cgo. The same choice makes the native command a single Go
binary with the core embedded. The core still builds and tests natively on Linux and macOS, and
CI runs its native tests there.

## Local development

All commands start in the repository root.

```sh
# Rust core (native tests run on Linux and macOS)
(cd core && cargo test --locked && cargo build --release --locked --target wasm32-wasip1)

# Go app, with the core copied in for -tags embedcore
cp core/target/wasm32-wasip1/release/splitshift-core.wasm app/internal/engine/
(cd app && go test -tags embedcore ./...)

# Browser client
(cd web && npm ci && npm run build)    # web/dist, served by `splitshift serve`
(cd web && npm run dev)                # Vite dev server; proxies /api and /healthz to localhost:8080

# Serve the built UI with the native binary
STATIC_DIR=web/dist ./bin/splitshift serve
```

## Tests

- **Core (Rust):** unit and integration tests run natively (`cargo test`), including the
  acceptance scenario: forward, reverse and duplicate deliveries end in identical final states
  with and without resolving with B. The same checks are available inside the wasm module through
  the `selftest` request.
- **App (Go):** model tests with a fake engine (stepping, scrubbing bounds, resolve, text view,
  `View()` returning a `tea.View` with only `Content`, no escape sequences other than SGR); web
  tests with `httptest` (closed action set, per-session isolation, idle timeout and eviction,
  413, 404, health, sanitising); integration tests with the real core (`-tags embedcore` or
  `SPLITSHIFT_CORE_WASM`): the seed's final state through `get_all` on both replicas, resolving
  with B, reverse and duplicate fixtures, export then load in a new session, `selftest`, and a
  tampered replay rejected with `replay_mismatch`. A test also keeps the embedded fixtures
  byte-for-byte equal to `fixtures/`.
- **Browser (Playwright, `web/tests/smoke.spec.js`):** opens at step 0 (base); Next, Prev, keys and
  the scrub slider change `#step` and the terminal text; Last shows both `status` values in the
  terminal and in `#final-text`; Resolve with B shows `status: needs_parts` and convergence;
  Export downloads a replay that a new page loads through `#load-file` with the same final text;
  a tampered replay is rejected; two pages keep independent replays; an unknown session is
  replaced silently; a 375 px wide screen needs no horizontal scrolling. Screenshots are saved
  per test.

  ```sh
  cd web
  npm run e2e:install                                       # once: Playwright's Chromium
  BASE_URL=http://localhost:8080 npm run test:e2e
  BASE_URL=http://localhost:8080 PW_CHANNEL=msedge npm run test:e2e   # or an installed Edge/Chrome
  ```

- **Smoke test:** `bash scripts/smoke.sh [BASE_URL]` checks a running server end to end with only
  bash, curl and awk: health, a session, the last step, resolve with B, export, then a second
  session that imports the exported replay and must be converged with `status: needs_parts`,
  `filter_code: F7` and `replacement_count: 2`. It also checks the 400, 404 and 413 guard rails
  and prints `smoke: ok …`.

## CI

`.github/workflows/ci.yml` runs on Ubuntu 24.04 with pinned action versions and read-only
permissions:

- **core**: Rust 1.95.0 with rustfmt, clippy and `wasm32-wasip1`; `cargo fmt --check`,
  `cargo clippy -D warnings`, native `cargo test --locked`, the wasm build, uploaded as an artifact.
- **app**: downloads the wasm into `app/internal/engine/`, checks `app/internal/fixtures` equals
  `fixtures/`, runs `gofmt`, `go vet` and `go test -tags embedcore ./...` (with the real-core
  integration tests).
- **web**: `npm ci` and the production build.
- **acceptance**: builds the Docker image (which runs the Go tests again with the embedded core),
  runs it with `PORT=9090`, waits for `/healthz`, runs `scripts/smoke.sh` and the Playwright tests
  in Chromium. Screenshots are uploaded on every run, the Playwright report on failure, and the
  container logs are printed.

## Deploy on Fly.io

`fly.toml` deploys the Docker image with a `/healthz` check, HTTPS only, 256 MB of memory and
automatic stop and start. Sessions live in memory on one machine, so keep exactly one:

```sh
fly launch --copy-config --no-deploy --name <your-app>   # first time; or edit `app` in fly.toml
fly deploy --ha=false
fly scale count 1                                         # only if more machines exist
bash scripts/smoke.sh https://<your-app>.fly.dev          # post-deploy smoke check
```

When an idle machine is stopped, its sessions are dropped; open tabs start a fresh replay on
their next action. The smoke check waits up to 60 seconds (`SMOKE_WAIT`) for a stopped machine to
start.

## References

- [Automerge: Conflicts](https://automerge.org/docs/reference/documents/conflicts/)
- [Charm v2](https://charm.land/blog/v2/)

## Build and test results

This section lists the commands run to build and test this release, with their outcomes.

### Local (Windows 11, 2026-12-01)

| Command | Outcome |
|---|---|
| `cd core && cargo fmt --check` | Pass |
| `cargo clippy --locked --all-targets -- -D warnings` | Pass, no warnings |
| `cargo build --release --locked --target wasm32-wasip1` | `splitshift-core.wasm`, 1,176,216 bytes |
| Core test suite compiled for `wasm32-wasip1` and run under Node's WASI | 61 passed (the 11 tests that spawn processes or read files run natively in CI) |
| `{"command":"selftest"}` on the release wasm | 12 of 12 checks pass |
| `cd app && gofmt -l .` / `go vet ./...` | Clean / pass |
| `go test -count=1 ./...` | Pass (real-core tests skip without the wasm) |
| `SPLITSHIFT_CORE_WASM=…/splitshift-core.wasm go test -count=1 ./...` | 71 passed, including the 12 real-core tests (seed proofs, resolve B, reverse and duplicate delivery, export round trip, tampered replay, selftest) |
| `cmp fixtures/*.json` with `core/fixtures/` and `app/internal/fixtures/` | All identical |
| `CARGO_TOOLCHAIN=1.95.0-x86_64-pc-windows-gnu ./scripts/build.sh` | `bin/splitshift.exe` with the core embedded |
| `./bin/splitshift text fixtures/reconnect.json` | F7 and 2 survive; `status` lists `complete` (A) and `needs_parts` (B) |
| `./bin/splitshift export --fixture fixtures/reconnect.json --choose B -o replay.json` then `text replay.json` | Converged on `needs_parts`, no conflicts, R1 delivered to both devices |
| `cd web && npm ci && npm run build` | Pass |
| `PORT=8090 STATIC_DIR=web/dist ./bin/splitshift serve`, then `bash scripts/smoke.sh http://localhost:8090` | `smoke: ok`, 11 checks; the exported replay was imported into a second session |
| `PW_CHANNEL=msedge BASE_URL=http://localhost:8090 npm run test:e2e` | 9 passed (16 s) |

Rust ran with the GNU toolchain because the machine has no Visual Studio C++ linker. Native
linking of automerge's `getrandom` needs binutils it doesn't have either, so native `cargo test`
and the Docker image run in CI.

### CI (GitHub Actions, ubuntu-24.04, [run 46738056828](https://github.com/Nicod3mo/Split-Shift/actions/runs/46738056828))

| Job | Outcome |
|---|---|
| core: fmt, clippy with warnings denied, native `cargo test`, wasm build | Pass, 71 native tests (including the process and file tests) |
| app: fixture equality, gofmt, vet, `go test -tags embedcore` with the real core | Pass |
| web: install, build, Playwright files parse | Pass |
| acceptance: Docker image on `PORT=9090`, `/healthz`, `scripts/smoke.sh`, Playwright | Pass: `smoke: ok`, 11 checks, with the exported replay imported into a second session; Playwright 9 passed |

## License

MIT, see [LICENSE](LICENSE).
