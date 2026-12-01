//! The `splitshift-core` binary: exit codes and one line of JSON on stdout.
// WASI has no process spawning; these tests run on native targets only.
#![cfg(not(target_os = "wasi"))]

use std::io::Write;
use std::process::{Command, Stdio};

use serde_json::{Value, json};
use splitshift_core::{MAX_INPUT_BYTES, SEED_FIXTURE};

const BIN: &str = env!("CARGO_BIN_EXE_splitshift-core");

fn invoke(args: &[&str], stdin: &[u8]) -> (i32, String, String) {
    let mut child = Command::new(BIN)
        .args(args)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn splitshift-core");
    let mut input = child.stdin.take().expect("stdin pipe");
    let data = stdin.to_vec();
    let writer = std::thread::spawn(move || {
        // The binary may stop reading early (size cap); a broken pipe is fine here.
        let _ = input.write_all(&data);
    });
    let output = child.wait_with_output().expect("wait for splitshift-core");
    writer.join().expect("stdin writer");
    (
        output.status.code().unwrap_or(-1),
        String::from_utf8(output.stdout).expect("UTF-8 stdout"),
        String::from_utf8_lossy(&output.stderr).into_owned(),
    )
}

/// Sends one request; asserts stdout is exactly one line of JSON.
fn call(request: &str) -> (i32, Value) {
    let (code, stdout, stderr) = invoke(&[], request.as_bytes());
    assert!(
        stdout.ends_with('\n'),
        "stdout {stdout:?}, stderr {stderr:?}"
    );
    assert_eq!(stdout.trim_end().lines().count(), 1, "one line of JSON");
    let body = serde_json::from_str(stdout.trim_end()).expect("JSON on stdout");
    (code, body)
}

fn replay_request(resolution: &str) -> String {
    format!(r#"{{"command":"replay","fixture":{SEED_FIXTURE},"resolution":{resolution}}}"#)
}

fn assert_error(body: &Value, code: &str) {
    assert_eq!(body["ok"], false, "{body}");
    assert_eq!(body["error"]["code"], code, "{body}");
    assert!(
        body["error"]["message"]
            .as_str()
            .is_some_and(|m| !m.is_empty())
    );
}

#[test]
fn version_flag() {
    let (code, stdout, _) = invoke(&["--version"], b"");
    assert_eq!(code, 0);
    assert_eq!(
        stdout.trim(),
        format!("splitshift-core {}", env!("CARGO_PKG_VERSION"))
    );
}

#[test]
fn unknown_arguments_exit_2_with_usage() {
    let (code, stdout, stderr) = invoke(&["--frobnicate"], b"");
    assert_eq!(code, 2);
    assert!(stdout.is_empty());
    assert!(stderr.contains("Usage"), "{stderr}");
}

#[test]
fn replaying_the_seed_fixture() {
    let (code, body) = call(&replay_request("null"));
    assert_eq!(code, 0, "{body}");
    assert_eq!(body["ok"], true);
    let frames = body["frames"].as_array().expect("frames");
    assert_eq!(frames.len(), 11);
    assert_eq!(frames[0]["kind"], "base");
    assert_eq!(frames[10]["kind"], "summary");
    let final_state = &body["final"];
    assert_eq!(final_state["converged"], true);
    assert_eq!(final_state["work_order"]["filter_code"], "F7");
    assert_eq!(final_state["work_order"]["replacement_count"], 2);
    assert_eq!(final_state["conflicts"][0]["key"], "status");
    assert_eq!(body["export"]["schema"], "splitshift.replay.v1");
    assert_eq!(body["export"]["resolution"], Value::Null);
}

#[test]
fn resolving_with_b() {
    let (code, body) = call(&replay_request(r#"{"choose":"B"}"#));
    assert_eq!(code, 0, "{body}");
    assert_eq!(body["frames"].as_array().map(Vec::len), Some(14));
    assert_eq!(body["final"]["converged"], true);
    assert_eq!(body["final"]["conflicts"], json!([]));
    assert_eq!(body["final"]["work_order"]["status"], "needs_parts");
    assert_eq!(body["export"]["resolution"]["choose"], "B");
}

#[test]
fn an_exported_replay_loads_back_identically() {
    let (code, first, _) = invoke(&[], replay_request(r#"{"choose":"B"}"#).as_bytes());
    assert_eq!(code, 0);
    // Forward the export byte for byte (a `Value` would re-sort its members, which keeps the
    // replay valid but changes the display order of the work order keys).
    #[derive(serde::Deserialize)]
    struct Body<'a> {
        #[serde(borrow)]
        export: &'a serde_json::value::RawValue,
    }
    let body: Body<'_> = serde_json::from_str(first.trim_end()).expect("JSON");
    let request = format!(r#"{{"command":"replay","replay":{}}}"#, body.export.get());
    let (code, second, stderr) = invoke(&[], request.as_bytes());
    assert_eq!(code, 0, "{second} {stderr}");
    assert_eq!(second, first);
}

#[test]
fn a_tampered_replay_exits_2() {
    let (_, mut body) = call(&replay_request(r#"{"choose":"B"}"#));
    body["export"]["final"]["work_order"]["status"] = json!("complete");
    let request = json!({ "command": "replay", "replay": body["export"] }).to_string();
    let (code, body) = call(&request);
    assert_eq!(code, 2);
    assert_error(&body, "replay_mismatch");
}

#[test]
fn selftest_passes() {
    let (code, body) = call(r#"{"command":"selftest"}"#);
    assert_eq!(code, 0, "{body}");
    assert_eq!(body["ok"], true);
    let checks = body["checks"].as_array().expect("checks");
    for check in checks {
        assert_eq!(check["passed"], true, "{check}");
        assert!(check["detail"].as_str().is_some_and(|d| !d.is_empty()));
    }
    let names: Vec<&str> = checks.iter().filter_map(|c| c["name"].as_str()).collect();
    for required in [
        "seed_independent_edits_survive",
        "seed_both_status_values_visible_via_get_all",
        "resolve_b_converges_on_needs_parts",
        "reverse_delivery_same_final_state",
        "duplicate_delivery_same_final_state",
        "export_roundtrip_identical",
        "tampered_replay_rejected",
    ] {
        assert!(names.contains(&required), "missing check {required}");
    }
}

#[test]
fn input_errors_exit_2() {
    let (code, body) = call("{oops");
    assert_eq!(code, 2);
    assert_error(&body, "invalid_json");

    let bad = SEED_FIXTURE.replace("a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1", "nothex");
    let (code, body) = call(&format!(r#"{{"command":"replay","fixture":{bad}}}"#));
    assert_eq!(code, 2);
    assert_error(&body, "invalid_fixture");

    let calm = SEED_FIXTURE.replace(
        r#""set": { "status": "needs_parts" }"#,
        r#""set": { "replacement_count": 3 }"#,
    );
    assert_ne!(calm, SEED_FIXTURE);
    let (code, body) = call(&format!(
        r#"{{"command":"replay","fixture":{calm},"resolution":{{"choose":"B"}}}}"#
    ));
    assert_eq!(code, 2);
    assert_error(&body, "no_conflict");
}

#[test]
fn oversized_stdin_exits_2() {
    let mut request = br#"{"command":"selftest"}"#.to_vec();
    request.resize(MAX_INPUT_BYTES + 1, b' ');
    let (code, stdout, _) = invoke(&[], &request);
    assert_eq!(code, 2);
    let body: Value = serde_json::from_str(stdout.trim_end()).expect("JSON");
    assert_error(&body, "too_large");
}
