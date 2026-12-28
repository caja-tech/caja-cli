//! Function values, shared variables, memo functions and reactive variables,
//! in programs written directly in IL.

use caja_rt::interpreter::{self, Limits};
use caja_rt::verify::load;

const HEADER: &str = ".il 1\n.file 0 \"t.caja\"\n.needs log\n.entry @main\n";

const FUNCTIONS: &str = "
.func @add(%a: Number, %b: Number) -> Number
  .loc 0 1
  add %a, %a, %b
  ret %a
.end
.func @say(%n: Number) -> Number
  .reg %s: String
  .loc 0 2
  const %s, \"say\"
  sys _, log.info(%s, %n)
  ret %n
.end
.func memo @once(%n: Number) -> Number
  .loc 0 3
  call %n, @say(%n)
  ret %n
.end
.func @plus [%by: Number] (%n: Number) -> Number
  .loc 0 4
  add %n, %n, %by
  ret %n
.end
.func @read [%c: Cell<Number>] () -> Number
  .reg %n: Number
  .loc 0 5
  cellget %n, %c
  ret %n
.end
.func @sum [%by: Number] (%n: Number) -> Number
  .reg %m: Number
  .reg %b: Boolean
  .loc 0 6
  const %m, 0
  eq %b, %n, %m
  brtrue %b, end
  const %m, 1
  sub %m, %n, %m
  call %m, @sum(%m)
  add %m, %m, %by
end:
  ret %m
.end
.func @count [%by: Number] (%n: Number, %total: Number) -> Number
  .reg %m: Number
  .reg %b: Boolean
  .loc 0 7
  const %m, 0
  eq %b, %n, %m
  brtrue %b, end
  const %m, 1
  sub %n, %n, %m
  add %total, %total, %by
  tailcall @count(%n, %total)
end:
  ret %total
.end
.func @me [%me: fn() -> Any] () -> Any
  .loc 0 8
  ret %me
.end
.func memo @cached [%c: Cell<Number>] (%n: Number) -> Number
  .reg %m: Number
  .loc 0 9
  cellget %m, %c
  add %n, %n, %m
  call %n, @say(%n)
  ret %n
.end
";

fn source(body: &str) -> String {
    format!(
        "{HEADER}{FUNCTIONS}.func @main() -> Any
  .reg %n: Number
  .reg %m: Number
  .reg %a: Any
  .reg %b: Boolean
  .reg %s: String
  .reg %f: fn(Number) -> Number
  .reg %f.2: fn(Number) -> Number
  .reg %g: fn(Number, Number) -> Number
  .reg %r: fn() -> Number
  .reg %any: fn() -> Any
  .reg %wide: fn(Any) -> Number
  .reg %drop: fn(Number) -> Nothing
  .reg %c: Cell<Number>
  .reg %list: Cell<[Number]>
  .reg %ns: [Number]
  .reg %x: Active<Number>
  .reg %y: Active<Number>
  .reg %z: Active<Number>
  .reg %w: Active<Any>
  .loc 0 20
{body}
.end
"
    )
}

/// What a program prints, then its result or its error.
fn run(body: &str) -> String {
    let source = source(body);
    let program = load(&source).unwrap_or_else(|e| panic!("{e}\n{source}"));
    let mut output = Vec::new();
    let result = match interpreter::run(&program, &mut output, Limits::default()) {
        Ok(value) => value.map_or(String::new(), |v| v.to_string()),
        Err(trap) => trap.to_string(),
    };
    #[cfg(debug_assertions)]
    assert_eq!(caja_rt::value::live_containers(), 0, "{body}");
    String::from_utf8(output).unwrap().replace("[INFO] ", "") + &result
}

#[test]
fn closures_hold_what_they_capture() {
    for (body, want) in [
        // By value: the register can change afterwards.
        (
            "  const %n, 5\n  closure %f, @plus [%n]\n  const %n, 1\n  callv %n, %f(%n)\n  ret %n",
            "6",
        ),
        // Through a cell: the closure sees the change.
        (
            "  const %n, 5\n  cell %c, %n\n  closure %r, @read [%c]\n  const %n, 1\n  \
             cellset %c, %n\n  callv %n, %r()\n  ret %n",
            "1",
        ),
        (
            "  cell %c\n  closure %r, @read [%c]\n  callv %n, %r()\n  ret %n",
            "error: a variable is read before it has a value\n    \
             at read (t.caja:5)\n    at main (t.caja:20)",
        ),
        // A path can start in a cell.
        (
            "  const %n, 0\n  array %ns, [%n]\n  cell %list, %ns\n  const %m, 7\n  \
             set %list[%n], %m\n  get %m, %list[%n]\n  array %ns, [%m]\n  ret %ns",
            "[7]",
        ),
        // A function passes its own captures on when it calls itself.
        (
            "  const %n, 3\n  closure %f, @sum [%n]\n  callv %n, %f(%n)\n  ret %n",
            "9",
        ),
        (
            "  const %n, 3\n  const %m, 0\n  closure %g, @count [%n]\n  \
             callv %n, %g(%n, %m)\n  ret %n",
            "9",
        ),
        (
            "  closure %any, @me [self]\n  callv %a, %any()\n  eq %b, %a, %any\n  ret %b",
            "true",
        ),
        ("  closure %f, @say []\n  ret %f", "fn say"),
    ] {
        assert_eq!(run(body), want, "{body}");
    }
}

#[test]
fn functions_are_equal_if_nothing_tells_them_apart() {
    let compare = |first: &str, second: &str| {
        run(&format!(
            "  const %n, 1\n  closure %f, {first}\n  {second}\n  eq %b, %f, %f.2\n  ret %b"
        ))
    };
    assert_eq!(compare("@say []", "closure %f.2, @say []"), "true");
    assert_eq!(compare("@say []", "closure %f.2, @once []"), "false");
    assert_eq!(compare("@plus [%n]", "copy %f.2, %f"), "true");
    assert_eq!(compare("@plus [%n]", "closure %f.2, @plus [%n]"), "false");
}

#[test]
fn memo_functions_run_once_for_each_content() {
    assert_eq!(
        run(
            "  const %n, 1\n  call %m, @once(%n)\n  call %m, @once(%n)\n  const %n, 1.0\n  \
             closure %f, @once []\n  callv %m, %f(%n)\n  const %n, 2\n  call %m, @once(%n)\n  \
             ret %m"
        ),
        "say 1\nsay 2\n2"
    );
    // The result also depends on what a shared variable holds.
    assert_eq!(
        run(
            "  const %n, 1\n  cell %c, %n\n  closure %f, @cached [%c]\n  callv %m, %f(%n)\n  \
             callv %m, %f(%n)\n  const %m, 5\n  cellset %c, %m\n  callv %m, %f(%n)\n  ret %m"
        ),
        "say 2\nsay 6\n6"
    );
}

#[test]
fn reactive_variables_update_once_and_in_order() {
    // y and z depend on x, and w on both.
    let graph = "  const %n, 1\n  active %x, %n\n  closure %f, @say []\n  react %y, %f [%x]\n  \
                 const %m, 10\n  closure %f, @plus [%m]\n  react %z, %f [%x]\n  \
                 closure %g, @add []\n  react %w, %g [%y, %z]\n";
    assert_eq!(run(&format!("{graph}  aget %a, %w\n  ret %a")), "say 1\n12");
    assert_eq!(
        run(&format!(
            "{graph}  const %n, 5\n  aset %x, %n\n  aget %a, %w\n  ret %a"
        )),
        "say 1\nsay 5\n20"
    );
    // A derived variable can be written, until its sources change.
    assert_eq!(
        run(&format!(
            "{graph}  const %n, 100\n  aset %z, %n\n  aget %a, %w\n  ret %a"
        )),
        "say 1\n101"
    );
    // The same source twice, through a function whose results are kept.
    assert_eq!(
        run(
            "  const %n, 1\n  active %x, %n\n  closure %g, @add []\n  react %y, %g [%x, %x]\n  \
             closure %f, @once []\n  react %z, %f [%y]\n  const %n, 2\n  aset %x, %n\n  \
             const %n, 1\n  aset %x, %n\n  aget %n, %z\n  ret %n"
        ),
        "say 2\nsay 4\n2"
    );
}

/// Each variable depends on the one before it, and the function's results are
/// kept, so that an update runs without a single call. Neither updating nor
/// dropping them may use the native stack.
#[test]
fn long_chains_need_no_stack() {
    let source = format!(
        "{HEADER}
.func memo @same(%n: Number) -> Number
  ret %n
.end
.func @chain [%x: Active<Number>] (%n: Number) -> fn() -> Number
  .reg %y: Active<Number>
  .reg %f: fn(Number) -> Number
  .reg %next: fn(Number) -> fn() -> Number
  .reg %r: fn() -> Number
  .reg %m: Number
  .reg %b: Boolean
  closure %f, @same []
  react %y, %f [%x]
  const %m, 0
  eq %b, %n, %m
  brtrue %b, end
  const %m, 1
  sub %n, %n, %m
  closure %next, @chain [%y]
  callv %r, %next(%n)
  ret %r
end:
  closure %r, @last [%y]
  ret %r
.end
.func @last [%x: Active<Number>] () -> Number
  .reg %n: Number
  aget %n, %x
  ret %n
.end
.func @main() -> Number
  .reg %x: Active<Number>
  .reg %n: Number
  .reg %m: Number
  .reg %next: fn(Number) -> fn() -> Number
  .reg %r: fn() -> Number
  const %n, 200000
  const %m, 1
  active %x, %m
  closure %next, @chain [%x]
  callv %r, %next(%n)
  const %m, 2
  aset %x, %m
  aset %x, %m
  callv %n, %r()
  ret %n
.end
"
    );
    let program = load(&source).unwrap();
    let result = interpreter::run(&program, &mut Vec::new(), Limits::default());
    assert_eq!(result.unwrap().unwrap().to_string(), "2");
    #[cfg(debug_assertions)]
    assert_eq!(caja_rt::value::live_containers(), 0);
}

#[test]
fn function_types_follow_what_a_caller_may_do() {
    // It takes less than promised, or more.
    let error = |body: &str| load(&source(body)).unwrap_err().message;
    let narrow = "  closure %f, @say []\n  copy %wide, %f\n  ret";
    assert_eq!(
        error(narrow),
        "expected fn(Any) -> Number, found fn(Number) -> Number"
    );
    assert_eq!(
        run("  closure %f, @say []\n  copy %drop, %f\n  const %n, 1\n  callv _, %drop(%n)\n  ret"),
        "say 1\n"
    );
    assert_eq!(
        run("  closure %r, @me [self]\n  ret"
            .replace("%r", "%any")
            .as_str()),
        ""
    );
    assert_eq!(
        run("  closure %f, @say []\n  copy %a, %f\n  check %f, %a, fn(Number) -> Number\n  ret %f"),
        "fn say"
    );
    assert_eq!(
        run("  closure %f, @say []\n  copy %a, %f\n  check %r, %a, fn() -> Number\n  ret %r"),
        "error: expected fn() -> Number, found a function\n    at main (t.caja:20)"
    );
}

#[test]
fn verifier_rejects_wrong_uses_of_functions_and_variables() {
    for (body, message) in [
        ("  closure %f, @none []", "unknown function @none"),
        (
            "  closure %f, @main []",
            "the entry function can't be called",
        ),
        ("  closure %f, @plus []", "@plus captures 1 values, found 0"),
        (
            "  closure %f, @plus [self]",
            "expected Number, found fn(Number) -> Number",
        ),
        (
            "  closure %f, @plus [%n]",
            "%n may be read before it is assigned",
        ),
        (
            "  closure %f, @add []",
            "expected fn(Number) -> Number, found fn(Number, Number)",
        ),
        (
            "  const %n, 1\n  call %n, @plus(%n)",
            "@plus has captures, so it needs a closure",
        ),
        (
            "  const %n, 1\n  tailcall @plus(%n)",
            "@plus has captures, so it needs a closure",
        ),
        ("  callv %n, %f(%n)", "%f may be read before it is assigned"),
        ("  callv %n, %n(%n)", "expected a function, found Number"),
        ("  callv %n, %f()", "expected 1 arguments, found 0"),
        ("  callv _, %f(%n)", "the Number result needs a register"),
        (
            "  callv %n, %drop(%n)",
            "the callee returns nothing; use '_'",
        ),
        ("  cell %n, %n", "expected Cell<...>, found Number"),
        ("  cellget %s, %c", "expected String, found Number"),
        ("  cellset %c, %s", "expected Number, found String"),
        (
            "  cellget %n, %x",
            "expected Cell<...>, found Active<Number>",
        ),
        ("  aget %n, %c", "expected Active<...>, found Cell<Number>"),
        ("  aset %x, %s", "expected Number, found String"),
        ("  react %y, %f [%n]", "expected Active<...>, found Number"),
        ("  react %y, %g [%x]", "doesn't take 1 arguments"),
        ("  react %y, %r []", "doesn't take 0 arguments"),
        ("  copy %a, %c", "expected Any, found Cell<Number>"),
        ("  ret %x", "expected Any, found Active<Number>"),
        (
            "  copy %c, %list",
            "expected Cell<Number>, found Cell<[Number]>",
        ),
        (
            "  .reg %q: [Cell<Number>]",
            "Cell<Number> can't be part of another type",
        ),
        ("  .reg %q: Cell<Number>?", "Cell<Number> can't be nullable"),
        (
            "  .reg %q: fn() -> Active<Any>",
            "a function can't return Active<Any>",
        ),
    ] {
        let error = load(&source(&format!("{body}\n  ret"))).unwrap_err();
        assert!(error.message.contains(message), "{body}: {error}");
    }
    for (function, message) in [
        (
            ".func @f(%c: Cell<Any>) -> Nothing",
            "'c' can't be of type Cell<Any>",
        ),
        (
            ".func @f() -> Cell<Any>",
            "a function can't return Cell<Any>",
        ),
        (
            ".func memo @f() -> Nothing",
            "a memo function must return a value",
        ),
        (
            ".func @f [%a: Any] (%a: Any) -> Nothing",
            "%a is declared twice",
        ),
    ] {
        let source = format!("{}{function}\n  ret\n.end\n", source("  ret"));
        let error = load(&source).unwrap_err();
        assert!(error.message.contains(message), "{function}: {error}");
    }
    let main = format!("{HEADER}.func @main [%a: Any] () -> Nothing\n  ret\n.end\n");
    let error = load(&main).unwrap_err();
    assert_eq!(
        error.message,
        "the entry @main can't have parameters or captures"
    );
}
