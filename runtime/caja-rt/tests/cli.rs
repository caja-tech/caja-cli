use std::process::{Command, Output};

fn caja_rt(args: &[&str]) -> Output {
    Command::new(env!("CARGO_BIN_EXE_caja-rt"))
        .args(args)
        .output()
        .expect("caja-rt should start")
}

#[test]
fn version_names_the_il_version() {
    let out = caja_rt(&["--version"]);
    assert!(out.status.success());
    assert_eq!(
        String::from_utf8_lossy(&out.stdout),
        "caja-rt 0.0.0 (IL 1)\n"
    );
}

#[test]
fn running_a_file_fails_clearly_until_it_is_supported() {
    let out = caja_rt(&["main.cajail"]);
    assert_eq!(out.status.code(), Some(2));
    assert!(out.stdout.is_empty());
    assert!(String::from_utf8_lossy(&out.stderr).contains("not supported yet"));
}

#[test]
fn wrong_usage_prints_help() {
    let out = caja_rt(&[]);
    assert_eq!(out.status.code(), Some(2));
    assert!(String::from_utf8_lossy(&out.stderr).starts_with("usage:"));
}
