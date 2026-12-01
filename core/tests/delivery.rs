//! Delivery order, duplicates, queued changes and convergence.

mod common;

use common::*;
use splitshift_core::{Connection, FrameKind, Outcome, Side};

#[test]
fn reverse_delivery_ends_in_the_same_final_state() {
    for choose in [None, Some(Side::B), Some(Side::A)] {
        let forward = run(&seed(), choose);
        let reversed = run(&reverse(), choose);
        assert_eq!(
            forward.final_state, reversed.final_state,
            "resolution {choose:?}"
        );
        assert_eq!(heads(&forward.replica_a), heads(&reversed.replica_a));
        assert_eq!(heads(&forward.replica_b), heads(&reversed.replica_b));
    }
}

#[test]
fn duplicate_delivery_ends_in_the_same_final_state() {
    for choose in [None, Some(Side::B), Some(Side::A)] {
        let forward = run(&seed(), choose);
        let duplicated = run(&duplicate(), choose);
        assert_eq!(
            forward.final_state, duplicated.final_state,
            "resolution {choose:?}"
        );
    }
}

#[test]
fn resolved_final_state_is_needs_parts_for_every_delivery_order() {
    for fixture in [seed(), reverse(), duplicate()] {
        let replayed = run(&fixture, Some(Side::B));
        let final_state = &replayed.final_state;
        assert!(final_state.converged);
        assert!(final_state.conflicts.is_empty());
        let work_order = final_state.work_order.as_ref().expect("shared work order");
        assert_eq!(work_order.get("status"), Some(&s("needs_parts")));
        assert_eq!(work_order.get("filter_code"), Some(&s("F7")));
        assert_eq!(
            work_order.get("replacement_count"),
            Some(&splitshift_core::Scalar::Int(2))
        );
    }
}

#[test]
fn a2_reaching_b_before_a1_is_queued_until_a1_arrives() {
    let replayed = run(&reverse(), None);
    let a2 = delivery_events(&replayed, "A2", Side::B);
    assert_eq!(a2.len(), 1);
    assert_eq!(a2[0].outcome, Outcome::Queued);
    assert_eq!(a2[0].missing, ["A1"]);

    let queued_frame = replayed
        .frames
        .iter()
        .filter(|f| f.kind == FrameKind::Deliver)
        .find(|f| f.event.as_ref().is_some_and(|e| e.change == "A2"))
        .expect("A2 delivery frame");
    assert_eq!(queued_frame.replicas.b.queued, ["A2"]);
    assert!(!queued_frame.replicas.b.changes.contains(&"A2".to_owned()));
    assert_eq!(queued_frame.connection, Connection::Syncing);
    assert!(
        queued_frame
            .detail
            .contains("B queued A2: it depends on A1, which B has not received yet")
    );

    let a1 = delivery_events(&replayed, "A1", Side::B);
    assert_eq!(a1.len(), 1);
    assert_eq!(a1[0].outcome, Outcome::Applied);
    assert_eq!(a1[0].released, ["A2"]);
    let last_delivery = replayed
        .frames
        .iter()
        .rfind(|f| f.kind == FrameKind::Deliver)
        .expect("a delivery frame");
    assert!(last_delivery.replicas.b.queued.is_empty());
    assert_eq!(
        last_delivery.replicas.b.changes,
        ["base", "A1", "A2", "B1", "B2"]
    );
}

#[test]
fn b2_reaching_a_before_b1_is_queued_until_b1_arrives() {
    let replayed = run(&reverse(), None);
    let b2 = delivery_events(&replayed, "B2", Side::A);
    assert_eq!(b2[0].outcome, Outcome::Queued);
    assert_eq!(b2[0].missing, ["B1"]);
    let b1 = delivery_events(&replayed, "B1", Side::A);
    assert_eq!(b1[0].outcome, Outcome::Applied);
    assert_eq!(b1[0].released, ["B2"]);
}

#[test]
fn delivering_a_change_twice_is_reported_as_a_noop_duplicate() {
    let replayed = run(&duplicate(), None);
    let events = delivery_events(&replayed, "A2", Side::B);
    let outcomes: Vec<Outcome> = events.iter().map(|e| e.outcome).collect();
    assert_eq!(outcomes, [Outcome::Applied, Outcome::Duplicate]);
    assert!(events[1].missing.is_empty());

    let second = replayed
        .frames
        .iter()
        .filter(|f| f.kind == FrameKind::Deliver)
        .filter(|f| f.event.as_ref().is_some_and(|e| e.change == "A2"))
        .nth(1)
        .expect("second A2 delivery");
    let before = &replayed.frames[second.index - 1];
    assert_eq!(second.replicas.b.heads, before.replicas.b.heads);
    assert_eq!(second.replicas.b.work_order, before.replicas.b.work_order);
    assert_eq!(second.replicas.b.changes, before.replicas.b.changes);
    assert!(second.detail.contains("B already has A2"));
}

#[test]
fn delivering_a_queued_change_twice_keeps_it_queued() {
    let fixture = seed_with_delivery(&[
        ("A2", Side::B),
        ("A2", Side::B),
        ("A1", Side::B),
        ("B1", Side::A),
        ("B2", Side::A),
    ]);
    let replayed = run(&fixture, None);
    let events = delivery_events(&replayed, "A2", Side::B);
    assert_eq!(events[0].outcome, Outcome::Queued);
    assert_eq!(events[1].outcome, Outcome::Duplicate);
    assert_eq!(events[1].missing, ["A1"]);
    let a1 = delivery_events(&replayed, "A1", Side::B);
    assert_eq!(a1[0].released, ["A2"]);
    assert_eq!(replayed.final_state, run(&seed(), None).final_state);
}

#[test]
fn an_undelivered_change_leaves_the_replicas_apart() {
    let fixture = seed_with_delivery(&[("A1", Side::B), ("A2", Side::B), ("B1", Side::A)]);
    let replayed = run(&fixture, None);
    let final_state = &replayed.final_state;
    assert!(!final_state.converged);
    assert_eq!(final_state.heads, None);
    assert_eq!(final_state.work_order, None);
    // A never saw B2, so A shows one status value; B shows both. The union lists the conflict.
    assert_eq!(
        get_all(&replayed, Side::A, "status"),
        pairs(&[(s("complete"), "A")])
    );
    assert_eq!(get_all(&replayed, Side::B, "status").len(), 2);
    assert_eq!(final_state.conflicts.len(), 1);
    let summary = replayed.frames.last().expect("frames");
    assert_eq!(summary.kind, FrameKind::Summary);
    assert_eq!(summary.connection, Connection::Syncing);
    assert!(summary.title.contains("not converged"));
}

#[test]
fn a_resolution_the_device_cannot_apply_yet_is_queued() {
    // A never receives B2, but R1 depends on B2: A must hold R1 until B2 arrives.
    let fixture = seed_with_delivery(&[("A1", Side::B), ("A2", Side::B), ("B1", Side::A)]);
    let replayed = run(&fixture, Some(Side::B));
    let to_a = delivery_events(&replayed, "R1", Side::A);
    assert_eq!(to_a[0].outcome, Outcome::Queued);
    assert_eq!(to_a[0].missing, ["B2"]);
    let to_b = delivery_events(&replayed, "R1", Side::B);
    assert_eq!(to_b[0].outcome, Outcome::Applied);
    assert!(!replayed.final_state.converged);
    assert_eq!(replayed.final_state.replicas.a.queued, ["R1"]);
    assert_eq!(
        get_all(&replayed, Side::B, "status"),
        pairs(&[(s("needs_parts"), "B")])
    );
}

#[test]
fn connection_states_follow_the_replay() {
    let replayed = run(&seed(), Some(Side::B));
    let states: Vec<Connection> = replayed.frames.iter().map(|f| f.connection).collect();
    use Connection::{Connected, Converged, Offline, Syncing};
    assert_eq!(
        states,
        [
            Connected, Offline, Offline, Offline, Offline, Offline, Syncing, Syncing, Syncing,
            Converged, Converged, Syncing, Converged, Converged
        ]
    );
}
