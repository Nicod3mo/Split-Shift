//! The `splitshift.replay.v1` export and loading it back with full verification.

use automerge::Change;
use base64::Engine as _;
use base64::engine::general_purpose::STANDARD;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use serde_json::value::RawValue;

use crate::engine::{CapturedChange, Replay, replay};
use crate::error::{CoreError, ErrorCode, expect_object, expect_object_items};
use crate::fixture::{Fixture, Side, parse_fixture};
use crate::model::FinalState;
use crate::{MAX_DOCUMENT_BYTES, REPLAY_SCHEMA};

/// A replayable record of the input, the resolution and every captured change.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct ReplayExport {
    pub schema: String,
    /// The input fixture, normalised (re-serialised from the parsed form, key order kept).
    pub fixture: Fixture,
    pub resolution: Option<ResolutionRecord>,
    /// Captured changes in capture order: `base`, the edits, then `R1`.
    pub changes: Vec<ChangeRecord>,
    #[serde(rename = "final")]
    pub final_state: FinalState,
}

/// The resolution choice and what it produced.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ResolutionRecord {
    pub choose: Side,
    /// The conflicting keys R1 wrote.
    pub keys: Vec<String>,
    /// Label of the resolution change, `R1`.
    pub change: String,
}

/// One captured change: metadata plus the exact bytes (standard base64).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ChangeRecord {
    pub label: String,
    pub actor: String,
    pub seq: u64,
    pub hash: String,
    pub deps: Vec<String>,
    pub bytes: String,
}

impl ChangeRecord {
    pub fn from_captured(change: &CapturedChange) -> Self {
        Self {
            label: change.label.clone(),
            actor: change.actor_hex(),
            seq: change.seq(),
            hash: change.hash().to_string(),
            deps: change.deps().iter().map(ToString::to_string).collect(),
            bytes: STANDARD.encode(change.bytes()),
        }
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ReplayDocument<'a> {
    schema: String,
    #[serde(borrow)]
    fixture: &'a RawValue,
    #[serde(default)]
    resolution: Option<ResolutionRecord>,
    changes: Vec<ChangeRecord>,
    #[serde(rename = "final")]
    final_state: Value,
}

/// Loads a replay export: re-runs it from its fixture and resolution, then checks that every
/// recorded change (bytes, hash, actor, seq, deps), the resolution and the final state match.
pub fn load_replay(text: &str) -> Result<Replay, CoreError> {
    if text.len() > MAX_DOCUMENT_BYTES {
        return Err(CoreError::too_large(format!(
            "the replay is {} bytes; the limit is {MAX_DOCUMENT_BYTES} bytes (256 KiB)",
            text.len()
        )));
    }
    let code = ErrorCode::InvalidReplay;
    let shape: Value =
        serde_json::from_str(text).map_err(|e| CoreError::from_json(&e, code, "replay"))?;
    expect_object(&shape, "the replay", code)?;
    if let Some(resolution) = shape.get("resolution").filter(|r| !r.is_null()) {
        expect_object(resolution, "resolution", code)?;
    }
    expect_object_items(shape.get("changes"), "changes", code)?;
    let document: ReplayDocument<'_> =
        serde_json::from_str(text).map_err(|e| CoreError::from_json(&e, code, "replay"))?;
    if document.schema != REPLAY_SCHEMA {
        return Err(CoreError::invalid_replay(format!(
            "schema must be {REPLAY_SCHEMA:?}, got {:?}",
            document.schema
        )));
    }
    let fixture = parse_fixture(document.fixture.get())
        .map_err(|e| CoreError::invalid_replay(format!("fixture: {}", e.message)))?;
    let choose = document.resolution.as_ref().map(|r| r.choose);
    let replayed = replay(&fixture, choose).map_err(|e| match e.code {
        ErrorCode::NoConflict => CoreError::replay_mismatch(format!(
            "the recorded resolution cannot be re-created: {}",
            e.message
        )),
        ErrorCode::InvalidFixture => CoreError::invalid_replay(format!("fixture: {}", e.message)),
        _ => e,
    })?;
    verify(&document, &replayed.export)?;
    Ok(replayed)
}

fn verify(document: &ReplayDocument<'_>, export: &ReplayExport) -> Result<(), CoreError> {
    if document.changes.len() != export.changes.len() {
        return Err(CoreError::replay_mismatch(format!(
            "the replay records {} changes but re-running its fixture produces {}",
            document.changes.len(),
            export.changes.len()
        )));
    }
    for (i, (recorded, expected)) in document.changes.iter().zip(&export.changes).enumerate() {
        if recorded.label != expected.label {
            return Err(CoreError::replay_mismatch(format!(
                "changes[{i}] is labelled {:?} but re-running the fixture produces {:?}",
                recorded.label, expected.label
            )));
        }
        let name = &expected.label;
        let bytes = STANDARD.decode(&recorded.bytes).map_err(|e| {
            CoreError::replay_mismatch(format!("change {name}: bytes are not valid base64 ({e})"))
        })?;
        let decoded = Change::from_bytes(bytes).map_err(|e| {
            CoreError::replay_mismatch(format!(
                "change {name}: bytes are not a valid automerge change ({e})"
            ))
        })?;
        let decoded_hash = decoded.hash().to_string();
        if decoded_hash != recorded.hash {
            return Err(CoreError::replay_mismatch(format!(
                "change {name}: recorded hash {} does not match the hash of its bytes {decoded_hash}",
                recorded.hash
            )));
        }
        if recorded.hash != expected.hash {
            return Err(CoreError::replay_mismatch(format!(
                "change {name}: recorded hash {} differs from the recomputed hash {}",
                recorded.hash, expected.hash
            )));
        }
        if recorded.bytes != expected.bytes {
            return Err(CoreError::replay_mismatch(format!(
                "change {name}: recorded bytes differ from the recomputed change"
            )));
        }
        if recorded.actor != expected.actor
            || recorded.seq != expected.seq
            || recorded.deps != expected.deps
        {
            return Err(CoreError::replay_mismatch(format!(
                "change {name}: recorded actor, seq or deps differ from the recomputed change"
            )));
        }
    }
    if document.resolution != export.resolution {
        return Err(CoreError::replay_mismatch(
            "the recorded resolution (keys or change label) differs from the recomputed one",
        ));
    }
    let recomputed = serde_json::to_value(&export.final_state)
        .map_err(|e| CoreError::internal(format!("cannot serialise the final state: {e}")))?;
    let recorded = canonical_final(document.final_state.clone());
    let recomputed = canonical_final(recomputed);
    if let Some(difference) = first_difference("final", &recorded, &recomputed, 4) {
        return Err(CoreError::replay_mismatch(format!(
            "the recorded final state does not match the replay: {difference}"
        )));
    }
    Ok(())
}

/// The final state with the arrays that follow the fixture's key order sorted by key, so a
/// replay whose fixture members were re-sorted by a JSON tool still verifies. (Change bytes
/// never depend on member order; only the display order does.)
fn canonical_final(mut value: Value) -> Value {
    for pointer in [
        "/conflicts",
        "/replicas/A/work_order",
        "/replicas/B/work_order",
    ] {
        if let Some(Value::Array(items)) = value.pointer_mut(pointer) {
            items.sort_by(|a, b| {
                let key = |v: &Value| v.get("key").and_then(Value::as_str).map(str::to_owned);
                key(a).cmp(&key(b))
            });
        }
    }
    value
}

/// Path of the first difference between two JSON values, descending at most `depth` levels.
fn first_difference(
    path: &str,
    recorded: &Value,
    expected: &Value,
    depth: usize,
) -> Option<String> {
    if recorded == expected {
        return None;
    }
    if depth > 0 {
        match (recorded, expected) {
            (Value::Object(r), Value::Object(e)) => {
                for (key, ev) in e {
                    let Some(rv) = r.get(key) else {
                        return Some(format!("{path}.{key} is missing"));
                    };
                    if let Some(found) =
                        first_difference(&format!("{path}.{key}"), rv, ev, depth - 1)
                    {
                        return Some(found);
                    }
                }
                if let Some(key) = r.keys().find(|k| !e.contains_key(*k)) {
                    return Some(format!("{path}.{key} is not expected"));
                }
            }
            (Value::Array(r), Value::Array(e)) if r.len() == e.len() => {
                for (i, (rv, ev)) in r.iter().zip(e).enumerate() {
                    if let Some(found) =
                        first_difference(&format!("{path}[{i}]"), rv, ev, depth - 1)
                    {
                        return Some(found);
                    }
                }
            }
            _ => {}
        }
    }
    Some(format!("{path} differs"))
}
