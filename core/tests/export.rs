//! The replay export: shape, round trip and tamper detection.

mod common;

use base64::Engine as _;
use base64::engine::general_purpose::STANDARD;
use common::*;
use serde_json::{Value, json};
use splitshift_core::automerge::Change;
use splitshift_core::{ErrorCode, REPLAY_SCHEMA, Side, load_replay};

fn export_value(choose: Option<Side>) -> Value {
    serde_json::to_value(&run(&seed(), choose).export).expect("the export serialises")
}

fn load(value: &Value) -> Result<splitshift_core::Replay, splitshift_core::CoreError> {
    load_replay(&value.to_string())
}

#[test]
fn export_has_the_documented_shape() {
    let replayed = run(&seed(), Some(Side::B));
    let value = serde_json::to_value(&replayed.export).expect("serialises");
    let keys: Vec<&str> = value
        .as_object()
        .expect("object")
        .keys()
        .map(String::as_str)
        .collect();
    let mut expected = vec!["changes", "final", "fixture", "resolution", "schema"];
    expected.sort_unstable();
    assert_eq!(keys, expected);
    assert_eq!(value["schema"], REPLAY_SCHEMA);
    assert_eq!(
        value["resolution"],
        json!({ "choose": "B", "keys": ["status"], "change": "R1" })
    );
    // The fixture is the input, normalised: re-parsing it gives the same fixture.
    assert_eq!(value["fixture"], seed_value());

    let labels: Vec<&str> = replayed
        .export
        .changes
        .iter()
        .map(|c| c.label.as_str())
        .collect();
    assert_eq!(labels, ["base", "A1", "A2", "B1", "B2", "R1"]);
    for (record, captured) in replayed.export.changes.iter().zip(&replayed.changes) {
        let bytes = STANDARD.decode(&record.bytes).expect("standard base64");
        assert_eq!(bytes, captured.bytes(), "bytes of {}", record.label);
        let change = Change::from_bytes(bytes).expect("the bytes are an automerge change");
        assert_eq!(change.hash().to_string(), record.hash);
        assert_eq!(change.actor_id().to_hex_string(), record.actor);
        assert_eq!(change.seq(), record.seq);
        let deps: Vec<String> = change.deps().iter().map(ToString::to_string).collect();
        assert_eq!(deps, record.deps);
    }

    let final_value = &value["final"];
    assert_eq!(final_value["converged"], true);
    assert_eq!(final_value["work_order"]["status"], "needs_parts");
    assert_eq!(final_value["work_order"]["filter_code"], "F7");
    assert_eq!(final_value["work_order"]["replacement_count"], 2);
    assert_eq!(
        final_value["heads"],
        json!([replayed.change("R1").expect("R1").hash().to_string()])
    );
}

#[test]
fn export_without_resolution_records_null() {
    let value = export_value(None);
    assert_eq!(value["resolution"], Value::Null);
    assert_eq!(value["changes"].as_array().map(Vec::len), Some(5));
    assert_eq!(value["final"]["conflicts"][0]["key"], "status");
}

#[test]
fn loading_an_export_reproduces_it_exactly() {
    for fixture in [seed(), reverse(), duplicate()] {
        for choose in [None, Some(Side::B), Some(Side::A)] {
            let replayed = run(&fixture, choose);
            let text = serde_json::to_string(&replayed.export).expect("serialises");
            let loaded = load_replay(&text).expect("the export loads");
            assert_eq!(loaded.export, replayed.export);
            assert_eq!(loaded.frames, replayed.frames);
            assert_eq!(loaded.final_state, replayed.final_state);
            assert_eq!(
                serde_json::to_string(&loaded.export).expect("serialises"),
                text
            );
        }
    }
}

#[test]
fn loading_a_pretty_printed_export_works() {
    let replayed = run(&seed(), Some(Side::B));
    let pretty = serde_json::to_string_pretty(&replayed.export).expect("serialises");
    let loaded = load_replay(&pretty).expect("loads");
    assert_eq!(loaded.export, replayed.export);
}

#[test]
fn the_protocol_round_trip_is_byte_identical() {
    let fixture = splitshift_core::SEED_FIXTURE;
    let first = splitshift_core::run(replay_request(fixture, r#"{"choose":"B"}"#).as_bytes());
    assert_eq!(first.exit_code, 0);
    // Take the export text exactly as written (a `Value` would re-sort its members).
    #[derive(serde::Deserialize)]
    struct Body<'a> {
        #[serde(borrow)]
        export: &'a serde_json::value::RawValue,
    }
    let body: Body<'_> = serde_json::from_str(&first.body).expect("JSON");
    let request = format!(r#"{{"command":"replay","replay":{}}}"#, body.export.get());
    let second = splitshift_core::run(request.as_bytes());
    assert_eq!(second.exit_code, 0, "{}", second.body);
    assert_eq!(second.body, first.body);
}

#[test]
fn an_export_whose_keys_were_re_sorted_still_loads() {
    // serde_json's Value (like Go's map[string]any) re-sorts object members. JSON objects are
    // unordered, so the change hashes must not depend on member order.
    for choose in [None, Some(Side::B)] {
        let replayed = run(&seed(), choose);
        let resorted = export_value(choose);
        let original_order =
            serde_json::to_string(&replayed.export.fixture.work_order).expect("serialises");
        assert_ne!(
            resorted["fixture"]["work_order"].to_string(),
            original_order,
            "the test needs a re-sorted work order"
        );
        let loaded = load(&resorted).expect("the key-sorted export loads");
        assert_eq!(loaded.export.changes, replayed.export.changes);
        assert_eq!(loaded.final_state.converged, replayed.final_state.converged);
        assert_eq!(loaded.final_state.heads, replayed.final_state.heads);
        assert_eq!(
            loaded.final_state.work_order.as_ref().map(|w| w.len()),
            Some(7)
        );
        // Display order follows the (now sorted) fixture: id first, then its member order.
        let order: Vec<&str> = loaded
            .final_state
            .replicas
            .a
            .work_order
            .iter()
            .map(|e| e.key.as_str())
            .collect();
        assert_eq!(
            order,
            [
                "id",
                "asset",
                "customer",
                "filter_code",
                "replacement_count",
                "status",
                "technician"
            ]
        );
    }
}

fn assert_mismatch(value: &Value, what: &str) {
    match load(value) {
        Err(e) => assert_eq!(e.code, ErrorCode::ReplayMismatch, "{what}: {e}"),
        Ok(_) => panic!("{what}: a tampered replay was accepted"),
    }
}

#[test]
fn a_changed_final_state_is_rejected() {
    let mut value = export_value(Some(Side::B));
    value["final"]["work_order"]["status"] = json!("complete");
    assert_error(
        load(&value),
        ErrorCode::ReplayMismatch,
        "final.work_order.status",
    );

    let mut value = export_value(Some(Side::B));
    value["final"]["converged"] = json!(false);
    assert_mismatch(&value, "converged flag");

    let mut value = export_value(None);
    value["final"]["conflicts"] = json!([]);
    assert_mismatch(&value, "conflicts");
}

#[test]
fn a_changed_hash_is_rejected() {
    let mut value = export_value(Some(Side::B));
    let hash = value["changes"][2]["hash"]
        .as_str()
        .expect("hash")
        .to_owned();
    let flipped = if hash.starts_with('0') { "1" } else { "0" };
    value["changes"][2]["hash"] = json!(format!("{flipped}{}", &hash[1..]));
    assert_error(load(&value), ErrorCode::ReplayMismatch, "change A2");
}

#[test]
fn changed_bytes_are_rejected() {
    for index in 0..6 {
        let mut value = export_value(Some(Side::B));
        let bytes = value["changes"][index]["bytes"].as_str().expect("bytes");
        let mut raw = STANDARD.decode(bytes).expect("base64");
        let middle = raw.len() / 2;
        raw[middle] ^= 0x01;
        value["changes"][index]["bytes"] = json!(STANDARD.encode(&raw));
        assert_mismatch(&value, &format!("bytes of change {index}"));
    }
    let mut value = export_value(None);
    value["changes"][1]["bytes"] = json!("not base64!");
    assert_error(load(&value), ErrorCode::ReplayMismatch, "base64");
}

#[test]
fn a_swapped_or_missing_change_is_rejected() {
    let mut value = export_value(None);
    let changes = value["changes"].as_array_mut().expect("array");
    changes.swap(1, 3);
    assert_mismatch(&value, "swapped changes");

    let mut value = export_value(None);
    value["changes"].as_array_mut().expect("array").pop();
    assert_error(load(&value), ErrorCode::ReplayMismatch, "records 4 changes");

    let mut value = export_value(None);
    value["changes"][1]["seq"] = json!(7);
    assert_mismatch(&value, "seq");
}

#[test]
fn a_changed_resolution_is_rejected() {
    let mut value = export_value(Some(Side::B));
    value["resolution"]["choose"] = json!("A");
    assert_mismatch(&value, "choice");

    let mut value = export_value(Some(Side::B));
    value["resolution"]["keys"] = json!(["status", "filter_code"]);
    assert_mismatch(&value, "keys");

    let mut value = export_value(Some(Side::B));
    value["resolution"] = Value::Null;
    assert_mismatch(&value, "dropped resolution");
}

#[test]
fn a_changed_fixture_no_longer_matches_its_changes() {
    let mut value = export_value(None);
    value["fixture"]["edits"][0]["set"]["filter_code"] = json!("F8");
    assert_mismatch(&value, "edited fixture value");

    let mut value = export_value(None);
    value["fixture"]["edits"][1]["at"] = json!("2026-11-28T14:05:41Z");
    assert_mismatch(&value, "edited timestamp");
}

#[test]
fn a_resolution_without_conflict_cannot_be_recreated() {
    let mut value = export_value(Some(Side::B));
    value["fixture"]["edits"][3]["set"] = json!({ "replacement_count": 3 });
    assert_error(
        load(&value),
        ErrorCode::ReplayMismatch,
        "no work order key has concurrent values",
    );
}

#[test]
fn malformed_replays_are_invalid() {
    let mut value = export_value(None);
    value["schema"] = json!("splitshift.replay.v0");
    assert_error(load(&value), ErrorCode::InvalidReplay, "schema");

    let mut value = export_value(None);
    value["extra"] = json!(1);
    assert_error(
        load(&value),
        ErrorCode::InvalidReplay,
        "unknown field `extra`",
    );

    let mut value = export_value(None);
    value.as_object_mut().expect("object").remove("changes");
    assert_error(
        load(&value),
        ErrorCode::InvalidReplay,
        "missing field `changes`",
    );

    let mut value = export_value(None);
    value["changes"][0]["note"] = json!("x");
    assert_error(
        load(&value),
        ErrorCode::InvalidReplay,
        "unknown field `note`",
    );

    let mut value = export_value(None);
    value["fixture"]["devices"]["A"]["actor"] = json!("XYZ");
    assert_error(
        load(&value),
        ErrorCode::InvalidReplay,
        "fixture: devices.A.actor",
    );

    assert_error(
        load_replay("{not json"),
        ErrorCode::InvalidJson,
        "not valid JSON",
    );
    assert_error(
        load_replay("[]"),
        ErrorCode::InvalidReplay,
        "must be a JSON object",
    );

    let mut value = export_value(None);
    value["changes"][0] = json!(["base", "d0", 1, "h", [], ""]);
    assert_error(
        load(&value),
        ErrorCode::InvalidReplay,
        "changes[0] must be a JSON object",
    );
}

#[test]
fn oversized_replays_are_rejected() {
    let value = export_value(None);
    let text = format!(
        "{}{}",
        value,
        " ".repeat(splitshift_core::MAX_DOCUMENT_BYTES)
    );
    assert_error(load_replay(&text), ErrorCode::TooLarge, "256 KiB");
}
