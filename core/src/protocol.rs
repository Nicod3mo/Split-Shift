//! The stdin/stdout protocol of the `splitshift-core` command (native binary and WASI module).

use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;

use crate::MAX_INPUT_BYTES;
use crate::engine::{Replay, replay};
use crate::error::{CoreError, ErrorCode, expect_object};
use crate::export::{ReplayExport, load_replay};
use crate::fixture::{Side, parse_fixture};
use crate::model::{FinalState, Frame};
use crate::selftest::{Check, selftest};

/// What to write on stdout and the process exit code.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Response {
    pub body: String,
    pub exit_code: i32,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request<'a> {
    command: String,
    #[serde(borrow, default)]
    fixture: Option<&'a RawValue>,
    #[serde(borrow, default)]
    replay: Option<&'a RawValue>,
    #[serde(default)]
    resolution: Option<ResolutionRequest>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ResolutionRequest {
    choose: Side,
}

#[derive(Serialize)]
struct ReplayOutput<'a> {
    ok: bool,
    frames: &'a [Frame],
    #[serde(rename = "final")]
    final_state: &'a FinalState,
    export: &'a ReplayExport,
}

#[derive(Serialize)]
struct SelftestOutput<'a> {
    ok: bool,
    checks: &'a [Check],
}

#[derive(Serialize)]
struct ErrorOutput<'a> {
    ok: bool,
    error: &'a CoreError,
}

enum Handled {
    Replay(Box<Replay>),
    Selftest(Vec<Check>),
}

/// Handles one request (the raw stdin bytes) and returns the response.
///
/// Success: exit 0 with `{"ok":true,"frames":[...],"final":{...},"export":{...}}`, or for
/// `selftest` `{"ok":true,"checks":[...]}` (exit 1 and `"ok":false` if any check fails).
/// Errors: exit 2 with `{"ok":false,"error":{"code":"...","message":"..."}}` (exit 1 for
/// `internal`).
pub fn run(input: &[u8]) -> Response {
    let result = handle(input).and_then(|handled| match handled {
        Handled::Replay(replayed) => {
            replay_body(&replayed).map(|body| Response { body, exit_code: 0 })
        }
        Handled::Selftest(checks) => {
            let ok = checks.iter().all(|c| c.passed);
            to_json(&SelftestOutput {
                ok,
                checks: &checks,
            })
            .map(|body| Response {
                body,
                exit_code: if ok { 0 } else { 1 },
            })
        }
    });
    result.unwrap_or_else(|error| Response {
        body: error_body(&error),
        exit_code: error.code.exit_code(),
    })
}

/// The success body for a replay.
pub fn replay_body(replayed: &Replay) -> Result<String, CoreError> {
    to_json(&ReplayOutput {
        ok: true,
        frames: &replayed.frames,
        final_state: &replayed.final_state,
        export: &replayed.export,
    })
}

/// The error body, `{"ok":false,"error":{"code":"...","message":"..."}}`.
pub fn error_body(error: &CoreError) -> String {
    serde_json::to_string(&ErrorOutput { ok: false, error }).unwrap_or_else(|_| {
        r#"{"ok":false,"error":{"code":"internal","message":"cannot serialise the error"}}"#
            .to_owned()
    })
}

fn to_json<T: Serialize>(value: &T) -> Result<String, CoreError> {
    serde_json::to_string(value)
        .map_err(|e| CoreError::internal(format!("cannot serialise the output: {e}")))
}

fn handle(input: &[u8]) -> Result<Handled, CoreError> {
    if input.len() > MAX_INPUT_BYTES {
        return Err(CoreError::too_large(format!(
            "the input is larger than {MAX_INPUT_BYTES} bytes (1 MiB)"
        )));
    }
    let text = std::str::from_utf8(input)
        .map_err(|e| CoreError::invalid_json(format!("the input is not valid UTF-8: {e}")))?;
    let request_error = |e: serde_json::Error| {
        use serde_json::error::Category;
        match e.classify() {
            Category::Data => CoreError::invalid_json(format!("invalid request: {e}")),
            Category::Syntax | Category::Eof | Category::Io => {
                CoreError::invalid_json(format!("the input is not valid JSON: {e}"))
            }
        }
    };
    let shape: serde_json::Value = serde_json::from_str(text).map_err(request_error)?;
    expect_object(&shape, "the request", ErrorCode::InvalidJson)?;
    if let Some(resolution) = shape.get("resolution").filter(|r| !r.is_null()) {
        expect_object(resolution, "resolution", ErrorCode::InvalidJson)?;
    }
    let request: Request<'_> = serde_json::from_str(text).map_err(request_error)?;
    match request.command.as_str() {
        "replay" => match (request.fixture, request.replay) {
            (Some(fixture), None) => {
                let fixture = parse_fixture(fixture.get())?;
                let choose = request.resolution.map(|r| r.choose);
                Ok(Handled::Replay(Box::new(replay(&fixture, choose)?)))
            }
            (None, Some(document)) => {
                if request.resolution.is_some() {
                    return Err(CoreError::invalid_json(
                        "\"resolution\" cannot be combined with \"replay\": a replay export carries its own resolution",
                    ));
                }
                Ok(Handled::Replay(Box::new(load_replay(document.get())?)))
            }
            (Some(_), Some(_)) => Err(CoreError::invalid_json(
                "give either \"fixture\" or \"replay\", not both",
            )),
            (None, None) => Err(CoreError::invalid_json(
                "the replay command needs a \"fixture\" or a \"replay\"",
            )),
        },
        "selftest" => {
            if request.fixture.is_some() || request.replay.is_some() || request.resolution.is_some()
            {
                return Err(CoreError::invalid_json(
                    "the selftest command takes no other fields",
                ));
            }
            Ok(Handled::Selftest(selftest()))
        }
        other => Err(CoreError::invalid_json(format!(
            "unknown command {other:?}; expected \"replay\" or \"selftest\""
        ))),
    }
}
