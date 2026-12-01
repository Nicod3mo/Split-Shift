//! Output types: frames, replica views and the final state.

use serde::Serialize;

use crate::fixture::Side;
use crate::scalar::{OrderedScalars, Scalar};

/// What a frame shows.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum FrameKind {
    Base,
    Fork,
    Edit,
    Deliver,
    Resolve,
    Summary,
}

/// Link state between the two devices at a frame.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Connection {
    Connected,
    Offline,
    Syncing,
    Converged,
}

/// Result of authoring or delivering a change.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Outcome {
    /// The change, and any queued changes waiting for it, became visible.
    Applied,
    /// Dependencies are missing; automerge holds the change in its queue.
    Queued,
    /// The replica already had (or already queued) the change; applying it was a no-op.
    Duplicate,
    /// The change was created at this step.
    Authored,
}

/// The change a frame is about.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct Event {
    /// Change label: `base`, an edit id or `R1`.
    pub change: String,
    /// Who authored the change: `base`, `A`, `B` or `resolver`.
    pub device: String,
    /// Delivery target, `null` when the change was authored at this step.
    pub to: Option<Side>,
    pub outcome: Outcome,
    /// Labels of the dependencies the target is missing (queued or still-queued duplicate).
    pub missing: Vec<String>,
    /// Labels of queued changes that became visible because of this delivery.
    pub released: Vec<String>,
}

/// One concurrent value of a key, as returned by `get_all`.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct ValueView {
    pub value: Scalar,
    /// Device whose actor wrote the op: `A`, `B`, `base` or `resolver`.
    pub device: String,
    /// The op id, `<counter>@<actor hex>`.
    pub op: String,
}

/// A work order key in one replica.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct Entry {
    pub key: String,
    /// automerge's default (winning) value.
    pub value: Scalar,
    /// Every value `get_all` returned (more than one means a conflict).
    pub values: Vec<ValueView>,
}

/// One device's document at a frame.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct ReplicaView {
    pub label: String,
    /// Sorted change hashes (hex) of the document heads.
    pub heads: Vec<String>,
    /// Labels of the changes applied, in capture order.
    pub changes: Vec<String>,
    /// Labels of delivered changes automerge still holds because dependencies are missing.
    pub queued: Vec<String>,
    /// Keys in stable order: `id` first, then the fixture's key order.
    pub work_order: Vec<Entry>,
}

/// Both replicas, keyed `A` and `B`.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct ReplicaPair {
    #[serde(rename = "A")]
    pub a: ReplicaView,
    #[serde(rename = "B")]
    pub b: ReplicaView,
}

impl ReplicaPair {
    pub fn get(&self, side: Side) -> &ReplicaView {
        match side {
            Side::A => &self.a,
            Side::B => &self.b,
        }
    }
}

/// A concurrent value in a conflict summary.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct ConflictValue {
    pub value: Scalar,
    pub device: String,
}

/// A key with more than one concurrent value (union over both replicas).
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct Conflict {
    pub key: String,
    pub values: Vec<ConflictValue>,
}

/// One replay step.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct Frame {
    pub index: usize,
    pub kind: FrameKind,
    pub title: String,
    pub detail: String,
    pub connection: Connection,
    pub event: Option<Event>,
    pub replicas: ReplicaPair,
    pub conflicts: Vec<Conflict>,
    /// Both replicas have equal heads and nothing queued.
    pub converged: bool,
}

/// The state after the last step.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct FinalState {
    pub converged: bool,
    /// Shared heads when converged, otherwise `null` (see `replicas`).
    pub heads: Option<Vec<String>>,
    /// Shared winning values when converged, otherwise `null` (see `replicas`).
    pub work_order: Option<OrderedScalars>,
    pub conflicts: Vec<Conflict>,
    pub replicas: ReplicaPair,
}
