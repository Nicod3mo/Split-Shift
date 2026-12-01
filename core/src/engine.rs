//! The replay engine: base document, fork, offline edits, delivery, conflicts, resolution.

use std::collections::BTreeSet;

use automerge::transaction::{CommitOptions, Transactable};
use automerge::{ActorId, AutoCommit, Change, ChangeHash, ObjId, ObjType, ROOT, ReadDoc, Value};

use crate::error::CoreError;
use crate::export::{ChangeRecord, ReplayExport, ResolutionRecord};
use crate::fixture::{Fixture, Side, validate};
use crate::model::{
    Conflict, ConflictValue, Connection, Entry, Event, FinalState, Frame, FrameKind, Outcome,
    ReplicaPair, ReplicaView, ValueView,
};
use crate::scalar::{OrderedScalars, Scalar};
use crate::{BASE_ACTOR, BASE_LABEL, REPLAY_SCHEMA, RESOLUTION_LABEL, RESOLVER_ACTOR};

/// Root key of the map that holds the work order fields.
pub const WORK_ORDER_KEY: &str = "work_order";

/// Who authored a captured change.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Origin {
    Base,
    Device(Side),
    Resolver,
}

impl Origin {
    /// `base`, `A`, `B` or `resolver`.
    pub fn name(self) -> &'static str {
        match self {
            Self::Base => "base",
            Self::Device(side) => side.as_str(),
            Self::Resolver => "resolver",
        }
    }
}

/// A change exactly as automerge produced it, plus what it wrote.
#[derive(Debug, Clone)]
pub struct CapturedChange {
    /// `base`, the edit id, or `R1`.
    pub label: String,
    pub origin: Origin,
    /// The actual automerge change (from `get_last_local_change`).
    pub change: Change,
    /// The keys and values put in this change, in write order.
    pub writes: Vec<(String, Scalar)>,
    /// Keys whose put produced an op (a put of the value a key already has is a no-op).
    pub effective: Vec<String>,
}

impl CapturedChange {
    pub fn hash(&self) -> ChangeHash {
        self.change.hash()
    }

    pub fn actor_hex(&self) -> String {
        self.change.actor_id().to_hex_string()
    }

    pub fn seq(&self) -> u64 {
        self.change.seq()
    }

    pub fn deps(&self) -> &[ChangeHash] {
        self.change.deps()
    }

    /// The raw (uncompressed) change bytes; the change hash is computed over these.
    pub fn bytes(&self) -> &[u8] {
        self.change.raw_bytes()
    }

    fn contains_op(&self, counter: u64, actor: &str) -> bool {
        self.change.actor_id().to_hex_string() == actor
            && counter >= self.change.start_op().get()
            && counter <= self.change.max_op()
    }
}

/// Everything a replay produces.
#[derive(Debug, Clone)]
pub struct Replay {
    pub frames: Vec<Frame>,
    pub final_state: FinalState,
    pub export: ReplayExport,
    /// Captured changes in capture order: `base`, the edits in fixture order, then `R1`.
    pub changes: Vec<CapturedChange>,
    /// The two device documents after the last step.
    pub replica_a: AutoCommit,
    pub replica_b: AutoCommit,
}

impl Replay {
    pub fn replica(&self, side: Side) -> &AutoCommit {
        match side {
            Side::A => &self.replica_a,
            Side::B => &self.replica_b,
        }
    }

    pub fn change(&self, label: &str) -> Option<&CapturedChange> {
        self.changes.iter().find(|c| c.label == label)
    }
}

/// The object id of the `work_order` map in a document.
pub fn work_order_id(doc: &AutoCommit) -> Result<ObjId, CoreError> {
    match doc.get(ROOT, WORK_ORDER_KEY)? {
        Some((Value::Object(ObjType::Map), id)) => Ok(id),
        _ => Err(CoreError::internal("the document has no work_order map")),
    }
}

/// Splits an op id into its counter and actor hex.
pub fn op_parts(id: &ObjId) -> (u64, String) {
    match id {
        ObjId::Id(counter, actor, _) => (*counter, actor.to_hex_string()),
        ObjId::Root => (0, String::new()),
    }
}

/// Converts a value returned by `get`/`get_all` into a JSON scalar.
pub fn scalar_of(value: &Value<'_>) -> Scalar {
    match value {
        Value::Scalar(s) => Scalar::from_automerge(s),
        Value::Object(t) => Scalar::Str(format!("<{t:?} object>")),
    }
}

/// Runs the replay described by `fixture`, optionally resolving conflicts in favour of `choose`.
pub fn replay(fixture: &Fixture, choose: Option<Side>) -> Result<Replay, CoreError> {
    validate(fixture)?;
    let mut run = Run::new(fixture)?;
    run.base()?;
    run.fork()?;
    for i in 0..fixture.edits.len() {
        run.edit(i)?;
    }
    for step in &fixture.delivery {
        let (i, _) = fixture
            .edit(&step.change)
            .ok_or_else(|| CoreError::internal("validated delivery names no edit"))?;
        // Captured index: 0 is the base change, then the edits in fixture order.
        run.deliver(i + 1, step.to)?;
    }
    let resolution = match choose {
        Some(side) => Some(run.resolve(side)?),
        None => None,
    };
    run.summary(resolution.as_ref())?;
    run.finish(resolution)
}

/// A value of a key as returned by `get_all`, with its op id split.
#[derive(Debug, Clone, PartialEq)]
struct OpValue {
    value: Scalar,
    counter: u64,
    actor: String,
}

struct Snapshot {
    view: ReplicaView,
    /// Per key (in `keys` order), the `get_all` values.
    raw: Vec<Vec<OpValue>>,
}

struct Replica {
    doc: AutoCommit,
    /// Captured indices visible in this document.
    applied: BTreeSet<usize>,
    /// Captured indices delivered but held by automerge (missing dependencies).
    pending: BTreeSet<usize>,
}

struct Run<'f> {
    fixture: &'f Fixture,
    keys: Vec<String>,
    actors: [String; 2],
    times: Vec<i64>,
    captured: Vec<CapturedChange>,
    base_doc: Option<AutoCommit>,
    replicas: Vec<Replica>,
    frames: Vec<Frame>,
}

fn actor_id(hex: &str) -> Result<ActorId, CoreError> {
    ActorId::try_from(hex).map_err(|e| CoreError::internal(format!("bad actor id: {e}")))
}

fn commit_options(time: i64, message: &str) -> CommitOptions {
    CommitOptions::default()
        .with_time(time)
        .with_message(message)
}

/// Captures the change just committed, checking it is the one automerge reported.
fn capture_last(doc: &mut AutoCommit, committed: ChangeHash) -> Result<Change, CoreError> {
    let change = doc
        .get_last_local_change()
        .ok_or_else(|| CoreError::internal("no local change to capture"))?;
    if change.hash() != committed {
        return Err(CoreError::internal(format!(
            "captured change {} is not the committed change {committed}",
            change.hash()
        )));
    }
    Ok(change)
}

fn read_key(doc: &AutoCommit, wo: &ObjId, key: &str) -> Result<(Scalar, Vec<OpValue>), CoreError> {
    let winner = doc.get(wo, key)?.map(|(v, _)| scalar_of(&v));
    let values = doc
        .get_all(wo, key)?
        .iter()
        .map(|(v, id)| {
            let (counter, actor) = op_parts(id);
            OpValue {
                value: scalar_of(v),
                counter,
                actor,
            }
        })
        .collect();
    Ok((winner.unwrap_or(Scalar::Null), values))
}

/// Order in which keys are written into a change: `id` first, then byte order. JSON objects
/// are unordered and tools may re-sort them, so change bytes and hashes must not depend on the
/// member order of `work_order` or `set`; frames still list keys in the fixture's order.
fn write_order<'k>(keys: impl IntoIterator<Item = &'k str>) -> Vec<&'k str> {
    let mut keys: Vec<&str> = keys.into_iter().collect();
    keys.sort_by(|a, b| (*a != "id", *a).cmp(&(*b != "id", *b)));
    keys
}

fn short(hex: &str) -> &str {
    hex.get(..8).unwrap_or(hex)
}

fn describe_writes(writes: &[(String, Scalar)]) -> String {
    writes
        .iter()
        .map(|(k, v)| format!("{k} = {}", v.display()))
        .collect::<Vec<_>>()
        .join(", ")
}

fn join_labels(labels: &[String]) -> String {
    match labels.split_last() {
        None => "nothing".to_owned(),
        Some((last, [])) => last.clone(),
        Some((last, rest)) => format!("{} and {last}", rest.join(", ")),
    }
}

/// What `apply_changes` did with one delivered change.
struct Applied {
    outcome: Outcome,
    /// The replica already had the change before this delivery.
    was_present: bool,
    /// Queued changes that became visible because of this delivery.
    released: Vec<usize>,
    /// Missing dependencies when the change is (still) queued.
    missing: Vec<usize>,
}

fn plural(n: usize, one: &str, many: &str) -> String {
    if n == 1 {
        format!("{n} {one}")
    } else {
        format!("{n} {many}")
    }
}

impl<'f> Run<'f> {
    fn new(fixture: &'f Fixture) -> Result<Self, CoreError> {
        Ok(Self {
            fixture,
            keys: fixture.keys(),
            actors: [
                fixture.devices.a.actor.clone(),
                fixture.devices.b.actor.clone(),
            ],
            times: fixture.edit_times()?,
            captured: Vec::new(),
            base_doc: None,
            replicas: Vec::new(),
            frames: Vec::new(),
        })
    }

    fn device_of_actor(&self, actor: &str) -> String {
        if actor == self.actors[0] {
            "A".to_owned()
        } else if actor == self.actors[1] {
            "B".to_owned()
        } else if actor == BASE_ACTOR {
            "base".to_owned()
        } else if actor == RESOLVER_ACTOR {
            "resolver".to_owned()
        } else {
            actor.to_owned()
        }
    }

    /// Label of the captured change that contains an op, e.g. `A2`.
    fn label_of_op(&self, value: &OpValue) -> String {
        self.captured
            .iter()
            .find(|c| c.contains_op(value.counter, &value.actor))
            .map(|c| c.label.clone())
            .unwrap_or_else(|| self.device_of_actor(&value.actor))
    }

    fn labels(&self, indices: impl IntoIterator<Item = usize>) -> Vec<String> {
        indices
            .into_iter()
            .map(|i| self.captured[i].label.clone())
            .collect()
    }

    fn snapshot(
        &self,
        side: Side,
        doc: &mut AutoCommit,
        applied: &BTreeSet<usize>,
        pending: &BTreeSet<usize>,
    ) -> Result<Snapshot, CoreError> {
        let heads = doc.get_heads().iter().map(ToString::to_string).collect();
        let wo = work_order_id(doc)?;
        let mut work_order = Vec::with_capacity(self.keys.len());
        let mut raw = Vec::with_capacity(self.keys.len());
        for key in &self.keys {
            let (value, values) = read_key(doc, &wo, key)?;
            work_order.push(Entry {
                key: key.clone(),
                value,
                values: values
                    .iter()
                    .map(|v| ValueView {
                        value: v.value.clone(),
                        device: self.device_of_actor(&v.actor),
                        op: format!("{}@{}", v.counter, v.actor),
                    })
                    .collect(),
            });
            raw.push(values);
        }
        Ok(Snapshot {
            view: ReplicaView {
                label: self.fixture.device(side).label.clone(),
                heads,
                changes: self.labels(applied.iter().copied()),
                queued: self.labels(pending.iter().copied()),
                work_order,
            },
            raw,
        })
    }

    /// Snapshots of both device documents (after the fork).
    fn snapshots(&mut self) -> Result<[Snapshot; 2], CoreError> {
        let mut replicas = std::mem::take(&mut self.replicas);
        let result = self.snapshot_pair(&mut replicas);
        self.replicas = replicas;
        result
    }

    fn snapshot_pair(&self, replicas: &mut [Replica]) -> Result<[Snapshot; 2], CoreError> {
        let [a, b] = replicas else {
            return Err(CoreError::internal("expected two replicas"));
        };
        let snap_a = self.snapshot(Side::A, &mut a.doc, &a.applied, &a.pending)?;
        let snap_b = self.snapshot(Side::B, &mut b.doc, &b.applied, &b.pending)?;
        Ok([snap_a, snap_b])
    }

    fn converged(&self, snaps: &[Snapshot; 2]) -> bool {
        snaps[0].view.heads == snaps[1].view.heads
            && snaps[0].view.queued.is_empty()
            && snaps[1].view.queued.is_empty()
    }

    fn conflicts(&self, snaps: &[Snapshot; 2]) -> Vec<Conflict> {
        let mut out = Vec::new();
        for (i, key) in self.keys.iter().enumerate() {
            let mut merged: Vec<&OpValue> = Vec::new();
            for snap in snaps {
                let values = &snap.raw[i];
                if values.len() > 1 {
                    for v in values {
                        if !merged
                            .iter()
                            .any(|m| m.counter == v.counter && m.actor == v.actor)
                        {
                            merged.push(v);
                        }
                    }
                }
            }
            if merged.is_empty() {
                continue;
            }
            merged.sort_by(|x, y| (x.counter, &x.actor).cmp(&(y.counter, &y.actor)));
            out.push(Conflict {
                key: key.clone(),
                values: merged
                    .iter()
                    .map(|v| ConflictValue {
                        value: v.value.clone(),
                        device: self.device_of_actor(&v.actor),
                    })
                    .collect(),
            });
        }
        out
    }

    fn push_frame(
        &mut self,
        kind: FrameKind,
        title: String,
        detail: String,
        event: Option<Event>,
        snaps: [Snapshot; 2],
    ) {
        let converged = self.converged(&snaps);
        let conflicts = self.conflicts(&snaps);
        let connection = match kind {
            FrameKind::Base => Connection::Connected,
            FrameKind::Fork | FrameKind::Edit => Connection::Offline,
            FrameKind::Deliver | FrameKind::Resolve | FrameKind::Summary => {
                if converged {
                    Connection::Converged
                } else {
                    Connection::Syncing
                }
            }
        };
        let [a, b] = snaps;
        self.frames.push(Frame {
            index: self.frames.len(),
            kind,
            title,
            detail,
            connection,
            event,
            replicas: ReplicaPair {
                a: a.view,
                b: b.view,
            },
            conflicts,
            converged,
        });
    }

    fn describe_key_state(&self, snap: &Snapshot, key_index: usize) -> String {
        let key = &self.keys[key_index];
        let values = &snap.raw[key_index];
        match values.len() {
            0 => format!("{key} has no value"),
            1 => format!("{key} = {}", values[0].value.display()),
            n => format!(
                "{key} now has {n} concurrent values: {}",
                values
                    .iter()
                    .map(|v| format!("{} ({})", v.value.display(), self.device_of_actor(&v.actor)))
                    .collect::<Vec<_>>()
                    .join(", ")
            ),
        }
    }

    /// Step 1: the base actor writes the common work order in one change.
    fn base(&mut self) -> Result<(), CoreError> {
        let earliest = self.times.iter().copied().min().unwrap_or(0);
        let mut doc = AutoCommit::new().with_actor(actor_id(BASE_ACTOR)?);
        let wo = doc.put_object(ROOT, WORK_ORDER_KEY, ObjType::Map)?;
        let value_of = |key: &str| {
            self.fixture
                .work_order
                .get(key)
                .cloned()
                .unwrap_or(Scalar::Null)
        };
        for key in write_order(self.keys.iter().map(String::as_str)) {
            doc.put(&wo, key, value_of(key).to_automerge())?;
        }
        let writes: Vec<(String, Scalar)> = self
            .keys
            .iter()
            .map(|key| (key.clone(), value_of(key)))
            .collect();
        let hash = doc
            .commit_with(commit_options(earliest - 60, BASE_LABEL))
            .ok_or_else(|| CoreError::internal("the base change was not created"))?;
        let change = capture_last(&mut doc, hash)?;
        let effective = self.keys.clone();
        self.captured.push(CapturedChange {
            label: BASE_LABEL.to_owned(),
            origin: Origin::Base,
            change,
            writes,
            effective,
        });

        let applied = BTreeSet::from([0]);
        let none = BTreeSet::new();
        let snaps = [
            self.snapshot(Side::A, &mut doc, &applied, &none)?,
            self.snapshot(Side::B, &mut doc, &applied, &none)?,
        ];
        let id = self.fixture.work_order_id();
        let status = self
            .fixture
            .work_order
            .get("status")
            .map(|s| format!(" (status = {})", s.display()))
            .unwrap_or_default();
        let title = format!("Common work order {id}");
        let detail = format!(
            "The base actor {}… wrote the {} of {id}{status} in one change. Both devices start from this state while connected.",
            short(BASE_ACTOR),
            plural(self.keys.len(), "field", "fields"),
        );
        let event = Event {
            change: BASE_LABEL.to_owned(),
            device: Origin::Base.name().to_owned(),
            to: None,
            outcome: Outcome::Authored,
            missing: Vec::new(),
            released: Vec::new(),
        };
        self.push_frame(FrameKind::Base, title, detail, Some(event), snaps);
        self.base_doc = Some(doc);
        Ok(())
    }

    /// Step 2: both devices fork the base document with their own actors and go offline.
    fn fork(&mut self) -> Result<(), CoreError> {
        let base = self
            .base_doc
            .as_mut()
            .ok_or_else(|| CoreError::internal("fork before base"))?;
        let doc_a = base.fork().with_actor(actor_id(&self.actors[0])?);
        let doc_b = base.fork().with_actor(actor_id(&self.actors[1])?);
        self.replicas = vec![
            Replica {
                doc: doc_a,
                applied: BTreeSet::from([0]),
                pending: BTreeSet::new(),
            },
            Replica {
                doc: doc_b,
                applied: BTreeSet::from([0]),
                pending: BTreeSet::new(),
            },
        ];
        let snaps = self.snapshots()?;
        let (a, b) = (&self.fixture.devices.a, &self.fixture.devices.b);
        let title = "Fork: both devices go offline".to_owned();
        let detail = format!(
            "A ({}) and B ({}) fork the base document with their own actors ({}…, {}…) and keep working offline.",
            a.label,
            b.label,
            short(&a.actor),
            short(&b.actor),
        );
        self.push_frame(FrameKind::Fork, title, detail, None, snaps);
        Ok(())
    }

    /// Step 3: one offline edit, committed as one change and captured.
    fn edit(&mut self, i: usize) -> Result<(), CoreError> {
        let fixture = self.fixture;
        let edit = &fixture.edits[i];
        let side = edit.device;
        let time = self.times[i];
        let idx = self.captured.len();
        let replica = &mut self.replicas[side.index()];
        let wo = work_order_id(&replica.doc)?;
        let mut transitions = Vec::with_capacity(edit.set.len());
        let mut effective = Vec::with_capacity(edit.set.len());
        // Read every old value first (keys are distinct), then write in canonical order.
        for (key, value) in edit.set.iter() {
            let before = replica.doc.get(&wo, key)?.map(|(v, _)| scalar_of(&v));
            transitions.push(match &before {
                Some(old) if old == value => format!("{key} stays {}", value.display()),
                Some(old) => format!("{key} {} → {}", old.display(), value.display()),
                None => format!("{key} = {}", value.display()),
            });
            if before.as_ref() != Some(value) {
                effective.push(key.to_owned());
            }
        }
        for key in write_order(edit.set.keys()) {
            if let Some(value) = edit.set.get(key) {
                replica.doc.put(&wo, key, value.to_automerge())?;
            }
        }
        let hash = replica
            .doc
            .commit_with(commit_options(time, &edit.id))
            .ok_or_else(|| {
                CoreError::invalid_fixture(format!(
                    "edits[{i}] ({}) changes nothing: every value in its set already matches device {side}'s work order",
                    edit.id
                ))
            })?;
        let change = capture_last(&mut replica.doc, hash)?;
        replica.applied.insert(idx);
        let seq = change.seq();
        self.captured.push(CapturedChange {
            label: edit.id.clone(),
            origin: Origin::Device(side),
            change,
            writes: edit.set.0.clone(),
            effective,
        });

        let snaps = self.snapshots()?;
        let title = format!("{} on {side}: {}", edit.id, describe_writes(&edit.set.0));
        let detail = format!(
            "{} edited offline: {}. Captured change {} (seq {seq}, hash {}…) for delivery.",
            fixture.device(side).label,
            transitions.join(", "),
            edit.id,
            short(&hash.to_string()),
        );
        let event = Event {
            change: edit.id.clone(),
            device: side.as_str().to_owned(),
            to: None,
            outcome: Outcome::Authored,
            missing: Vec::new(),
            released: Vec::new(),
        };
        self.push_frame(FrameKind::Edit, title, detail, Some(event), snaps);
        Ok(())
    }

    /// Dependencies of captured change `idx` that `replica` neither has nor holds in its queue,
    /// walking through queued dependencies.
    fn missing_for(&self, replica: &mut Replica, idx: usize) -> Result<Vec<usize>, CoreError> {
        let mut missing = BTreeSet::new();
        let mut seen = BTreeSet::new();
        let mut stack: Vec<ChangeHash> = self.captured[idx].deps().to_vec();
        while let Some(hash) = stack.pop() {
            if !seen.insert(hash) || replica.doc.get_change_meta_by_hash(&hash).is_some() {
                continue;
            }
            let j = self
                .captured
                .iter()
                .position(|c| c.hash() == hash)
                .ok_or_else(|| {
                    CoreError::internal(format!("dependency {hash} is not a captured change"))
                })?;
            if replica.pending.contains(&j) {
                stack.extend(self.captured[j].deps().iter().copied());
            } else {
                missing.insert(j);
            }
        }
        // Cross-check with automerge's own view of what its queue is waiting for.
        let waiting: BTreeSet<ChangeHash> = replica.doc.get_missing_deps(&[]).into_iter().collect();
        if let Some(&j) = missing
            .iter()
            .find(|&&j| !waiting.contains(&self.captured[j].hash()))
        {
            return Err(CoreError::internal(format!(
                "automerge does not report {} as a missing dependency",
                self.captured[j].label
            )));
        }
        Ok(missing.into_iter().collect())
    }

    /// Step 4 (and the two resolution deliveries): apply one captured change on a device.
    fn deliver(&mut self, idx: usize, to: Side) -> Result<(), CoreError> {
        let mut replicas = std::mem::take(&mut self.replicas);
        let result = match replicas.get_mut(to.index()) {
            Some(replica) => self.apply_on(replica, idx),
            None => Err(CoreError::internal("delivery before fork")),
        };
        self.replicas = replicas;
        let Applied {
            outcome,
            was_present,
            released,
            missing,
        } = result?;

        let snaps = self.snapshots()?;
        let target = &snaps[to.index()];
        let change = &self.captured[idx];
        let label = change.label.clone();
        let writes = describe_writes(&change.writes);
        let title = match change.origin {
            Origin::Resolver => format!("Deliver {label} (resolution: {writes}) to {to}"),
            _ => format!("Deliver {label} ({writes}) to {to}"),
        };
        let missing_labels = self.labels(missing.iter().copied());
        let released_labels = self.labels(released.iter().copied());
        let detail = match outcome {
            Outcome::Applied => {
                let mut text = format!("{to} applied {label}.");
                if !released_labels.is_empty() {
                    text.push_str(&format!(
                        " That released queued {}, whose missing dependency had just arrived.",
                        join_labels(&released_labels)
                    ));
                }
                let mut touched = BTreeSet::new();
                for &c in std::iter::once(&idx).chain(released.iter()) {
                    for (key, _) in &self.captured[c].writes {
                        if let Some(k) = self.keys.iter().position(|x| x == key) {
                            touched.insert(k);
                        }
                    }
                }
                let previous = self.frames.last().map(|f| f.replicas.get(to));
                for k in touched {
                    let was_conflict = previous
                        .and_then(|view| view.work_order.get(k))
                        .is_some_and(|entry| entry.values.len() > 1);
                    let resolved = was_conflict && target.raw[k].len() == 1;
                    text.push_str(&format!(
                        " {}{}.",
                        self.describe_key_state(target, k),
                        if resolved { ", no conflict left" } else { "" }
                    ));
                }
                text
            }
            Outcome::Queued => format!(
                "{to} queued {label}: it depends on {}, which {to} has not received yet. Automerge holds the change until then.",
                join_labels(&missing_labels)
            ),
            Outcome::Duplicate if was_present => format!(
                "{to} already has {label}. Applying it again is a no-op: heads and values are unchanged."
            ),
            Outcome::Duplicate => format!(
                "{to} already holds {label} in its queue (still waiting for {}); the second copy is ignored.",
                join_labels(&missing_labels)
            ),
            Outcome::Authored => String::new(),
        };
        let event = Event {
            change: label,
            device: change.origin.name().to_owned(),
            to: Some(to),
            outcome,
            missing: missing_labels,
            released: released_labels,
        };
        self.push_frame(FrameKind::Deliver, title, detail, Some(event), snaps);
        Ok(())
    }

    /// Applies captured change `idx` with `apply_changes` and classifies what automerge did.
    fn apply_on(&self, replica: &mut Replica, idx: usize) -> Result<Applied, CoreError> {
        let change = &self.captured[idx];
        let hash = change.hash();
        let was_present = replica.doc.get_change_meta_by_hash(&hash).is_some();
        let was_pending = replica.pending.contains(&idx);
        let heads_before = replica.doc.get_heads();

        replica.doc.apply_changes(vec![change.change.clone()])?;

        let now_present = replica.doc.get_change_meta_by_hash(&hash).is_some();
        let mut released = Vec::new();
        let queued: Vec<usize> = replica.pending.iter().copied().collect();
        for p in queued {
            if replica
                .doc
                .get_change_meta_by_hash(&self.captured[p].hash())
                .is_some()
            {
                replica.pending.remove(&p);
                replica.applied.insert(p);
                if p != idx {
                    released.push(p);
                }
            }
        }
        let outcome = if was_present {
            if replica.doc.get_heads() != heads_before {
                return Err(CoreError::internal(format!(
                    "re-applying {} changed the heads",
                    change.label
                )));
            }
            Outcome::Duplicate
        } else if now_present {
            replica.applied.insert(idx);
            Outcome::Applied
        } else {
            replica.pending.insert(idx);
            if was_pending {
                Outcome::Duplicate
            } else {
                Outcome::Queued
            }
        };
        let missing = if now_present {
            Vec::new()
        } else {
            self.missing_for(replica, idx)?
        };
        Ok(Applied {
            outcome,
            was_present,
            released,
            missing,
        })
    }

    /// Step 6: the resolver writes the chosen device's value for every conflicting key in one
    /// change R1, which is then delivered to A and to B.
    fn resolve(&mut self, choose: Side) -> Result<ResolutionRecord, CoreError> {
        let latest = self.times.iter().copied().max().unwrap_or(0);
        let mut resolver = AutoCommit::new().with_actor(actor_id(RESOLVER_ACTOR)?);
        resolver.apply_changes(
            self.captured
                .iter()
                .map(|c| c.change.clone())
                .collect::<Vec<_>>(),
        )?;
        for c in &self.captured {
            if resolver.get_change_meta_by_hash(&c.hash()).is_none() {
                return Err(CoreError::internal(format!(
                    "the resolver could not apply {}",
                    c.label
                )));
            }
        }
        let wo = work_order_id(&resolver)?;
        let chosen_actor = self.actors[choose.index()].clone();
        let mut writes = Vec::new();
        for key in write_order(self.keys.iter().map(String::as_str)) {
            let values = resolver.get_all(&wo, key)?;
            if values.len() < 2 {
                continue;
            }
            let value = values
                .iter()
                .find(|(_, id)| op_parts(id).1 == chosen_actor)
                .map(|(v, _)| scalar_of(v))
                .ok_or_else(|| {
                    CoreError::internal(format!(
                        "{key} is in conflict but device {choose} wrote none of its values"
                    ))
                })?;
            writes.push((key.to_owned(), value));
        }
        if writes.is_empty() {
            return Err(CoreError::no_conflict(
                "there is nothing to resolve: after all captured changes no work order key has concurrent values",
            ));
        }
        for (key, value) in &writes {
            resolver.put(&wo, key.as_str(), value.to_automerge())?;
        }
        let hash = resolver
            .commit_with(commit_options(latest + 60, RESOLUTION_LABEL))
            .ok_or_else(|| CoreError::internal("the resolution change was not created"))?;
        let change = capture_last(&mut resolver, hash)?;
        let deps: Vec<String> = change
            .deps()
            .iter()
            .map(|d| {
                self.captured
                    .iter()
                    .find(|c| c.hash() == *d)
                    .map(|c| c.label.clone())
                    .unwrap_or_else(|| d.to_string())
            })
            .collect();
        let keys: Vec<String> = writes.iter().map(|(k, _)| k.clone()).collect();
        let idx = self.captured.len();
        self.captured.push(CapturedChange {
            label: RESOLUTION_LABEL.to_owned(),
            origin: Origin::Resolver,
            change,
            writes: writes.clone(),
            effective: keys.clone(),
        });

        let snaps = self.snapshots()?;
        let title = format!("Resolve with {choose}: {}", describe_writes(&writes));
        let detail = format!(
            "The resolver {}… loaded all {} captured changes, so it sees every concurrent value. It wrote device {choose}'s value for {} ({}) in one change {RESOLUTION_LABEL} on top of {}. {RESOLUTION_LABEL} is delivered to A and to B next.",
            short(RESOLVER_ACTOR),
            idx,
            plural(keys.len(), "conflicting key", "conflicting keys"),
            keys.join(", "),
            join_labels(&deps),
        );
        let event = Event {
            change: RESOLUTION_LABEL.to_owned(),
            device: Origin::Resolver.name().to_owned(),
            to: None,
            outcome: Outcome::Authored,
            missing: Vec::new(),
            released: Vec::new(),
        };
        self.push_frame(FrameKind::Resolve, title, detail, Some(event), snaps);

        self.deliver(idx, Side::A)?;
        self.deliver(idx, Side::B)?;
        Ok(ResolutionRecord {
            choose,
            keys,
            change: RESOLUTION_LABEL.to_owned(),
        })
    }

    /// The last frame: convergence and what survived.
    fn summary(&mut self, resolution: Option<&ResolutionRecord>) -> Result<(), CoreError> {
        let snaps = self.snapshots()?;
        let converged = self.converged(&snaps);
        let conflict_count = self.conflicts(&snaps).len();
        let title = match (converged, conflict_count) {
            (true, 0) => "Summary: converged".to_owned(),
            (true, n) => format!(
                "Summary: converged, {} open",
                plural(n, "conflict", "conflicts")
            ),
            (false, _) => "Summary: not converged".to_owned(),
        };
        let detail = self.summary_detail(&snaps, converged, resolution);
        self.push_frame(FrameKind::Summary, title, detail, None, snaps);
        Ok(())
    }

    fn summary_detail(
        &self,
        snaps: &[Snapshot; 2],
        converged: bool,
        resolution: Option<&ResolutionRecord>,
    ) -> String {
        let mut parts = Vec::new();
        if converged {
            parts.push("A and B converged: same heads and nothing queued.".to_owned());
        } else {
            let mut why = Vec::new();
            if snaps[0].view.heads != snaps[1].view.heads {
                why.push("their heads differ".to_owned());
            }
            for (side, snap) in Side::BOTH.iter().zip(snaps) {
                if !snap.view.queued.is_empty() {
                    why.push(format!(
                        "{side} still queues {}",
                        join_labels(&snap.view.queued)
                    ));
                }
            }
            parts.push(format!("A and B have not converged: {}.", why.join("; ")));
        }

        let describe = |values: &[OpValue]| -> String {
            values
                .iter()
                .map(|v| format!("{} ({})", v.value.display(), self.label_of_op(v)))
                .collect::<Vec<_>>()
                .join(", ")
        };
        let base_only = |values: &[OpValue]| values.iter().all(|v| v.actor == BASE_ACTOR);
        let mut visible = Vec::new();
        let mut open = Vec::new();
        let mut differ = Vec::new();
        for (i, key) in self.keys.iter().enumerate() {
            let (va, vb) = (&snaps[0].raw[i], &snaps[1].raw[i]);
            if base_only(va) && base_only(vb) {
                continue;
            }
            if va == vb {
                if va.len() == 1 {
                    visible.push(format!("{key} = {}", describe(va)));
                } else {
                    open.push(format!(
                        "{key} has {} concurrent values on both replicas: {}.",
                        va.len(),
                        describe(va)
                    ));
                }
            } else {
                differ.push(format!(
                    "{key} is {} on A but {} on B",
                    describe(va),
                    describe(vb)
                ));
            }
        }
        if !visible.is_empty() {
            parts.push(format!("Visible on both replicas: {}.", visible.join(", ")));
        }
        parts.extend(open.iter().cloned());
        if !differ.is_empty() {
            parts.push(format!("Still different: {}.", differ.join("; ")));
        }

        let mut superseded = Vec::new();
        for change in &self.captured {
            if !matches!(change.origin, Origin::Device(_)) {
                continue;
            }
            for (key, value) in &change.writes {
                if !change.effective.contains(key) {
                    continue;
                }
                let Some(k) = self.keys.iter().position(|x| x == key) else {
                    continue;
                };
                let seen = snaps.iter().any(|s| {
                    s.raw[k]
                        .iter()
                        .any(|v| change.contains_op(v.counter, &v.actor))
                });
                if !seen {
                    superseded.push(format!("{key} = {} ({})", value.display(), change.label));
                }
            }
        }
        if !superseded.is_empty() {
            parts.push(format!("Superseded: {}.", superseded.join(", ")));
        }

        match resolution {
            Some(r) => {
                let outcomes: Vec<String> = self
                    .frames
                    .iter()
                    .filter_map(|f| f.event.as_ref())
                    .filter(|e| e.change == r.change && e.to.is_some())
                    .map(|e| {
                        let to = e.to.map(Side::as_str).unwrap_or("?");
                        let outcome = match e.outcome {
                            Outcome::Applied => "applied",
                            Outcome::Queued => "queued",
                            Outcome::Duplicate => "already had",
                            Outcome::Authored => "authored",
                        };
                        format!("{to} {outcome} it")
                    })
                    .collect();
                parts.push(format!(
                    "Resolution {} chose {} for {}; {}.",
                    r.change,
                    r.choose,
                    r.keys.join(", "),
                    outcomes.join(", ")
                ));
            }
            None if !open.is_empty() => {
                parts.push("Choose A or B to resolve.".to_owned());
            }
            None => {}
        }
        parts.join(" ")
    }

    fn finish(self, resolution: Option<ResolutionRecord>) -> Result<Replay, CoreError> {
        let last = self
            .frames
            .last()
            .ok_or_else(|| CoreError::internal("no frames"))?;
        let final_state = FinalState {
            converged: last.converged,
            heads: last.converged.then(|| last.replicas.a.heads.clone()),
            work_order: last.converged.then(|| {
                OrderedScalars(
                    last.replicas
                        .a
                        .work_order
                        .iter()
                        .map(|e| (e.key.clone(), e.value.clone()))
                        .collect(),
                )
            }),
            conflicts: last.conflicts.clone(),
            replicas: last.replicas.clone(),
        };
        let export = ReplayExport {
            schema: REPLAY_SCHEMA.to_owned(),
            fixture: self.fixture.clone(),
            resolution,
            changes: self
                .captured
                .iter()
                .map(ChangeRecord::from_captured)
                .collect(),
            final_state: final_state.clone(),
        };
        let mut replicas = self.replicas.into_iter();
        let (Some(a), Some(b)) = (replicas.next(), replicas.next()) else {
            return Err(CoreError::internal("missing replicas"));
        };
        Ok(Replay {
            frames: self.frames,
            final_state,
            export,
            changes: self.captured,
            replica_a: a.doc,
            replica_b: b.doc,
        })
    }
}
