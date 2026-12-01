//! `splitshift-core`: reads one JSON request on stdin and writes one JSON response on stdout.
//! Built natively and as a WASI command (`wasm32-wasip1`).

use std::io::{Read, Write};
use std::process::ExitCode;

use splitshift_core::{CoreError, MAX_INPUT_BYTES, VERSION, protocol};

const USAGE: &str = "\
splitshift-core: replays an automerge sync conflict

Usage: splitshift-core < request.json
       splitshift-core --version

Request (one JSON object on stdin, at most 1 MiB):
  {\"command\":\"replay\",\"fixture\":{...},\"resolution\":null}
  {\"command\":\"replay\",\"fixture\":{...},\"resolution\":{\"choose\":\"A\"}}
  {\"command\":\"replay\",\"replay\":{...exported replay...}}
  {\"command\":\"selftest\"}

Exit codes: 0 ok, 1 internal failure or failed selftest, 2 invalid input.
";

fn write_stdout(body: &str) {
    let mut stdout = std::io::stdout().lock();
    let _ = stdout.write_all(body.as_bytes());
    let _ = stdout.write_all(b"\n");
    let _ = stdout.flush();
}

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match args
        .iter()
        .map(String::as_str)
        .collect::<Vec<_>>()
        .as_slice()
    {
        [] => {}
        ["--version" | "-V"] => {
            println!("splitshift-core {VERSION}");
            return ExitCode::SUCCESS;
        }
        ["--help" | "-h"] => {
            print!("{USAGE}");
            return ExitCode::SUCCESS;
        }
        _ => {
            eprint!("{USAGE}");
            return ExitCode::from(2);
        }
    }

    // A panic is a bug: report it in the protocol's error shape and exit 1.
    std::panic::set_hook(Box::new(|info| {
        let error = CoreError::internal(format!("panic: {info}"));
        write_stdout(&protocol::error_body(&error));
        std::process::exit(1);
    }));

    let mut input = Vec::new();
    let limit = u64::try_from(MAX_INPUT_BYTES)
        .unwrap_or(u64::MAX)
        .saturating_add(1);
    if let Err(e) = std::io::stdin().lock().take(limit).read_to_end(&mut input) {
        let error = CoreError::internal(format!("cannot read stdin: {e}"));
        write_stdout(&protocol::error_body(&error));
        return ExitCode::from(1);
    }
    let response = protocol::run(&input);
    write_stdout(&response.body);
    ExitCode::from(u8::try_from(response.exit_code).unwrap_or(1))
}
