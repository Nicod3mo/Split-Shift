//! The fixtures embedded in the crate (`core/fixtures/`) must equal the canonical files in
//! `fixtures/` byte for byte.
// Reads files from the repository; WASI test runs have no file system access.
#![cfg(not(target_os = "wasi"))]

use std::path::Path;

use splitshift_core::{DUPLICATE_FIXTURE, REVERSE_FIXTURE, SEED_FIXTURE};

#[test]
fn embedded_fixtures_equal_the_canonical_files() {
    let canonical = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("..")
        .join("fixtures");
    for (name, embedded) in [
        ("reconnect.json", SEED_FIXTURE),
        ("reverse.json", REVERSE_FIXTURE),
        ("duplicate.json", DUPLICATE_FIXTURE),
    ] {
        let path = canonical.join(name);
        let text = std::fs::read_to_string(&path)
            .unwrap_or_else(|e| panic!("cannot read {}: {e}", path.display()));
        assert!(
            text == embedded,
            "core/fixtures/{name} differs from fixtures/{name}; copy the canonical file over it"
        );
    }
}
