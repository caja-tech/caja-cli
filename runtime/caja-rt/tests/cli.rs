use std::path::PathBuf;
use std::process::{Command, Output};

fn caja_rt(args: &[&str]) -> Output {
    Command::new(env!("CARGO_BIN_EXE_caja-rt"))
        .args(args)
        .output()
        .expect("caja-rt should start")
}

/// Runs a file with these contents.
fn run_file(name: &str, contents: &str) -> Output {
    let path = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join(name);
    std::fs::write(&path, contents).unwrap();
    caja_rt(&[path.to_str().unwrap(), "an argument"])
}

fn text(bytes: &[u8]) -> &str {
    std::str::from_utf8(bytes).unwrap()
}

#[test]
fn version_names_the_il_version() {
    let out = caja_rt(&["--version"]);
    assert!(out.status.success());
    assert_eq!(text(&out.stdout), "caja-rt 0.0.0 (IL 1)\n");
}

#[test]
fn does_not_print_the_result_of_the_entry_function() {
    let out = run_file(
        "result.cajail",
        ".il 1\n.entry @main\n.func @main() -> Number\n.reg %1: Number\nconst %1, 1.50\nret %1\n.end\n",
    );
    assert_eq!(out.status.code(), Some(0), "{}", text(&out.stderr));
    assert_eq!(text(&out.stdout), "");
}

#[test]
fn a_trap_exits_with_1() {
    let out = run_file(
        "trap.cajail",
        ".il 1\n.file 0 \"t.caja\"\n.entry @main\n.func @main() -> Nothing\n.loc 0 7\ntrap \"no\"\n.end\n",
    );
    assert_eq!(out.status.code(), Some(1));
    assert_eq!(text(&out.stderr), "error: no\n    at main (t.caja:7)\n");
}

#[test]
fn a_program_that_never_ran_exits_with_2() {
    for out in [
        caja_rt(&[]),
        caja_rt(&["missing.cajail"]),
        run_file("invalid.cajail", ".il 1\n.entry @main\n"),
    ] {
        assert_eq!(out.status.code(), Some(2));
        assert!(out.stdout.is_empty());
        assert!(!out.stderr.is_empty());
    }
}
