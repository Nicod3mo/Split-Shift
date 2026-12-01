#!/usr/bin/env bash
# Smoke test for a running Split Shift web adapter. It is both the post-deploy
# check and the test that imports an exported replay:
#
#   healthz -> new session -> last -> resolve B -> export (saved)
#   -> SECOND session -> load the exported replay -> last
#   -> converged, status needs_parts, filter_code F7, replacement_count 2,
#      and the same final text as the session that exported it.
#
# It also checks the closed action set (400), unknown sessions (404) and the
# request size cap (413).
#
#   bash scripts/smoke.sh [BASE_URL]      default: $BASE_URL, else http://localhost:8080
#
# Needs only bash, curl and awk (no jq). Optional environment:
#   SMOKE_WAIT       seconds to wait for /healthz (default 60; covers a cold start)
#   SMOKE_ARTIFACTS  directory that receives a copy of the exported replay
set -euo pipefail

base="${1:-${BASE_URL:-http://localhost:8080}}"
base="${base%/}"
wait_seconds="${SMOKE_WAIT:-60}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fail() {
  echo "smoke: FAIL: $*" >&2
  exit 1
}

# json_member KEY FILE: print the raw JSON text of a top-level member of the
# object in FILE (strings keep their quotes and escapes). Exit 1 if absent.
json_member() {
  LC_ALL=C awk -v want="$1" '
    function skip_string(s, i, n,   c) {   # i is at the opening quote
      for (i++; i <= n; i++) {
        c = substr(s, i, 1)
        if (c == "\\") { i++; continue }
        if (c == "\"") return i
      }
      return n
    }
    function value_end(s, i, n,   c, depth) {
      c = substr(s, i, 1)
      if (c == "\"") return skip_string(s, i, n)
      if (c == "{" || c == "[") {
        depth = 0
        for (; i <= n; i++) {
          c = substr(s, i, 1)
          if (c == "\"") { i = skip_string(s, i, n); continue }
          if (c == "{" || c == "[") depth++
          else if (c == "}" || c == "]") { depth--; if (depth == 0) return i }
        }
        return n
      }
      for (; i <= n; i++) {
        c = substr(s, i, 1)
        if (index(",}] \t\r\n", c)) return i - 1
      }
      return n
    }
    { doc = doc $0 "\n" }
    END {
      n = length(doc); depth = 0
      for (i = 1; i <= n; i++) {
        c = substr(doc, i, 1)
        if (c == "\"") {
          j = skip_string(doc, i, n)
          if (depth == 1) {
            k = j + 1
            while (k <= n && index(" \t\r\n", substr(doc, k, 1))) k++
            if (substr(doc, k, 1) == ":" && substr(doc, i + 1, j - i - 1) == want) {
              k++
              while (k <= n && index(" \t\r\n", substr(doc, k, 1))) k++
              print substr(doc, k, value_end(doc, k, n) - k + 1)
              found = 1
              exit
            }
          }
          i = j
          continue
        }
        if (c == "{" || c == "[") depth++
        else if (c == "}" || c == "]") depth--
      }
    }
    END { if (!found) exit 1 }
  ' "$2"
}

# member KEY FILE: like json_member, but fails the smoke test when absent.
member() {
  json_member "$1" "$2" || fail "response has no \"$1\": $(head -c 300 "$2")"
}

unquote() {
  local value="$1"
  value="${value#\"}"
  printf '%s' "${value%\"}"
}

# post PATH BODY_FILE OUT_FILE: POST JSON, store the body, print the HTTP status.
post() {
  curl -sS -o "$3" -w '%{http_code}' --max-time 30 -X POST \
    -H 'Content-Type: application/json' -H 'Expect:' \
    --data-binary "@$2" "$base$1" || true
}

# action SESSION JSON NAME: send one action, require HTTP 200 and no error.
action() {
  local out="$tmp/$3.json" code
  printf '%s' "$2" >"$tmp/$3.req"
  code="$(post "/api/sessions/$1/actions" "$tmp/$3.req" "$out")"
  [[ "$code" == 200 ]] || fail "$3: HTTP $code: $(head -c 300 "$out" 2>/dev/null)"
  [[ "$(member error "$out")" == null ]] || fail "$3: error $(member error "$out")"
}

checks=0
ok() {
  checks=$((checks + 1))
  echo "smoke:   ok  $*"
}

echo "smoke: target $base"

# 1. Health (retry while a stopped machine starts).
deadline=$((SECONDS + wait_seconds))
until curl -fsS --max-time 5 -o "$tmp/health.json" "$base/healthz" 2>/dev/null; do
  ((SECONDS < deadline)) || fail "/healthz did not answer within ${wait_seconds}s"
  sleep 2
done
grep -q '"status"[[:space:]]*:[[:space:]]*"ok"' "$tmp/health.json" || fail "/healthz: $(cat "$tmp/health.json")"
ok "/healthz reports ok"

# 2. A session for this "tab" with the seed fixture.
printf '%s' '{"cols":100,"rows":32}' >"$tmp/create.req"
code="$(post /api/sessions "$tmp/create.req" "$tmp/create.json")"
[[ "$code" == 200 || "$code" == 201 ]] || fail "create session: HTTP $code: $(head -c 300 "$tmp/create.json")"
first="$(unquote "$(member session "$tmp/create.json")")"
[[ "$first" =~ ^[A-Za-z0-9_-]{8,128}$ ]] || fail "unexpected session id '$first'"
[[ "$(member index "$tmp/create.json")" == 0 ]] || fail "new session does not start at step 0"
ok "session $first starts at step 0 of $(member count "$tmp/create.json")"

# 3. Last step: both concurrent status values are visible.
action "$first" '{"type":"last"}' last
grep -q 'complete' "$tmp/last.json" && grep -q 'needs_parts' "$tmp/last.json" ||
  fail "last step does not show both status values"
ok "last step shows status complete (A) and needs_parts (B)"

# 4. Resolve with B.
action "$first" '{"type":"resolve","choose":"B"}' resolve
[[ "$(member resolution "$tmp/resolve.json")" == '"B"' ]] || fail "resolution is not B"
ok "resolved with B"

# 5. Export the replay and keep it.
action "$first" '{"type":"export"}' export
json_member replay "$tmp/export.json" >"$tmp/replay.json" || fail "export returned no replay"
grep -q '"splitshift.replay.v1"' "$tmp/replay.json" || fail "export is not a splitshift.replay.v1 document"
grep -q '"choose"[[:space:]]*:[[:space:]]*"B"' "$tmp/replay.json" || fail "export does not record the B resolution"
replay_bytes="$(wc -c <"$tmp/replay.json" | tr -d ' ')"
if [[ -n "${SMOKE_ARTIFACTS:-}" ]]; then
  mkdir -p "$SMOKE_ARTIFACTS"
  cp "$tmp/replay.json" "$SMOKE_ARTIFACTS/splitshift-replay-smoke.json"
fi
expected_text="$(member text "$tmp/export.json")"
ok "exported replay ($replay_bytes bytes)"

# 6. A second, independent session imports the exported replay.
code="$(post /api/sessions "$tmp/create.req" "$tmp/create2.json")"
[[ "$code" == 200 || "$code" == 201 ]] || fail "create second session: HTTP $code"
second="$(unquote "$(member session "$tmp/create2.json")")"
[[ "$second" != "$first" ]] || fail "second session reused the first session id"
{
  printf '%s' '{"type":"load","document":'
  cat "$tmp/replay.json"
  printf '%s' '}'
} >"$tmp/load.req"
code="$(post "/api/sessions/$second/actions" "$tmp/load.req" "$tmp/load.json")"
[[ "$code" == 200 ]] || fail "load replay: HTTP $code: $(head -c 300 "$tmp/load.json")"
[[ "$(member error "$tmp/load.json")" == null ]] || fail "load replay: error $(member error "$tmp/load.json")"
ok "session $second loaded the exported replay"

action "$second" '{"type":"last"}' loaded-last
[[ "$(member converged "$tmp/loaded-last.json")" == true ]] || fail "imported replay is not converged"
[[ "$(member resolution "$tmp/loaded-last.json")" == '"B"' ]] || fail "imported replay lost the B resolution"
text="$(member text "$tmp/loaded-last.json")"
grep -Eq 'status: (\\")?needs_parts' <<<"$text" || fail "text does not show status needs_parts: $text"
grep -Eq 'filter_code: (\\")?F7' <<<"$text" || fail "text does not show filter_code F7: $text"
grep -Eq 'replacement_count: 2' <<<"$text" || fail "text does not show replacement_count 2: $text"
[[ "$text" == "$expected_text" ]] || fail "imported final text differs from the exporting session"
ok "imported replay is converged: status needs_parts, filter_code F7, replacement_count 2"

# 7. The first session still has its own state (per-tab replays).
action "$first" '{"type":"first"}' first-again
[[ "$(member index "$tmp/first-again.json")" == 0 ]] || fail "first session did not go back to step 0"
ok "sessions are independent"

# 8. Guard rails: closed action set, unknown session, request size cap.
printf '%s' '{"type":"shell","command":"id"}' >"$tmp/bad.req"
code="$(post "/api/sessions/$first/actions" "$tmp/bad.req" "$tmp/bad.json")"
[[ "$code" == 400 ]] && grep -q 'invalid_action' "$tmp/bad.json" || fail "unknown action type: HTTP $code, expected 400 invalid_action"
ok "unknown action type is rejected (400 invalid_action)"

printf '%s' '{"type":"next"}' >"$tmp/next.req"
code="$(post "/api/sessions/00000000000000000000000000000000/actions" "$tmp/next.req" "$tmp/missing.json")"
[[ "$code" == 404 ]] && grep -q 'unknown_session' "$tmp/missing.json" || fail "unknown session: HTTP $code, expected 404 unknown_session"
ok "unknown session is rejected (404 unknown_session)"

{
  printf '%s' '{"type":"load","document":{"schema":"'
  head -c 600000 /dev/zero | tr '\0' 'x'
  printf '%s' '"}}'
} >"$tmp/big.req"
code="$(post "/api/sessions/$first/actions" "$tmp/big.req" "$tmp/big.json")"
[[ "$code" == 413 ]] || fail "oversized request: HTTP $code, expected 413"
ok "oversized request is rejected (413)"

echo "smoke: ok $base ($checks checks; replay of $replay_bytes bytes imported into a second session)"
