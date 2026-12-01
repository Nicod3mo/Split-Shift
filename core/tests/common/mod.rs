//! Helpers shared by the integration tests.
#![allow(dead_code)]

use serde_json::Value;
use splitshift_core::automerge::{AutoCommit, ChangeHash, ReadDoc};
use splitshift_core::engine::{op_parts, scalar_of};
use splitshift_core::{
    BASE_ACTOR, CoreError, Delivery, ErrorCode, Event, Fixture, FrameKind, RESOLVER_ACTOR, Replay,
    Scalar, Side,
};

pub fn seed() -> Fixture {
    splitshift_core::parse_fixture(splitshift_core::SEED_FIXTURE)
        .expect("the seed fixture is valid")
}

pub fn reverse() -> Fixture {
    splitshift_core::parse_fixture(splitshift_core::REVERSE_FIXTURE)
        .expect("the reverse fixture is valid")
}

pub fn duplicate() -> Fixture {
    splitshift_core::parse_fixture(splitshift_core::DUPLICATE_FIXTURE)
        .expect("the duplicate fixture is valid")
}

pub fn run(fixture: &Fixture, choose: Option<Side>) -> Replay {
    splitshift_core::replay(fixture, choose).expect("the replay succeeds")
}

pub fn s(text: &str) -> Scalar {
    Scalar::Str(text.to_owned())
}

/// Device name for an actor of this replay.
pub fn device(replayed: &Replay, actor: &str) -> String {
    let devices = &replayed.export.fixture.devices;
    if actor == devices.a.actor {
        "A".to_owned()
    } else if actor == devices.b.actor {
        "B".to_owned()
    } else if actor == BASE_ACTOR {
        "base".to_owned()
    } else if actor == RESOLVER_ACTOR {
        "resolver".to_owned()
    } else {
        actor.to_owned()
    }
}

/// `(value, device)` for every value automerge's `get_all` returns for a work order key on one
/// replica document.
pub fn get_all(replayed: &Replay, side: Side, key: &str) -> Vec<(Scalar, String)> {
    let doc = replayed.replica(side);
    let wo = splitshift_core::work_order_id(doc).expect("the document has a work_order map");
    doc.get_all(&wo, key)
        .expect("get_all succeeds")
        .iter()
        .map(|(value, id)| (scalar_of(value), device(replayed, &op_parts(id).1)))
        .collect()
}

pub fn pairs(expected: &[(Scalar, &str)]) -> Vec<(Scalar, String)> {
    expected
        .iter()
        .map(|(v, d)| (v.clone(), (*d).to_owned()))
        .collect()
}

pub fn heads(doc: &AutoCommit) -> Vec<ChangeHash> {
    doc.clone().get_heads()
}

pub fn hash_of(replayed: &Replay, label: &str) -> ChangeHash {
    replayed
        .change(label)
        .unwrap_or_else(|| panic!("change {label} was captured"))
        .hash()
}

pub fn delivery_events<'r>(replayed: &'r Replay, change: &str, to: Side) -> Vec<&'r Event> {
    replayed
        .frames
        .iter()
        .filter(|f| f.kind == FrameKind::Deliver)
        .filter_map(|f| f.event.as_ref())
        .filter(|e| e.change == change && e.to == Some(to))
        .collect()
}

/// The seed fixture with another delivery order. Built on the typed fixture so the key order
/// of the work order is kept exactly (a `serde_json::Value` would sort it).
pub fn seed_with_delivery(steps: &[(&str, Side)]) -> Fixture {
    let mut fixture = seed();
    fixture.delivery = steps
        .iter()
        .map(|(change, to)| Delivery {
            change: (*change).to_owned(),
            to: *to,
        })
        .collect();
    splitshift_core::validate(&fixture).expect("valid delivery");
    fixture
}

/// The seed fixture as a JSON value, for building invalid variants (its keys come out sorted).
pub fn seed_value() -> Value {
    serde_json::from_str(splitshift_core::SEED_FIXTURE).expect("the seed fixture is JSON")
}

/// Parses a fixture given as a JSON value.
pub fn parse(value: &Value) -> Result<Fixture, CoreError> {
    splitshift_core::parse_fixture(&value.to_string())
}

/// Asserts that a result is an error with the given code whose message contains `needle`.
#[track_caller]
pub fn assert_error<T: std::fmt::Debug>(
    result: Result<T, CoreError>,
    code: ErrorCode,
    needle: &str,
) {
    match result {
        Err(e) => {
            assert_eq!(e.code, code, "unexpected error: {e}");
            assert!(
                e.message.contains(needle),
                "message {:?} should contain {needle:?}",
                e.message
            );
        }
        Ok(value) => panic!("expected {code} error, got {value:?}"),
    }
}

/// Runs a raw request through the protocol and parses the JSON body.
pub fn protocol(request: &str) -> (i32, Value) {
    let response = splitshift_core::run(request.as_bytes());
    let body: Value = serde_json::from_str(&response.body).expect("the response is JSON");
    (response.exit_code, body)
}

pub fn replay_request(fixture: &str, resolution: &str) -> String {
    format!(r#"{{"command":"replay","fixture":{fixture},"resolution":{resolution}}}"#)
}
