//! Strict input validation and error codes.

mod common;

use common::*;
use serde_json::{Value, json};
use splitshift_core::{
    ErrorCode, MAX_DOCUMENT_BYTES, MAX_INPUT_BYTES, SEED_FIXTURE, Side, parse_fixture, replay,
};

#[track_caller]
fn rejects(fixture: &Value, needle: &str) {
    assert_error(parse(fixture), ErrorCode::InvalidFixture, needle);
}

#[track_caller]
fn protocol_error(request: &[u8], exit: i32, code: &str, needle: &str) {
    let response = splitshift_core::run(request);
    assert_eq!(response.exit_code, exit, "{}", response.body);
    let body: Value = serde_json::from_str(&response.body).expect("JSON body");
    let mut keys: Vec<&String> = body.as_object().expect("object").keys().collect();
    keys.sort();
    assert_eq!(keys, ["error", "ok"]);
    assert_eq!(body["ok"], false);
    assert_eq!(body["error"]["code"], code, "{}", response.body);
    let message = body["error"]["message"].as_str().expect("message");
    assert!(
        message.contains(needle),
        "{message:?} should contain {needle:?}"
    );
}

fn calm_fixture() -> Value {
    let mut fixture = seed_value();
    fixture["edits"][3]["set"] = json!({ "replacement_count": 3 });
    fixture
}

#[test]
fn the_embedded_fixtures_are_valid_and_differ_only_in_delivery() {
    let mut forward = serde_json::to_value(seed()).expect("serialises");
    for variant in [reverse(), duplicate()] {
        let mut other = serde_json::to_value(variant).expect("serialises");
        assert_ne!(forward["delivery"], other["delivery"]);
        forward["delivery"] = Value::Null;
        other["delivery"] = Value::Null;
        assert_eq!(forward, other);
    }
}

#[test]
fn unknown_fields_are_rejected() {
    let cases = [
        ("/colour", "unknown field `colour`"),
        ("/edits/0/note", "unknown field `note`"),
        ("/devices/A/serial", "unknown field `serial`"),
        ("/devices/C", "unknown field `C`"),
        ("/delivery/0/via", "unknown field `via`"),
    ];
    for (pointer, needle) in cases {
        let mut fixture = seed_value();
        let (parent, field) = pointer.rsplit_once('/').expect("pointer");
        fixture
            .pointer_mut(if parent.is_empty() { "" } else { parent })
            .and_then(Value::as_object_mut)
            .expect("parent object")
            .insert(field.to_owned(), json!("x"));
        rejects(&fixture, needle);
    }
}

#[test]
fn bad_actors_are_rejected() {
    for bad in [
        "A1A1A1A1A1A1A1A1A1A1A1A1A1A1A1A1",
        "a1a1",
        "g1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1",
        "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1",
        "",
    ] {
        let mut fixture = seed_value();
        fixture["devices"]["A"]["actor"] = json!(bad);
        rejects(
            &fixture,
            "devices.A.actor must be 32 lowercase hex characters",
        );
    }
    let mut fixture = seed_value();
    fixture["devices"]["B"]["actor"] = json!(splitshift_core::BASE_ACTOR);
    rejects(&fixture, "devices.B.actor must differ from the base actor");

    let mut fixture = seed_value();
    fixture["devices"]["A"]["actor"] = json!(splitshift_core::RESOLVER_ACTOR);
    rejects(
        &fixture,
        "devices.A.actor must differ from the resolver actor",
    );

    let mut fixture = seed_value();
    fixture["devices"]["B"]["actor"] = fixture["devices"]["A"]["actor"].clone();
    rejects(&fixture, "must be different");

    let mut fixture = seed_value();
    fixture["devices"]["A"]["actor"] = json!(5);
    rejects(&fixture, "invalid type");
}

#[test]
fn self_delivery_is_rejected() {
    let mut fixture = seed_value();
    fixture["delivery"][0] = json!({ "change": "A1", "to": "A" });
    rejects(&fixture, "delivery[0] delivers A1 back to device A");
}

#[test]
fn unknown_changes_are_rejected() {
    for unknown in ["A9", "base", "R1", ""] {
        let mut fixture = seed_value();
        fixture["delivery"][1]["change"] = json!(unknown);
        rejects(
            &fixture,
            &format!("delivery[1].change {unknown:?} does not name an edit"),
        );
    }
}

#[test]
fn oversized_input_is_rejected() {
    let padded = format!("{SEED_FIXTURE}{}", " ".repeat(MAX_DOCUMENT_BYTES));
    assert_error(parse_fixture(&padded), ErrorCode::TooLarge, "256 KiB");

    // Over 1 MiB on stdin.
    let request = format!(r#"{{"command":"selftest"}}{}"#, " ".repeat(MAX_INPUT_BYTES));
    protocol_error(request.as_bytes(), 2, "too_large", "1 MiB");

    // A fixture over 256 KiB inside a request under 1 MiB (padding inside the object).
    let inner = SEED_FIXTURE.replacen('{', &format!("{{{}", " ".repeat(MAX_DOCUMENT_BYTES)), 1);
    protocol_error(
        replay_request(&inner, "null").as_bytes(),
        2,
        "too_large",
        "256 KiB",
    );
}

#[test]
fn a_resolution_needs_a_conflict() {
    let calm = parse(&calm_fixture()).expect("valid fixture");
    assert_error(
        replay(&calm, Some(Side::B)),
        ErrorCode::NoConflict,
        "nothing to resolve",
    );
    let plain = run(&calm, None);
    assert!(plain.final_state.converged);
    assert!(plain.final_state.conflicts.is_empty());
    protocol_error(
        replay_request(&calm_fixture().to_string(), r#"{"choose":"B"}"#).as_bytes(),
        2,
        "no_conflict",
        "nothing to resolve",
    );
}

#[test]
fn work_order_rules() {
    let mut fixture = seed_value();
    fixture["work_order"]
        .as_object_mut()
        .expect("object")
        .remove("id");
    rejects(&fixture, "work_order must contain \"id\"");

    for bad_id in [json!(48213), json!(""), json!(null)] {
        let mut fixture = seed_value();
        fixture["work_order"]["id"] = bad_id;
        rejects(&fixture, "work_order.id must be a non-empty string");
    }

    let mut fixture = seed_value();
    fixture["work_order"]["asset"] = json!({ "unit": "RTU-3" });
    rejects(&fixture, "a scalar value");

    let mut fixture = seed_value();
    fixture["work_order"]["asset"] = json!(["RTU-3"]);
    rejects(&fixture, "a scalar value");

    let mut fixture = seed_value();
    fixture["work_order"]["customer"] = json!("x".repeat(501));
    rejects(&fixture, "work_order.customer is 501 characters long");

    let mut fixture = seed_value();
    fixture["work_order"]["k".repeat(65)] = json!(1);
    rejects(&fixture, "is 65 characters long");

    let mut fixture = seed_value();
    fixture["work_order"][""] = json!(1);
    rejects(&fixture, "must not be empty");

    let mut fixture = seed_value();
    for i in 0..26 {
        fixture["work_order"][format!("extra_{i}")] = json!(i);
    }
    rejects(&fixture, "work_order has 33 keys; at most 32 are allowed");

    let mut fixture = seed_value();
    fixture["work_order"]["technician"] = json!("line\nbreak");
    rejects(&fixture, "must not contain control characters");

    let duplicated = SEED_FIXTURE.replacen(
        r#""status": "dispatched","#,
        r#""status": "dispatched", "status": "open","#,
        1,
    );
    assert_error(
        parse_fixture(&duplicated),
        ErrorCode::InvalidFixture,
        "duplicate key `status`",
    );

    let huge = SEED_FIXTURE.replacen(
        r#""replacement_count": 0"#,
        r#""replacement_count": 9223372036854775808"#,
        1,
    );
    assert_error(
        parse_fixture(&huge),
        ErrorCode::InvalidFixture,
        "out of range",
    );

    // Floats, booleans and null are scalars too, and survive the round trip.
    let mut fixture = seed_value();
    fixture["work_order"]["pressure"] = json!(2.5);
    fixture["work_order"]["urgent"] = json!(false);
    fixture["work_order"]["notes"] = json!(null);
    let parsed = parse(&fixture).expect("valid fixture");
    let replayed = run(&parsed, None);
    let text = serde_json::to_string(&replayed.export).expect("serialises");
    assert_eq!(
        splitshift_core::load_replay(&text).expect("loads").export,
        replayed.export
    );
}

#[test]
fn edit_rules() {
    let mut fixture = seed_value();
    fixture["edits"] = json!([]);
    rejects(&fixture, "edits must contain at least one edit");

    let mut fixture = seed_value();
    let edits: Vec<Value> = (0..65)
        .map(|i| json!({ "id": format!("E{i}"), "device": "A", "at": "2026-11-28T14:02:11Z", "set": { "status": format!("s{i}") } }))
        .collect();
    fixture["edits"] = Value::Array(edits);
    fixture["delivery"] = json!([]);
    rejects(&fixture, "edits has 65 entries; at most 64 are allowed");

    let mut fixture = seed_value();
    fixture["edits"][2]["id"] = json!("A1");
    rejects(&fixture, "edits[2].id \"A1\" is used by more than one edit");

    for bad in ["A 1", "", "ABCDEFGHIJKLMNOPQ", "A/1"] {
        let mut fixture = seed_value();
        fixture["edits"][0]["id"] = json!(bad);
        rejects(&fixture, "must be 1 to 16 characters");
    }

    for reserved in ["base", "R1"] {
        let mut fixture = seed_value();
        fixture["edits"][0]["id"] = json!(reserved);
        rejects(&fixture, "is reserved");
    }

    let mut fixture = seed_value();
    fixture["edits"][0]["device"] = json!("C");
    rejects(&fixture, "unknown variant `C`, expected `A` or `B`");

    for bad in [
        "yesterday",
        "2026-11-28T14:02:11+02:00",
        "2026-02-30T10:00:00Z",
        "2026-11-28",
    ] {
        let mut fixture = seed_value();
        fixture["edits"][0]["at"] = json!(bad);
        rejects(&fixture, "is not an RFC 3339 UTC timestamp");
    }

    let mut fixture = seed_value();
    fixture["edits"][0]["set"] = json!({});
    rejects(&fixture, "edits[0].set must have 1 to 8 keys, got 0");

    let mut fixture = seed_value();
    fixture["edits"][0]["set"] =
        json!({ "a": 1, "b": 2, "c": 3, "d": 4, "e": 5, "f": 6, "g": 7, "h": 8, "i": 9 });
    rejects(&fixture, "edits[0].set must have 1 to 8 keys, got 9");

    let mut fixture = seed_value();
    fixture["edits"][0]["set"] = json!({ "colour": "red" });
    rejects(
        &fixture,
        "edits[0].set key \"colour\" is not a work_order key",
    );

    let mut fixture = seed_value();
    fixture["edits"][0]["set"] = json!({ "id": "WO-1" });
    rejects(&fixture, "edits[0].set must not change the work order id");

    let mut fixture = seed_value();
    fixture["edits"][0]["set"] = json!({ "filter_code": ["F7"] });
    rejects(&fixture, "a scalar value");
}

#[test]
fn an_edit_that_changes_nothing_is_rejected() {
    let mut fixture = seed_value();
    fixture["edits"][0]["set"] = json!({ "filter_code": "F3" });
    let parsed = parse(&fixture).expect("structurally valid");
    assert_error(
        replay(&parsed, None),
        ErrorCode::InvalidFixture,
        "edits[0] (A1) changes nothing",
    );
}

#[test]
fn schema_title_and_delivery_rules() {
    let mut fixture = seed_value();
    fixture["schema"] = json!("splitshift.fixture.v2");
    rejects(&fixture, "schema must be \"splitshift.fixture.v1\"");

    let mut fixture = seed_value();
    fixture["title"] = json!("");
    rejects(&fixture, "title must not be empty");

    let mut fixture = seed_value();
    fixture["title"] = json!("t".repeat(201));
    rejects(&fixture, "title is 201 characters long");

    let mut fixture = seed_value();
    fixture.as_object_mut().expect("object").remove("title");
    rejects(&fixture, "missing field `title`");

    let mut fixture = seed_value();
    fixture["devices"]["A"]["label"] = json!("");
    rejects(&fixture, "devices.A.label must not be empty");

    let mut fixture = seed_value();
    let steps: Vec<Value> = (0..257)
        .map(|_| json!({ "change": "A1", "to": "B" }))
        .collect();
    fixture["delivery"] = Value::Array(steps);
    rejects(
        &fixture,
        "delivery has 257 entries; at most 256 are allowed",
    );

    let mut fixture = seed_value();
    fixture["delivery"][0]["to"] = json!("C");
    rejects(&fixture, "unknown variant `C`");

    // No delivery at all is allowed: the devices simply never sync.
    let mut fixture = seed_value();
    fixture["delivery"] = json!([]);
    let replayed = run(&parse(&fixture).expect("valid"), None);
    assert!(!replayed.final_state.converged);
}

#[test]
fn objects_must_be_objects() {
    let mut fixture = seed_value();
    let devices = fixture["devices"].clone();
    fixture["devices"] = json!([devices["A"], devices["B"]]);
    rejects(&fixture, "devices must be a JSON object");

    let mut fixture = seed_value();
    fixture["edits"][0] = json!(["A1", "A", "2026-11-28T14:02:11Z", { "filter_code": "F7" }]);
    rejects(&fixture, "edits[0] must be a JSON object");

    let mut fixture = seed_value();
    fixture["delivery"][0] = json!(["A1", "B"]);
    rejects(&fixture, "delivery[0] must be a JSON object");

    let mut fixture = seed_value();
    fixture["work_order"] = json!([["id", "WO-1"]]);
    rejects(&fixture, "an object of scalar values");

    assert_error(
        parse_fixture("[1, 2]"),
        ErrorCode::InvalidFixture,
        "the fixture must be a JSON object",
    );
    assert_error(
        parse_fixture("{\"schema\":"),
        ErrorCode::InvalidJson,
        "not valid JSON",
    );
}

#[test]
fn request_envelope_errors_are_invalid_json() {
    protocol_error(b"{not json", 2, "invalid_json", "not valid JSON");
    protocol_error(b"", 2, "invalid_json", "not valid JSON");
    protocol_error(&[0xff, 0xfe, 0x7b], 2, "invalid_json", "UTF-8");
    protocol_error(
        b"[]",
        2,
        "invalid_json",
        "the request must be a JSON object",
    );
    protocol_error(
        br#"{"command":"dance"}"#,
        2,
        "invalid_json",
        "unknown command \"dance\"",
    );
    protocol_error(
        br#"{"fixture":{}}"#,
        2,
        "invalid_json",
        "missing field `command`",
    );
    protocol_error(
        br#"{"command":"replay"}"#,
        2,
        "invalid_json",
        "needs a \"fixture\" or a \"replay\"",
    );
    protocol_error(
        br#"{"command":"replay","fixture":{},"replay":{}}"#,
        2,
        "invalid_json",
        "not both",
    );
    protocol_error(
        br#"{"command":"replay","replay":{},"resolution":{"choose":"A"}}"#,
        2,
        "invalid_json",
        "cannot be combined",
    );
    protocol_error(
        replay_request(SEED_FIXTURE, r#"{"choose":"C"}"#).as_bytes(),
        2,
        "invalid_json",
        "unknown variant `C`",
    );
    protocol_error(
        replay_request(SEED_FIXTURE, r#"{"choose":"A","why":1}"#).as_bytes(),
        2,
        "invalid_json",
        "unknown field `why`",
    );
    protocol_error(
        replay_request(SEED_FIXTURE, r#"["A"]"#).as_bytes(),
        2,
        "invalid_json",
        "resolution must be a JSON object",
    );
    protocol_error(
        br#"{"command":"selftest","extra":1}"#,
        2,
        "invalid_json",
        "unknown field `extra`",
    );
    protocol_error(
        br#"{"command":"selftest","fixture":{}}"#,
        2,
        "invalid_json",
        "takes no other fields",
    );
    protocol_error(
        br#"{"command":"replay","fixture":[1]}"#,
        2,
        "invalid_fixture",
        "the fixture must be a JSON object",
    );
    protocol_error(
        br#"{"command":"replay","replay":"x"}"#,
        2,
        "invalid_replay",
        "the replay must be a JSON object",
    );
}

#[test]
fn successful_protocol_responses_have_the_documented_shape() {
    let (exit, body) = protocol(&replay_request(SEED_FIXTURE, "null"));
    assert_eq!(exit, 0);
    let mut keys: Vec<&String> = body.as_object().expect("object").keys().collect();
    keys.sort();
    assert_eq!(keys, ["export", "final", "frames", "ok"]);
    assert_eq!(body["ok"], true);
    assert_eq!(body["frames"].as_array().map(Vec::len), Some(11));
    assert_eq!(body["final"], body["export"]["final"]);

    let (exit, body) = protocol(r#"{"command":"selftest"}"#);
    assert_eq!(exit, 0, "{body}");
    assert_eq!(body["ok"], true);
    for check in body["checks"].as_array().expect("checks") {
        assert_eq!(check["passed"], true, "{check}");
    }
}
