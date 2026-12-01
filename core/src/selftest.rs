//! Acceptance checks run inside the core (`{"command":"selftest"}`), for machines where the
//! native test suite cannot run. Every check returns a result instead of panicking.

use automerge::{AutoCommit, ReadDoc};
use serde::Serialize;
use serde_json::Value;

use crate::engine::{Replay, op_parts, replay, scalar_of, work_order_id};
use crate::error::ErrorCode;
use crate::export::load_replay;
use crate::fixture::{Fixture, Side, parse_fixture};
use crate::model::{Event, FrameKind, Outcome};
use crate::protocol;
use crate::scalar::Scalar;
use crate::{DUPLICATE_FIXTURE, RESOLUTION_LABEL, RESOLVER_ACTOR, REVERSE_FIXTURE, SEED_FIXTURE};

/// One named acceptance check.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Check {
    pub name: String,
    pub passed: bool,
    pub detail: String,
}

type CheckResult = Result<String, String>;
type CheckFn = fn() -> CheckResult;

const CHECKS: [(&str, CheckFn); 12] = [
    (
        "seed_independent_edits_survive",
        seed_independent_edits_survive,
    ),
    (
        "seed_both_status_values_visible_via_get_all",
        seed_both_status_values_visible_via_get_all,
    ),
    (
        "resolve_b_converges_on_needs_parts",
        resolve_b_converges_on_needs_parts,
    ),
    (
        "resolve_a_converges_on_complete",
        resolve_a_converges_on_complete,
    ),
    (
        "reverse_delivery_same_final_state",
        reverse_delivery_same_final_state,
    ),
    (
        "reverse_delivery_queues_a2_until_a1",
        reverse_delivery_queues_a2_until_a1,
    ),
    (
        "duplicate_delivery_same_final_state",
        duplicate_delivery_same_final_state,
    ),
    ("duplicate_delivery_is_a_noop", duplicate_delivery_is_a_noop),
    ("export_roundtrip_identical", export_roundtrip_identical),
    ("tampered_replay_rejected", tampered_replay_rejected),
    ("deterministic_rerun", deterministic_rerun),
    (
        "resolution_without_conflict_rejected",
        resolution_without_conflict_rejected,
    ),
];

/// Runs every acceptance check against the embedded fixtures.
pub fn selftest() -> Vec<Check> {
    CHECKS
        .iter()
        .map(|(name, check)| {
            let (passed, detail) = match check() {
                Ok(detail) => (true, detail),
                Err(detail) => (false, detail),
            };
            Check {
                name: (*name).to_owned(),
                passed,
                detail,
            }
        })
        .collect()
}

fn fixture(text: &str) -> Result<Fixture, String> {
    parse_fixture(text).map_err(|e| format!("fixture rejected: {e}"))
}

fn run(fixture: &Fixture, choose: Option<Side>) -> Result<Replay, String> {
    replay(fixture, choose).map_err(|e| format!("replay failed: {e}"))
}

fn device_of(fixture: &Fixture, actor: &str) -> String {
    if actor == fixture.devices.a.actor {
        "A".to_owned()
    } else if actor == fixture.devices.b.actor {
        "B".to_owned()
    } else if actor == RESOLVER_ACTOR {
        "resolver".to_owned()
    } else {
        actor.to_owned()
    }
}

/// `(value, device)` for every value `get_all` returns for a work order key.
fn get_all(
    fixture: &Fixture,
    doc: &AutoCommit,
    key: &str,
) -> Result<Vec<(Scalar, String)>, String> {
    let wo = work_order_id(doc).map_err(|e| e.to_string())?;
    let values = doc.get_all(&wo, key).map_err(|e| e.to_string())?;
    Ok(values
        .iter()
        .map(|(v, id)| (scalar_of(v), device_of(fixture, &op_parts(id).1)))
        .collect())
}

fn text(s: &str) -> Scalar {
    Scalar::Str(s.to_owned())
}

/// Checks `get_all(work_order, key)` on both replicas of `replayed`.
fn expect_on_both(
    replayed: &Replay,
    fixture: &Fixture,
    key: &str,
    expected: &[(Scalar, &str)],
) -> Result<(), String> {
    for side in Side::BOTH {
        let found = get_all(fixture, replayed.replica(side), key)?;
        let matches = found.len() == expected.len()
            && found
                .iter()
                .zip(expected)
                .all(|((v, d), (ev, ed))| v == ev && d == ed);
        if !matches {
            return Err(format!(
                "replica {side}: get_all({key}) returned {found:?}, expected {expected:?}"
            ));
        }
    }
    Ok(())
}

fn delivery_events<'r>(replayed: &'r Replay, change: &str, to: Side) -> Vec<&'r Event> {
    replayed
        .frames
        .iter()
        .filter(|f| f.kind == FrameKind::Deliver)
        .filter_map(|f| f.event.as_ref())
        .filter(|e| e.change == change && e.to == Some(to))
        .collect()
}

fn seed_independent_edits_survive() -> CheckResult {
    let seed = fixture(SEED_FIXTURE)?;
    let replayed = run(&seed, None)?;
    expect_on_both(&replayed, &seed, "filter_code", &[(text("F7"), "A")])?;
    expect_on_both(
        &replayed,
        &seed,
        "replacement_count",
        &[(Scalar::Int(2), "B")],
    )?;
    Ok(
        "get_all shows filter_code = F7 (A1) and replacement_count = 2 (B1) on both replicas"
            .into(),
    )
}

fn seed_both_status_values_visible_via_get_all() -> CheckResult {
    let seed = fixture(SEED_FIXTURE)?;
    let replayed = run(&seed, None)?;
    expect_on_both(
        &replayed,
        &seed,
        "status",
        &[(text("complete"), "A"), (text("needs_parts"), "B")],
    )?;
    let conflict = replayed
        .final_state
        .conflicts
        .iter()
        .find(|c| c.key == "status")
        .ok_or("the final state lists no status conflict")?;
    if conflict.values.len() != 2 {
        return Err(format!(
            "status conflict has {} values",
            conflict.values.len()
        ));
    }
    Ok(
        "get_all(work_order, status) returns complete (A) and needs_parts (B) on both replicas"
            .into(),
    )
}

fn check_resolution(choose: Side, expected: (&str, &str)) -> CheckResult {
    let seed = fixture(SEED_FIXTURE)?;
    let replayed = run(&seed, Some(choose))?;
    let r1 = replayed
        .change(RESOLUTION_LABEL)
        .ok_or("no resolution change was captured")?;
    if r1.actor_hex() != RESOLVER_ACTOR {
        return Err(format!("R1 was authored by {}", r1.actor_hex()));
    }
    for side in Side::BOTH {
        let events = delivery_events(&replayed, RESOLUTION_LABEL, side);
        if events.len() != 1 || events[0].outcome != Outcome::Applied {
            return Err(format!(
                "R1 was not applied exactly once on {side}: {events:?}"
            ));
        }
        if replayed
            .replica(side)
            .get_change_by_hash(&r1.hash())
            .is_none()
        {
            return Err(format!("replica {side} does not contain R1"));
        }
    }
    expect_on_both(
        &replayed,
        &seed,
        "status",
        &[(text(expected.0), expected.1)],
    )?;
    let final_state = &replayed.final_state;
    if !final_state.converged || !final_state.conflicts.is_empty() {
        return Err(format!(
            "expected convergence without conflicts, got converged={} conflicts={:?}",
            final_state.converged, final_state.conflicts
        ));
    }
    let work_order = final_state
        .work_order
        .as_ref()
        .ok_or("no shared final work order")?;
    let want = [
        ("status", text(expected.0)),
        ("filter_code", text("F7")),
        ("replacement_count", Scalar::Int(2)),
    ];
    for (key, value) in want {
        if work_order.get(key) != Some(&value) {
            return Err(format!("final {key} is {:?}", work_order.get(key)));
        }
    }
    let hash = r1.hash().to_string();
    Ok(format!(
        "R1 ({}…) reached A and B; both replicas converged on status = {} with no conflict",
        hash.get(..8).unwrap_or(&hash),
        expected.0
    ))
}

fn resolve_b_converges_on_needs_parts() -> CheckResult {
    check_resolution(Side::B, ("needs_parts", "B"))
}

fn resolve_a_converges_on_complete() -> CheckResult {
    check_resolution(Side::A, ("complete", "resolver"))
}

fn same_final_state(variant: &str, name: &str) -> CheckResult {
    let seed = fixture(SEED_FIXTURE)?;
    let other = fixture(variant)?;
    for choose in [None, Some(Side::B)] {
        let forward = run(&seed, choose)?;
        let replayed = run(&other, choose)?;
        if forward.final_state != replayed.final_state {
            return Err(format!(
                "{name} delivery ends in a different final state (resolution {choose:?})"
            ));
        }
    }
    Ok(format!(
        "seed and {name} delivery end in identical final states (heads, work order, conflicts), without resolution and after resolving with B"
    ))
}

fn reverse_delivery_same_final_state() -> CheckResult {
    same_final_state(REVERSE_FIXTURE, "reverse")
}

fn duplicate_delivery_same_final_state() -> CheckResult {
    same_final_state(DUPLICATE_FIXTURE, "duplicate")
}

fn reverse_delivery_queues_a2_until_a1() -> CheckResult {
    let reverse = fixture(REVERSE_FIXTURE)?;
    let replayed = run(&reverse, None)?;
    let a2 = delivery_events(&replayed, "A2", Side::B);
    let a1 = delivery_events(&replayed, "A1", Side::B);
    match (a2.as_slice(), a1.as_slice()) {
        ([queued], [applied])
            if queued.outcome == Outcome::Queued
                && queued.missing == ["A1"]
                && applied.outcome == Outcome::Applied
                && applied.released == ["A2"] =>
        {
            Ok("A2 reached B first and was queued (missing A1); delivering A1 applied both".into())
        }
        _ => Err(format!("unexpected events: A2 {a2:?}, A1 {a1:?}")),
    }
}

fn duplicate_delivery_is_a_noop() -> CheckResult {
    let duplicate = fixture(DUPLICATE_FIXTURE)?;
    let replayed = run(&duplicate, None)?;
    let positions: Vec<usize> = replayed
        .frames
        .iter()
        .filter(|f| {
            f.event
                .as_ref()
                .is_some_and(|e| e.change == "A2" && e.to == Some(Side::B))
        })
        .map(|f| f.index)
        .collect();
    let [first, second] = positions.as_slice() else {
        return Err(format!(
            "expected two deliveries of A2 to B, found {positions:?}"
        ));
    };
    let outcome = |i: usize| replayed.frames[i].event.as_ref().map(|e| e.outcome);
    if outcome(*first) != Some(Outcome::Applied) || outcome(*second) != Some(Outcome::Duplicate) {
        return Err(format!(
            "outcomes were {:?} then {:?}",
            outcome(*first),
            outcome(*second)
        ));
    }
    let before = &replayed.frames[second - 1].replicas.b;
    let after = &replayed.frames[*second].replicas.b;
    if before.heads != after.heads || before.work_order != after.work_order {
        return Err("the duplicate delivery changed replica B".into());
    }
    Ok("the second delivery of A2 to B was reported as duplicate and left B unchanged".into())
}

fn export_roundtrip_identical() -> CheckResult {
    let seed = fixture(SEED_FIXTURE)?;
    for choose in [None, Some(Side::B)] {
        let replayed = run(&seed, choose)?;
        let exported = serde_json::to_string(&replayed.export).map_err(|e| e.to_string())?;
        let loaded =
            load_replay(&exported).map_err(|e| format!("loading the export failed: {e}"))?;
        if loaded.export != replayed.export
            || loaded.frames != replayed.frames
            || loaded.final_state != replayed.final_state
        {
            return Err(format!("the loaded replay differs (resolution {choose:?})"));
        }
        // A JSON tool that re-sorts object members must not break the replay.
        let resorted = serde_json::to_value(&replayed.export)
            .and_then(|v| serde_json::to_string(&v))
            .map_err(|e| e.to_string())?;
        let reloaded = load_replay(&resorted)
            .map_err(|e| format!("loading the key-sorted export failed: {e}"))?;
        if reloaded.export.changes != replayed.export.changes {
            return Err("the key-sorted export re-created different changes".into());
        }
        let request = format!(r#"{{"command":"replay","replay":{exported}}}"#);
        let response = protocol::run(request.as_bytes());
        let original = protocol::replay_body(&replayed).map_err(|e| e.to_string())?;
        if response.exit_code != 0 || response.body != original {
            return Err(format!(
                "the protocol round trip differs (resolution {choose:?}, exit {})",
                response.exit_code
            ));
        }
    }
    Ok(
        "exporting and loading the replay re-creates identical changes, frames and final state"
            .into(),
    )
}

fn tampered_replay_rejected() -> CheckResult {
    let seed = fixture(SEED_FIXTURE)?;
    let replayed = run(&seed, Some(Side::B))?;
    // serde_json's Value re-sorts object members; the untouched export must still load, so
    // each rejection below is caused by the tampering alone.
    let original = serde_json::to_value(&replayed.export).map_err(|e| e.to_string())?;
    let control = serde_json::to_string(&original).map_err(|e| e.to_string())?;
    load_replay(&control).map_err(|e| format!("the untouched export was rejected: {e}"))?;

    let mut cases: Vec<(&str, Value)> = Vec::new();

    let mut final_value = original.clone();
    if let Some(status) = final_value.pointer_mut("/final/work_order/status") {
        *status = Value::from("complete");
    }
    cases.push(("final status", final_value));

    let mut hash = original.clone();
    if let Some(Value::String(h)) = hash.pointer_mut("/changes/2/hash") {
        let flipped = if h.starts_with('0') { "1" } else { "0" };
        h.replace_range(..1, flipped);
    }
    cases.push(("change hash", hash));

    let mut bytes = original.clone();
    if let Some(Value::String(b)) = bytes.pointer_mut("/changes/1/bytes") {
        use base64::Engine as _;
        let engine = base64::engine::general_purpose::STANDARD;
        let mut raw = engine.decode(b.as_bytes()).map_err(|e| e.to_string())?;
        let middle = raw.len() / 2;
        if let Some(byte) = raw.get_mut(middle) {
            *byte ^= 0x01;
        }
        *b = engine.encode(&raw);
    }
    cases.push(("change bytes", bytes));

    let mut choice = original.clone();
    if let Some(c) = choice.pointer_mut("/resolution/choose") {
        *c = Value::from("A");
    }
    cases.push(("resolution choice", choice));

    for (what, tampered) in &cases {
        if tampered == &original {
            return Err(format!("could not tamper with the {what}"));
        }
        let text = serde_json::to_string(tampered).map_err(|e| e.to_string())?;
        match load_replay(&text) {
            Err(e) if e.code == ErrorCode::ReplayMismatch => {}
            Err(e) => {
                return Err(format!(
                    "tampered {what}: expected replay_mismatch, got {e}"
                ));
            }
            Ok(_) => return Err(format!("tampered {what} was accepted")),
        }
    }
    Ok("replays with a changed final status, change hash, change bytes or resolution choice are rejected with replay_mismatch".into())
}

fn deterministic_rerun() -> CheckResult {
    let seed = fixture(SEED_FIXTURE)?;
    let first = protocol::replay_body(&run(&seed, Some(Side::B))?).map_err(|e| e.to_string())?;
    let second = protocol::replay_body(&run(&seed, Some(Side::B))?).map_err(|e| e.to_string())?;
    if first != second {
        return Err("two runs of the same fixture produced different output".into());
    }
    Ok("two runs of the seed fixture produce byte-identical frames, final state and export".into())
}

fn resolution_without_conflict_rejected() -> CheckResult {
    let mut calm = fixture(SEED_FIXTURE)?;
    let b2 = calm
        .edits
        .iter_mut()
        .find(|e| e.id == "B2")
        .ok_or("the seed fixture has no edit B2")?;
    b2.set.0 = vec![("replacement_count".to_owned(), Scalar::Int(3))];
    match replay(&calm, Some(Side::B)) {
        Err(e) if e.code == ErrorCode::NoConflict => {
            Ok("resolving a run without concurrent values is rejected with no_conflict".into())
        }
        Err(e) => Err(format!("expected no_conflict, got {e}")),
        Ok(_) => Err("a resolution without any conflict was accepted".into()),
    }
}
