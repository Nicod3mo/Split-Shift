//! Frame order, shape and content.

mod common;

use common::*;
use serde_json::{Value, json};
use splitshift_core::{FrameKind, Outcome, Side};

fn keys(value: &Value) -> Vec<String> {
    let mut keys: Vec<String> = value
        .as_object()
        .unwrap_or_else(|| panic!("expected an object, got {value}"))
        .keys()
        .cloned()
        .collect();
    keys.sort();
    keys
}

fn sorted(names: &[&str]) -> Vec<String> {
    let mut names: Vec<String> = names.iter().map(|n| (*n).to_owned()).collect();
    names.sort();
    names
}

#[test]
fn one_frame_per_step_in_order() {
    use FrameKind::{Base, Deliver, Edit, Fork, Resolve, Summary};
    let plain = run(&seed(), None);
    let kinds: Vec<FrameKind> = plain.frames.iter().map(|f| f.kind).collect();
    assert_eq!(
        kinds,
        [
            Base, Fork, Edit, Edit, Edit, Edit, Deliver, Deliver, Deliver, Deliver, Summary
        ]
    );
    let resolved = run(&seed(), Some(Side::B));
    let kinds: Vec<FrameKind> = resolved.frames.iter().map(|f| f.kind).collect();
    assert_eq!(
        kinds,
        [
            Base, Fork, Edit, Edit, Edit, Edit, Deliver, Deliver, Deliver, Deliver, Resolve,
            Deliver, Deliver, Summary
        ]
    );
    for replayed in [&plain, &resolved] {
        for (i, frame) in replayed.frames.iter().enumerate() {
            assert_eq!(frame.index, i);
            assert!(!frame.title.is_empty() && !frame.detail.is_empty());
        }
    }
    // The duplicate fixture has one more delivery step.
    assert_eq!(run(&duplicate(), None).frames.len(), 12);
}

#[test]
fn events_describe_who_authored_and_what_was_delivered() {
    let replayed = run(&seed(), Some(Side::B));
    let frames = &replayed.frames;
    let base = frames[0].event.as_ref().expect("base event");
    assert_eq!(
        (base.change.as_str(), base.device.as_str()),
        ("base", "base")
    );
    assert_eq!(base.outcome, Outcome::Authored);
    assert!(frames[1].event.is_none(), "the fork has no change");
    for (frame, (id, device)) in
        frames[2..6]
            .iter()
            .zip([("A1", "A"), ("A2", "A"), ("B1", "B"), ("B2", "B")])
    {
        let event = frame.event.as_ref().expect("edit event");
        assert_eq!((event.change.as_str(), event.device.as_str()), (id, device));
        assert_eq!(event.to, None);
        assert_eq!(event.outcome, Outcome::Authored);
    }
    let deliveries: Vec<(String, Option<Side>)> = frames[6..10]
        .iter()
        .map(|f| {
            let e = f.event.as_ref().expect("delivery event");
            (e.change.clone(), e.to)
        })
        .collect();
    assert_eq!(
        deliveries,
        [
            ("A1".to_owned(), Some(Side::B)),
            ("A2".to_owned(), Some(Side::B)),
            ("B1".to_owned(), Some(Side::A)),
            ("B2".to_owned(), Some(Side::A)),
        ]
    );
    let resolve = frames[10].event.as_ref().expect("resolve event");
    assert_eq!(
        (resolve.change.as_str(), resolve.device.as_str()),
        ("R1", "resolver")
    );
    assert_eq!(resolve.outcome, Outcome::Authored);
    for (frame, to) in frames[11..13].iter().zip([Side::A, Side::B]) {
        let event = frame.event.as_ref().expect("R1 delivery");
        assert_eq!(event.change, "R1");
        assert_eq!(event.to, Some(to));
        assert_eq!(event.outcome, Outcome::Applied);
    }
    assert!(frames[13].event.is_none(), "the summary has no change");
}

#[test]
fn frames_serialise_with_the_documented_fields() {
    let replayed = run(&seed(), Some(Side::B));
    let value = serde_json::to_value(&replayed.frames).expect("serialises");
    let frames = value.as_array().expect("array");
    for frame in frames {
        assert_eq!(
            keys(frame),
            sorted(&[
                "index",
                "kind",
                "title",
                "detail",
                "connection",
                "event",
                "replicas",
                "conflicts",
                "converged"
            ])
        );
        assert_eq!(keys(&frame["replicas"]), sorted(&["A", "B"]));
        for side in ["A", "B"] {
            let replica = &frame["replicas"][side];
            assert_eq!(
                keys(replica),
                sorted(&["label", "heads", "changes", "queued", "work_order"])
            );
            for entry in replica["work_order"].as_array().expect("entries") {
                assert_eq!(keys(entry), sorted(&["key", "value", "values"]));
                for v in entry["values"].as_array().expect("values") {
                    assert_eq!(keys(v), sorted(&["value", "device", "op"]));
                }
            }
        }
        if !frame["event"].is_null() {
            assert_eq!(
                keys(&frame["event"]),
                sorted(&["change", "device", "to", "outcome", "missing", "released"])
            );
        }
        for conflict in frame["conflicts"].as_array().expect("conflicts") {
            assert_eq!(keys(conflict), sorted(&["key", "values"]));
            for v in conflict["values"].as_array().expect("values") {
                assert_eq!(keys(v), sorted(&["value", "device"]));
            }
        }
    }
    assert_eq!(frames[0]["kind"], "base");
    assert_eq!(frames[0]["connection"], "connected");
    assert_eq!(frames[1]["connection"], "offline");
    assert_eq!(frames[2]["event"]["to"], Value::Null);
    assert_eq!(frames[7]["event"]["outcome"], "applied");
    assert_eq!(frames[0]["replicas"]["A"]["label"], "Technician tablet");
    assert_eq!(frames[0]["replicas"]["B"]["label"], "Dispatch console");
}

#[test]
fn the_contract_example_frame_reads_as_documented() {
    let replayed = run(&seed(), None);
    let frame = &replayed.frames[7];
    assert_eq!(frame.title, "Deliver A2 (status = complete) to B");
    assert_eq!(
        frame.detail,
        "B applied A2. status now has 2 concurrent values: complete (A), needs_parts (B)."
    );
    let value = serde_json::to_value(frame).expect("serialises");
    assert_eq!(
        value["event"],
        json!({ "change": "A2", "device": "A", "to": "B", "outcome": "applied", "missing": [], "released": [] })
    );
    assert_eq!(
        value["replicas"]["B"]["changes"],
        json!(["base", "A1", "A2", "B1", "B2"])
    );
    assert_eq!(
        value["replicas"]["A"]["changes"],
        json!(["base", "A1", "A2"])
    );
    // Only B has seen both values at this step; the frame lists the union over both replicas.
    assert_eq!(
        value["conflicts"],
        json!([{ "key": "status", "values": [
            { "value": "complete", "device": "A" },
            { "value": "needs_parts", "device": "B" }
        ] }])
    );
    assert_eq!(value["converged"], false);
    assert_eq!(value["connection"], "syncing");
}

#[test]
fn work_order_entries_keep_id_first_then_fixture_order() {
    let replayed = run(&seed(), None);
    let order: Vec<&str> = replayed.frames[0]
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
            "customer",
            "asset",
            "status",
            "filter_code",
            "replacement_count",
            "technician"
        ]
    );

    // `id` moves first even when the fixture lists it later; the rest keep the fixture order.
    let mut fixture = seed_value();
    fixture["work_order"] = json!({
        "status": "dispatched",
        "id": "WO-1",
        "filter_code": "F3",
        "replacement_count": 0
    });
    let shuffled = run(&parse_text_keeping_order(&fixture), None);
    let order: Vec<&str> = shuffled.frames[0]
        .replicas
        .b
        .work_order
        .iter()
        .map(|e| e.key.as_str())
        .collect();
    assert_eq!(order, ["id", "status", "filter_code", "replacement_count"]);
    let flat: Vec<&str> = shuffled
        .final_state
        .work_order
        .as_ref()
        .expect("converged")
        .keys()
        .collect();
    assert_eq!(flat, ["id", "status", "filter_code", "replacement_count"]);
}

/// serde_json's `Value` sorts object keys; build the text by hand so the order is kept.
fn parse_text_keeping_order(fixture: &Value) -> splitshift_core::Fixture {
    let text = fixture.to_string().replace(
        r#""work_order":{"filter_code":"F3","id":"WO-1","replacement_count":0,"status":"dispatched"}"#,
        r#""work_order":{"status":"dispatched","id":"WO-1","filter_code":"F3","replacement_count":0}"#,
    );
    assert!(
        text.contains(r#"{"status":"dispatched","id":"WO-1""#),
        "{text}"
    );
    splitshift_core::parse_fixture(&text).expect("valid fixture")
}

#[test]
fn values_carry_their_op_ids_and_devices() {
    let replayed = run(&seed(), None);
    let a = "a1".repeat(16);
    let b = "b2".repeat(16);
    let base = splitshift_core::BASE_ACTOR;
    let entry = |key: &str| {
        replayed
            .final_state
            .replicas
            .b
            .work_order
            .iter()
            .find(|e| e.key == key)
            .expect("entry")
            .clone()
    };
    // The base change holds the map (op 1) and the seven fields (ops 2..8).
    assert_eq!(entry("id").values[0].op, format!("2@{base}"));
    assert_eq!(entry("technician").values[0].op, format!("8@{base}"));
    assert_eq!(entry("filter_code").values[0].op, format!("9@{a}"));
    assert_eq!(entry("replacement_count").values[0].op, format!("9@{b}"));
    let status = entry("status");
    let ops: Vec<(&str, &str)> = status
        .values
        .iter()
        .map(|v| (v.op.as_str(), v.device.as_str()))
        .collect();
    assert_eq!(
        ops,
        [
            (format!("10@{a}").as_str(), "A"),
            (format!("10@{b}").as_str(), "B")
        ]
    );
}

#[test]
fn heads_are_sorted_hex_hashes() {
    let replayed = run(&seed(), None);
    for frame in &replayed.frames {
        for side in Side::BOTH {
            let heads = &frame.replicas.get(side).heads;
            assert!(!heads.is_empty());
            assert!(heads.windows(2).all(|w| w[0] < w[1]), "sorted: {heads:?}");
            assert!(
                heads
                    .iter()
                    .all(|h| h.len() == 64 && h.bytes().all(|c| c.is_ascii_hexdigit()))
            );
        }
    }
}

#[test]
fn the_final_state_is_the_last_frame() {
    for choose in [None, Some(Side::B)] {
        let replayed = run(&seed(), choose);
        let last = replayed.frames.last().expect("frames");
        assert_eq!(last.kind, FrameKind::Summary);
        assert_eq!(replayed.final_state.replicas, last.replicas);
        assert_eq!(replayed.final_state.conflicts, last.conflicts);
        assert_eq!(replayed.final_state.converged, last.converged);
        assert_eq!(
            replayed.final_state.heads.as_ref(),
            Some(&last.replicas.a.heads)
        );
        assert_eq!(replayed.export.final_state, replayed.final_state);
    }
}

#[test]
fn the_summary_says_what_survived() {
    let plain = run(&seed(), None);
    let summary = &plain.frames.last().expect("frames").detail;
    assert!(summary.contains("A and B converged"), "{summary}");
    assert!(summary.contains("filter_code = F7 (A1)"), "{summary}");
    assert!(summary.contains("replacement_count = 2 (B1)"), "{summary}");
    assert!(
        summary.contains(
            "status has 2 concurrent values on both replicas: complete (A2), needs_parts (B2)"
        ),
        "{summary}"
    );

    let resolved = run(&seed(), Some(Side::B));
    let summary = &resolved.frames.last().expect("frames").detail;
    assert!(summary.contains("status = needs_parts (B2)"), "{summary}");
    assert!(
        summary.contains("Superseded: status = complete (A2)"),
        "{summary}"
    );
    assert!(
        summary.contains("Resolution R1 chose B for status"),
        "{summary}"
    );
    let deliver_a = &resolved.frames[11].detail;
    assert!(
        deliver_a.contains("A applied R1. status = needs_parts, no conflict left."),
        "{deliver_a}"
    );
}

#[test]
fn output_is_deterministic() {
    let first = splitshift_core::protocol::replay_body(&run(&reverse(), Some(Side::B)))
        .expect("serialises");
    let second = splitshift_core::protocol::replay_body(&run(&reverse(), Some(Side::B)))
        .expect("serialises");
    assert_eq!(first, second);
}
