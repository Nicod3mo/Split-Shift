//! Split Shift core: replays an automerge sync conflict from an editable JSON fixture.
//!
//! Both devices start from one common work order (a base change by a fixed actor), fork it
//! before going offline, commit one change per offline edit, and receive each other's captured
//! changes in the order the fixture gives, with `apply_changes` reporting whether each change
//! was applied, queued (missing dependencies) or a duplicate. Every step yields a [`Frame`];
//! concurrent values are read with `get_all`. An optional resolution writes the chosen device's
//! values in one new change `R1` that both devices receive. The run exports as a
//! `splitshift.replay.v1` document that [`load_replay`] re-runs and verifies.
//!
//! Fixed actors and timestamps make every change hash, frame and export deterministic.

pub mod engine;
pub mod error;
pub mod export;
pub mod fixture;
pub mod model;
pub mod protocol;
pub mod scalar;
pub mod selftest;
pub mod time;

pub use automerge;

pub use engine::{CapturedChange, Origin, Replay, WORK_ORDER_KEY, replay, work_order_id};
pub use error::{CoreError, ErrorCode};
pub use export::{ChangeRecord, ReplayExport, ResolutionRecord, load_replay};
pub use fixture::{Delivery, Device, Devices, Edit, Fixture, Side, parse_fixture, validate};
pub use model::{
    Conflict, ConflictValue, Connection, Entry, Event, FinalState, Frame, FrameKind, Outcome,
    ReplicaPair, ReplicaView, ValueView,
};
pub use protocol::{Response, run};
pub use scalar::{OrderedScalars, Scalar};
pub use selftest::{Check, selftest};

/// Crate version, printed by `splitshift-core --version`.
pub const VERSION: &str = env!("CARGO_PKG_VERSION");

/// Schema name of the editable input.
pub const FIXTURE_SCHEMA: &str = "splitshift.fixture.v1";
/// Schema name of the replay export.
pub const REPLAY_SCHEMA: &str = "splitshift.replay.v1";

/// Actor of the base change that holds the common work order.
pub const BASE_ACTOR: &str = "d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0";
/// Actor of the resolution change.
pub const RESOLVER_ACTOR: &str = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3";
/// Label of the base change.
pub const BASE_LABEL: &str = "base";
/// Label of the resolution change.
pub const RESOLUTION_LABEL: &str = "R1";

/// Largest accepted stdin request.
pub const MAX_INPUT_BYTES: usize = 1024 * 1024;
/// Largest accepted fixture or replay document.
pub const MAX_DOCUMENT_BYTES: usize = 256 * 1024;

// The fixtures are embedded from byte-identical copies under `core/fixtures/` so the crate
// builds on its own (for example in a Docker stage that copies only `core/`). The test
// `tests/fixtures.rs` fails if they drift from the canonical files in `fixtures/`.

/// `fixtures/reconnect.json`: the seed scenario.
pub const SEED_FIXTURE: &str = include_str!("../fixtures/reconnect.json");
/// `fixtures/reverse.json`: the seed with delivery reversed.
pub const REVERSE_FIXTURE: &str = include_str!("../fixtures/reverse.json");
/// `fixtures/duplicate.json`: the seed with A2 delivered to B twice.
pub const DUPLICATE_FIXTURE: &str = include_str!("../fixtures/duplicate.json");
