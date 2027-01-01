//! Shared memory in IL that the compiler wouldn't write.

use caja_rt::interpreter::{self, Limits};
use caja_rt::verify::load;

fn program(body: &str) -> String {
    format!(
        ".il 1\n.file 0 \"t.caja\"\n.needs log\n.needs shared\n.entry @main\n\
         .func @main() -> Nothing\n  .reg %s: Shared<Number>\n  .reg %t: Shared<Number>\n  .reg %all: Shared<[Any]>\n\
         \x20 .reg %n: Number\n  .reg %m: Number\n  .reg %text: String\n  .reg %a: Any\n  .reg %ns: [Number]\n\
         \x20 .loc 0 1\n  const %n, 1\n  const %text, \"n\"\n  copy %a, %n\n  array %ns, [%n]\n\
         \x20 sys %s, shared.new(%n)\n  sys %t, shared.new(%n)\n{body}\n  ret\n.end\n"
    )
}

fn run(body: &str) -> String {
    let source = program(body);
    let program = load(&source).unwrap_or_else(|e| panic!("{e}\n{source}"));
    let mut output = Vec::new();
    let result = interpreter::run(&program, &mut output, Limits::default());
    let output = String::from_utf8(output).unwrap();
    match result {
        Ok(_) => output,
        Err(trap) => format!("{output}{trap}"),
    }
}

#[test]
fn verifier_rejects_wrong_uses_of_shared_values() {
    for (body, wanted) in [
        ("  sys _, log.info(%text, %s)", "wrong arguments"),
        ("  copy %a, %s", "expected Any, found Shared<Number>"),
        ("  copy %n, %s", "expected Number, found Shared<Number>"),
        (
            "  sys %text, shared.read(%s)",
            "expected String, found Number",
        ),
        ("  sys %n, shared.read(%n)", "wrong arguments"),
        ("  sys _, shared.endUpdate(%s, %text)", "wrong arguments"),
        ("  sys _, shared.endUpdate(%s, %a)", "wrong arguments"),
        // Others could find a text among its numbers.
        (
            "  sys %all, shared.new(%ns)",
            "expected Shared<[Any]>, found Shared<[Number]>",
        ),
        ("  native %n, shared.read(%s)", "is a system call"),
        (
            "  .reg %x: [Shared<Number>]",
            "can't be part of another type",
        ),
        ("  .reg %x: Shared<Number>?", "can't be nullable"),
        ("  .reg %x: Shared<t.Zebra>", "unknown type 't.Zebra'"),
    ] {
        let source = program(body);
        let error = load(&source).expect_err(&source);
        assert!(error.message.contains(wanted), "{error}, wanted {wanted}");
    }
}

#[test]
fn an_update_has_a_beginning_and_an_end() {
    let log = "  sys %n, shared.read(%s)\n  sys _, log.info(%text, %n)";
    let start = "  sys %n, shared.startUpdate(%s)\n";
    let end = "  sys _, shared.endUpdate(%s, %m)\n";
    assert_eq!(
        run(&format!("{start}  const %m, 5\n{end}{log}")),
        "[INFO] n 5\n"
    );
    for (body, wanted) in [
        (
            format!("  const %m, 5\n{end}"),
            "no update of a shared value has begun",
        ),
        (
            format!("{start}  sys _, log.info(%text, %n)"),
            "log.info isn't allowed in the function of shared.update",
        ),
        (
            format!("{start}  sys %m, shared.startUpdate(%t)"),
            "shared.update isn't allowed in the function of shared.update",
        ),
        (
            format!("{start}  const %m, 5\n  sys _, shared.endUpdate(%t, %m)"),
            "another shared value than the one whose update has begun",
        ),
    ] {
        let got = run(&body);
        assert!(got.contains(wanted), "got {got}, wanted {wanted}");
    }
    // The program can end in the middle of one.
    assert_eq!(run(start), "");
}
