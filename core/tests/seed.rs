//! Proofs on the seed scenario, read straight from the replica documents with automerge's API.

mod common;

use common::*;
use splitshift_core::automerge::ReadDoc;
use splitshift_core::time::parse_rfc3339_utc;
use splitshift_core::{BASE_ACTOR, Outcome, RESOLVER_ACTOR, Scalar, Side};

#[test]
fn both_independent_edits_survive_on_both_replicas() {
    let replayed = run(&seed(), None);
    for side in Side::BOTH {
        assert_eq!(
            get_all(&replayed, side, "filter_code"),
            pairs(&[(s("F7"), "A")]),
            "filter_code on {side}"
        );
        assert_eq!(
            get_all(&replayed, side, "replacement_count"),
            pairs(&[(Scalar::Int(2), "B")]),
            "replacement_count on {side}"
        );
    }
}

#[test]
fn both_concurrent_status_values_are_visible_via_get_all_on_both_replicas() {
    let replayed = run(&seed(), None);
    for side in Side::BOTH {
        assert_eq!(
            get_all(&replayed, side, "status"),
            pairs(&[(s("complete"), "A"), (s("needs_parts"), "B")]),
            "status on {side}"
        );
    }
    let status = replayed
        .final_state
        .replicas
        .a
        .work_order
        .iter()
        .find(|e| e.key == "status")
        .expect("status entry");
    assert_eq!(status.values.len(), 2);
    // Equal op counters (10): automerge's default value is the op with the greater actor (B).
    assert_eq!(status.value, s("needs_parts"));
    assert_eq!(status.values[0].op, format!("10@{}", "a1".repeat(16)));
    assert_eq!(status.values[1].op, format!("10@{}", "b2".repeat(16)));

    assert_eq!(replayed.final_state.conflicts.len(), 1);
    let conflict = &replayed.final_state.conflicts[0];
    assert_eq!(conflict.key, "status");
    let values: Vec<(Scalar, &str)> = conflict
        .values
        .iter()
        .map(|v| (v.value.clone(), v.device.as_str()))
        .collect();
    assert_eq!(values, vec![(s("complete"), "A"), (s("needs_parts"), "B")]);
}

#[test]
fn untouched_fields_keep_the_base_values() {
    let replayed = run(&seed(), None);
    for side in Side::BOTH {
        assert_eq!(
            get_all(&replayed, side, "id"),
            pairs(&[(s("WO-48213"), "base")])
        );
        assert_eq!(
            get_all(&replayed, side, "customer"),
            pairs(&[(s("[redacted] clinic, site 4"), "base")])
        );
        assert_eq!(
            get_all(&replayed, side, "technician"),
            pairs(&[(s("[redacted]"), "base")])
        );
    }
}

#[test]
fn without_resolution_the_replicas_converge_but_keep_the_conflict() {
    let replayed = run(&seed(), None);
    let a2 = hash_of(&replayed, "A2");
    let b2 = hash_of(&replayed, "B2");
    let mut expected = vec![a2, b2];
    expected.sort();
    assert_eq!(heads(&replayed.replica_a), expected);
    assert_eq!(heads(&replayed.replica_b), expected);
    assert!(replayed.final_state.converged);
    assert_eq!(replayed.final_state.conflicts.len(), 1);
}

#[test]
fn resolving_with_b_creates_a_new_change_that_both_devices_receive() {
    let replayed = run(&seed(), Some(Side::B));
    let r1 = replayed.change("R1").expect("R1 was captured");
    assert_eq!(r1.actor_hex(), RESOLVER_ACTOR);
    assert_eq!(r1.seq(), 1);
    assert_eq!(r1.change.message(), Some("R1"));
    // The resolver saw both concurrent heads, so R1 depends on both.
    let mut deps = vec![hash_of(&replayed, "A2"), hash_of(&replayed, "B2")];
    deps.sort();
    assert_eq!(r1.deps(), deps.as_slice());
    // R1 is new: it is none of the device edits.
    assert!(
        replayed
            .changes
            .iter()
            .filter(|c| c.label != "R1")
            .all(|c| c.hash() != r1.hash())
    );
    for side in Side::BOTH {
        let events = delivery_events(&replayed, "R1", side);
        assert_eq!(events.len(), 1, "R1 is delivered once to {side}");
        assert_eq!(events[0].outcome, Outcome::Applied);
        assert!(
            replayed
                .replica(side)
                .get_change_by_hash(&r1.hash())
                .is_some(),
            "replica {side} contains R1"
        );
        assert_eq!(heads(replayed.replica(side)), vec![r1.hash()]);
    }
}

#[test]
fn resolving_with_b_converges_both_replicas_on_needs_parts_without_conflict() {
    let replayed = run(&seed(), Some(Side::B));
    for side in Side::BOTH {
        assert_eq!(
            get_all(&replayed, side, "status"),
            pairs(&[(s("needs_parts"), "B")]),
            "status on {side}"
        );
        assert_eq!(
            get_all(&replayed, side, "filter_code"),
            pairs(&[(s("F7"), "A")])
        );
        assert_eq!(
            get_all(&replayed, side, "replacement_count"),
            pairs(&[(Scalar::Int(2), "B")])
        );
    }
    assert_eq!(heads(&replayed.replica_a), heads(&replayed.replica_b));
    let final_state = &replayed.final_state;
    assert!(final_state.converged);
    assert!(final_state.conflicts.is_empty());
    let work_order = final_state
        .work_order
        .as_ref()
        .expect("a shared work order");
    assert_eq!(work_order.get("status"), Some(&s("needs_parts")));
    assert_eq!(work_order.get("filter_code"), Some(&s("F7")));
    assert_eq!(work_order.get("replacement_count"), Some(&Scalar::Int(2)));
    let resolution = replayed
        .export
        .resolution
        .as_ref()
        .expect("a resolution record");
    assert_eq!(resolution.choose, Side::B);
    assert_eq!(resolution.keys, vec!["status".to_owned()]);
    assert_eq!(resolution.change, "R1");
}

#[test]
fn resolving_with_a_converges_both_replicas_on_complete() {
    let replayed = run(&seed(), Some(Side::A));
    for side in Side::BOTH {
        assert_eq!(
            get_all(&replayed, side, "status"),
            pairs(&[(s("complete"), "resolver")]),
            "status on {side}"
        );
    }
    assert!(replayed.final_state.converged);
    assert!(replayed.final_state.conflicts.is_empty());
}

#[test]
fn each_edit_is_one_captured_change_with_its_timestamp_and_id() {
    let fixture = seed();
    let replayed = run(&fixture, None);
    let labels: Vec<&str> = replayed.changes.iter().map(|c| c.label.as_str()).collect();
    assert_eq!(labels, ["base", "A1", "A2", "B1", "B2"]);

    let base = &replayed.changes[0];
    assert_eq!(base.actor_hex(), BASE_ACTOR);
    assert!(base.deps().is_empty());
    assert_eq!(base.change.message(), Some("base"));
    let earliest = parse_rfc3339_utc("2026-11-28T14:02:11Z").expect("valid timestamp");
    assert_eq!(base.change.timestamp(), earliest - 60);

    for (i, edit) in fixture.edits.iter().enumerate() {
        let captured = &replayed.changes[i + 1];
        assert_eq!(captured.label, edit.id);
        assert_eq!(captured.change.message(), Some(edit.id.as_str()));
        assert_eq!(
            captured.change.timestamp(),
            parse_rfc3339_utc(&edit.at).expect("valid timestamp")
        );
        assert_eq!(captured.actor_hex(), fixture.device(edit.device).actor);
        assert_eq!(captured.change.len(), edit.set.len(), "one op per key set");
    }
    // Each device's second edit depends on its first, which depends on the base change.
    assert_eq!(replayed.changes[2].deps(), [replayed.changes[1].hash()]);
    assert_eq!(replayed.changes[1].deps(), [base.hash()]);
    assert_eq!(replayed.changes[4].deps(), [replayed.changes[3].hash()]);
    assert_eq!(replayed.changes[2].seq(), 2);

    let with_resolution = run(&fixture, Some(Side::B));
    let latest = parse_rfc3339_utc("2026-11-28T14:05:40Z").expect("valid timestamp");
    let r1 = with_resolution.change("R1").expect("R1");
    assert_eq!(r1.change.timestamp(), latest + 60);
}

#[test]
fn replicas_hold_exactly_the_captured_changes() {
    let replayed = run(&seed(), Some(Side::B));
    let mut captured: Vec<_> = replayed.changes.iter().map(|c| c.hash()).collect();
    captured.sort();
    for side in Side::BOTH {
        let mut doc = replayed.replica(side).clone();
        let mut held: Vec<_> = doc.get_changes(&[]).iter().map(|c| c.hash()).collect();
        held.sort();
        assert_eq!(held, captured, "changes on {side}");
        assert!(doc.get_missing_deps(&[]).is_empty());
    }
}

#[test]
fn change_hashes_are_identical_on_every_platform() {
    // Fixed actors and timestamps make the hashes reproducible. These values were produced by
    // the wasm32-wasip1 build; the native build must produce the same.
    let replayed = run(&seed(), Some(Side::B));
    let hashes: Vec<(String, String)> = replayed
        .changes
        .iter()
        .map(|c| (c.label.clone(), c.hash().to_string()))
        .collect();
    let expected = [
        (
            "base",
            "efc93e0c50c353c272e0881891599b08bb8f2d9e97760d847945a06b28689e88",
        ),
        (
            "A1",
            "28883264ac1d65597c51bf8a7aa721df788be0b437ae8fb375839e62dff40c18",
        ),
        (
            "A2",
            "77dc3bc2e474710de8ca6c69969ffe34de67e13ac30b77a0727cd34543762848",
        ),
        (
            "B1",
            "96aa01c6cb4a8f43bfd1a00a6cad0747bd5aa88546ce65f3c14c709f13e88af1",
        ),
        (
            "B2",
            "2aa7e8629c61107beb384e498490026a023819176aabb541048babeb96f4877a",
        ),
        (
            "R1",
            "cd95b841c9ff18ad6fa87ae365cac349aa75f84a61cc5d454e744c7004c06480",
        ),
    ];
    let expected: Vec<(String, String)> = expected
        .iter()
        .map(|(l, h)| ((*l).to_owned(), (*h).to_owned()))
        .collect();
    assert_eq!(hashes, expected);
}
