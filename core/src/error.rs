//! Error codes of the core CLI protocol.

use std::fmt;

use serde::Serialize;

/// The closed set of error codes the core reports, plus `internal` for bugs.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum ErrorCode {
    /// The input is not valid JSON, or the request envelope is malformed.
    InvalidJson,
    /// The fixture violates the `splitshift.fixture.v1` rules.
    InvalidFixture,
    /// The document is not a well-formed `splitshift.replay.v1` export.
    InvalidReplay,
    /// A resolution was requested but no key has concurrent values.
    NoConflict,
    /// A replay export does not reproduce: tampered or corrupt.
    ReplayMismatch,
    /// The input exceeds a size limit.
    TooLarge,
    /// A bug in the core (exit code 1).
    Internal,
}

impl ErrorCode {
    /// The wire name of the code, e.g. `invalid_fixture`.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::InvalidJson => "invalid_json",
            Self::InvalidFixture => "invalid_fixture",
            Self::InvalidReplay => "invalid_replay",
            Self::NoConflict => "no_conflict",
            Self::ReplayMismatch => "replay_mismatch",
            Self::TooLarge => "too_large",
            Self::Internal => "internal",
        }
    }

    /// Process exit code for this error: 2 for input errors, 1 for internal failures.
    pub fn exit_code(self) -> i32 {
        match self {
            Self::Internal => 1,
            _ => 2,
        }
    }
}

impl fmt::Display for ErrorCode {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

/// An error with a protocol code and a human readable message.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct CoreError {
    pub code: ErrorCode,
    pub message: String,
}

impl CoreError {
    pub fn new(code: ErrorCode, message: impl Into<String>) -> Self {
        Self {
            code,
            message: message.into(),
        }
    }

    pub fn invalid_json(message: impl Into<String>) -> Self {
        Self::new(ErrorCode::InvalidJson, message)
    }

    pub fn invalid_fixture(message: impl Into<String>) -> Self {
        Self::new(ErrorCode::InvalidFixture, message)
    }

    pub fn invalid_replay(message: impl Into<String>) -> Self {
        Self::new(ErrorCode::InvalidReplay, message)
    }

    pub fn no_conflict(message: impl Into<String>) -> Self {
        Self::new(ErrorCode::NoConflict, message)
    }

    pub fn replay_mismatch(message: impl Into<String>) -> Self {
        Self::new(ErrorCode::ReplayMismatch, message)
    }

    pub fn too_large(message: impl Into<String>) -> Self {
        Self::new(ErrorCode::TooLarge, message)
    }

    pub fn internal(message: impl Into<String>) -> Self {
        Self::new(ErrorCode::Internal, message)
    }

    /// Classifies a serde_json error: syntax problems are `invalid_json`, shape problems get
    /// `data_code`. `what` names the document in the message.
    pub(crate) fn from_json(err: &serde_json::Error, data_code: ErrorCode, what: &str) -> Self {
        use serde_json::error::Category;
        match err.classify() {
            Category::Data => Self::new(data_code, format!("{what}: {err}")),
            Category::Syntax | Category::Eof | Category::Io => {
                Self::invalid_json(format!("{what} is not valid JSON: {err}"))
            }
        }
    }
}

/// Fails with `code` unless `value` is a JSON object. Serde's derived struct visitors also
/// accept arrays (fields by position); inputs are checked with this first so only objects pass.
pub(crate) fn expect_object(
    value: &serde_json::Value,
    path: &str,
    code: ErrorCode,
) -> Result<(), CoreError> {
    if value.is_object() {
        Ok(())
    } else {
        Err(CoreError::new(
            code,
            format!("{path} must be a JSON object"),
        ))
    }
}

/// Like [`expect_object`] for every element of an array field (other types are left to the
/// typed parser to report).
pub(crate) fn expect_object_items(
    value: Option<&serde_json::Value>,
    path: &str,
    code: ErrorCode,
) -> Result<(), CoreError> {
    if let Some(serde_json::Value::Array(items)) = value {
        for (i, item) in items.iter().enumerate() {
            expect_object(item, &format!("{path}[{i}]"), code)?;
        }
    }
    Ok(())
}

impl fmt::Display for CoreError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}: {}", self.code, self.message)
    }
}

impl std::error::Error for CoreError {}

impl From<automerge::AutomergeError> for CoreError {
    fn from(err: automerge::AutomergeError) -> Self {
        Self::internal(format!("automerge: {err}"))
    }
}
