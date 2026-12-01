//! The editable `splitshift.fixture.v1` input: types, parsing and strict validation.

use std::collections::BTreeSet;

use serde::{Deserialize, Serialize};

use crate::error::{CoreError, ErrorCode, expect_object, expect_object_items};
use crate::scalar::{OrderedScalars, Scalar};
use crate::time::parse_rfc3339_utc;
use crate::{
    BASE_ACTOR, BASE_LABEL, FIXTURE_SCHEMA, MAX_DOCUMENT_BYTES, RESOLUTION_LABEL, RESOLVER_ACTOR,
};

/// At most this many keys in `work_order`.
pub const MAX_WORK_ORDER_KEYS: usize = 32;
/// Longest key, in characters.
pub const MAX_KEY_CHARS: usize = 64;
/// Longest string value, in characters.
pub const MAX_STRING_CHARS: usize = 500;
/// At most this many edits.
pub const MAX_EDITS: usize = 64;
/// Longest edit id, in characters.
pub const MAX_EDIT_ID_CHARS: usize = 16;
/// At most this many keys in one edit's `set`.
pub const MAX_SET_KEYS: usize = 8;
/// At most this many delivery steps.
pub const MAX_DELIVERIES: usize = 256;
/// Longest fixture title, in characters.
pub const MAX_TITLE_CHARS: usize = 200;
/// Longest device label, in characters.
pub const MAX_LABEL_CHARS: usize = 64;

/// One of the two devices.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
pub enum Side {
    A,
    B,
}

impl Side {
    pub const BOTH: [Side; 2] = [Side::A, Side::B];

    pub fn as_str(self) -> &'static str {
        match self {
            Self::A => "A",
            Self::B => "B",
        }
    }

    pub fn other(self) -> Side {
        match self {
            Self::A => Self::B,
            Self::B => Self::A,
        }
    }

    pub(crate) fn index(self) -> usize {
        match self {
            Self::A => 0,
            Self::B => 1,
        }
    }
}

impl std::fmt::Display for Side {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(self.as_str())
    }
}

/// The editable replay input.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Fixture {
    pub schema: String,
    pub title: String,
    pub work_order: OrderedScalars,
    pub devices: Devices,
    pub edits: Vec<Edit>,
    pub delivery: Vec<Delivery>,
}

/// Exactly two devices, `A` and `B`.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Devices {
    #[serde(rename = "A")]
    pub a: Device,
    #[serde(rename = "B")]
    pub b: Device,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Device {
    pub label: String,
    pub actor: String,
}

/// One offline edit: the keys a device sets in one change.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Edit {
    pub id: String,
    pub device: Side,
    pub at: String,
    pub set: OrderedScalars,
}

/// One delivery step: the captured change of edit `change` is applied on device `to`.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Delivery {
    pub change: String,
    pub to: Side,
}

impl Fixture {
    pub fn device(&self, side: Side) -> &Device {
        match side {
            Side::A => &self.devices.a,
            Side::B => &self.devices.b,
        }
    }

    /// Index and edit for an edit id.
    pub fn edit(&self, id: &str) -> Option<(usize, &Edit)> {
        self.edits.iter().enumerate().find(|(_, e)| e.id == id)
    }

    /// The work order id (validated to be a non-empty string).
    pub fn work_order_id(&self) -> String {
        match self.work_order.get("id") {
            Some(Scalar::Str(s)) => s.clone(),
            Some(other) => other.display(),
            None => String::new(),
        }
    }

    /// Work order keys in display and write order: `id` first, then the fixture's key order.
    pub fn keys(&self) -> Vec<String> {
        let mut keys = Vec::with_capacity(self.work_order.len());
        if self.work_order.contains_key("id") {
            keys.push("id".to_owned());
        }
        keys.extend(
            self.work_order
                .keys()
                .filter(|k| *k != "id")
                .map(str::to_owned),
        );
        keys
    }

    /// The change timestamp (Unix seconds) of each edit, in `edits` order.
    pub fn edit_times(&self) -> Result<Vec<i64>, CoreError> {
        self.edits
            .iter()
            .enumerate()
            .map(|(i, e)| {
                parse_rfc3339_utc(&e.at).ok_or_else(|| {
                    CoreError::invalid_fixture(format!(
                        "edits[{i}].at {:?} is not an RFC 3339 UTC timestamp like 2026-11-28T14:02:11Z",
                        e.at
                    ))
                })
            })
            .collect()
    }
}

/// Parses and validates a fixture document (at most 256 KiB).
pub fn parse_fixture(text: &str) -> Result<Fixture, CoreError> {
    if text.len() > MAX_DOCUMENT_BYTES {
        return Err(CoreError::too_large(format!(
            "the fixture is {} bytes; the limit is {MAX_DOCUMENT_BYTES} bytes (256 KiB)",
            text.len()
        )));
    }
    check_shape(text)?;
    let fixture: Fixture = serde_json::from_str(text)
        .map_err(|e| CoreError::from_json(&e, ErrorCode::InvalidFixture, "fixture"))?;
    validate(&fixture)?;
    Ok(fixture)
}

/// Requires JSON objects wherever the schema has objects (serde would accept arrays there).
fn check_shape(text: &str) -> Result<(), CoreError> {
    let code = ErrorCode::InvalidFixture;
    let value: serde_json::Value =
        serde_json::from_str(text).map_err(|e| CoreError::from_json(&e, code, "fixture"))?;
    expect_object(&value, "the fixture", code)?;
    if let Some(devices) = value.get("devices") {
        expect_object(devices, "devices", code)?;
        for side in ["A", "B"] {
            if let Some(device) = devices.get(side) {
                expect_object(device, &format!("devices.{side}"), code)?;
            }
        }
    }
    expect_object_items(value.get("edits"), "edits", code)?;
    expect_object_items(value.get("delivery"), "delivery", code)
}

fn fail<T>(message: String) -> Result<T, CoreError> {
    Err(CoreError::invalid_fixture(message))
}

fn check_text(path: &str, value: &str, min: usize, max: usize) -> Result<(), CoreError> {
    let chars = value.chars().count();
    if chars < min {
        return fail(format!("{path} must not be empty"));
    }
    if chars > max {
        return fail(format!(
            "{path} is {chars} characters long; at most {max} are allowed"
        ));
    }
    if value.chars().any(char::is_control) {
        return fail(format!("{path} must not contain control characters"));
    }
    Ok(())
}

fn check_key(path: &str, key: &str) -> Result<(), CoreError> {
    check_text(&format!("{path} {key:?}"), key, 1, MAX_KEY_CHARS)
}

fn check_value(path: &str, value: &Scalar) -> Result<(), CoreError> {
    match value {
        Scalar::Str(s) => check_text(path, s, 0, MAX_STRING_CHARS),
        _ => Ok(()),
    }
}

fn check_actor(path: &str, actor: &str) -> Result<(), CoreError> {
    let valid = actor.len() == 32
        && actor
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b));
    if !valid {
        return fail(format!(
            "{path} must be 32 lowercase hex characters (16 bytes), got {actor:?}"
        ));
    }
    if actor == BASE_ACTOR {
        return fail(format!(
            "{path} must differ from the base actor {BASE_ACTOR}"
        ));
    }
    if actor == RESOLVER_ACTOR {
        return fail(format!(
            "{path} must differ from the resolver actor {RESOLVER_ACTOR}"
        ));
    }
    Ok(())
}

/// Checks every `splitshift.fixture.v1` rule and reports the first violation with its path.
pub fn validate(fixture: &Fixture) -> Result<(), CoreError> {
    if fixture.schema != FIXTURE_SCHEMA {
        return fail(format!(
            "schema must be {FIXTURE_SCHEMA:?}, got {:?}",
            fixture.schema
        ));
    }
    check_text("title", &fixture.title, 1, MAX_TITLE_CHARS)?;

    let work_order = &fixture.work_order;
    if work_order.len() > MAX_WORK_ORDER_KEYS {
        return fail(format!(
            "work_order has {} keys; at most {MAX_WORK_ORDER_KEYS} are allowed",
            work_order.len()
        ));
    }
    for (key, value) in work_order.iter() {
        check_key("work_order key", key)?;
        check_value(&format!("work_order.{key}"), value)?;
    }
    match work_order.get("id") {
        None => return fail("work_order must contain \"id\"".to_owned()),
        Some(Scalar::Str(id)) if !id.is_empty() => {}
        Some(_) => return fail("work_order.id must be a non-empty string".to_owned()),
    }

    for side in Side::BOTH {
        let device = fixture.device(side);
        check_text(
            &format!("devices.{side}.label"),
            &device.label,
            1,
            MAX_LABEL_CHARS,
        )?;
        check_actor(&format!("devices.{side}.actor"), &device.actor)?;
    }
    if fixture.devices.a.actor == fixture.devices.b.actor {
        return fail("devices.A.actor and devices.B.actor must be different".to_owned());
    }

    if fixture.edits.is_empty() {
        return fail("edits must contain at least one edit".to_owned());
    }
    if fixture.edits.len() > MAX_EDITS {
        return fail(format!(
            "edits has {} entries; at most {MAX_EDITS} are allowed",
            fixture.edits.len()
        ));
    }
    let mut ids = BTreeSet::new();
    for (i, edit) in fixture.edits.iter().enumerate() {
        let path = format!("edits[{i}]");
        let id = edit.id.as_str();
        let id_ok = (1..=MAX_EDIT_ID_CHARS).contains(&id.len())
            && id
                .chars()
                .all(|c| c.is_ascii_alphanumeric() || c == '_' || c == '-');
        if !id_ok {
            return fail(format!(
                "{path}.id {id:?} must be 1 to {MAX_EDIT_ID_CHARS} characters from A-Z, a-z, 0-9, _ and -"
            ));
        }
        if id == BASE_LABEL || id == RESOLUTION_LABEL {
            return fail(format!(
                "{path}.id {id:?} is reserved (\"{BASE_LABEL}\" and \"{RESOLUTION_LABEL}\" label the base and resolution changes)"
            ));
        }
        if !ids.insert(id) {
            return fail(format!("{path}.id {id:?} is used by more than one edit"));
        }
        if parse_rfc3339_utc(&edit.at).is_none() {
            return fail(format!(
                "{path}.at {:?} is not an RFC 3339 UTC timestamp like 2026-11-28T14:02:11Z",
                edit.at
            ));
        }
        if edit.set.is_empty() || edit.set.len() > MAX_SET_KEYS {
            return fail(format!(
                "{path}.set must have 1 to {MAX_SET_KEYS} keys, got {}",
                edit.set.len()
            ));
        }
        for (key, value) in edit.set.iter() {
            check_key(&format!("{path}.set key"), key)?;
            if key == "id" {
                return fail(format!("{path}.set must not change the work order id"));
            }
            if !work_order.contains_key(key) {
                return fail(format!("{path}.set key {key:?} is not a work_order key"));
            }
            check_value(&format!("{path}.set.{key}"), value)?;
        }
    }

    if fixture.delivery.len() > MAX_DELIVERIES {
        return fail(format!(
            "delivery has {} entries; at most {MAX_DELIVERIES} are allowed",
            fixture.delivery.len()
        ));
    }
    for (i, step) in fixture.delivery.iter().enumerate() {
        let Some((_, edit)) = fixture.edit(&step.change) else {
            return fail(format!(
                "delivery[{i}].change {:?} does not name an edit",
                step.change
            ));
        };
        if edit.device == step.to {
            return fail(format!(
                "delivery[{i}] delivers {} back to device {}, which authored it",
                step.change, step.to
            ));
        }
    }
    Ok(())
}
