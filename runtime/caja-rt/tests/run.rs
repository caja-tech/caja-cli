//! Programs written directly in IL: what the verifier must reject, and what
//! only the interpreter can show.

use caja_rt::interpreter::{self, Limits, Trap};
use caja_rt::value::Value;
use caja_rt::verify::load;

const HEADER: &str = ".il 1\n.file 0 \"t.caja\"\n.needs log\n.entry @main\n";

const DEPTH: &str = "
.func @down(%n: Number) -> Number
  .reg %z: Boolean
  .reg %1: Number
  .loc 0 2
  const %1, 0
  eq %z, %n, %1
  brfalse %z, more
  ret %n
more:
  const %1, 1
  sub %1, %n, %1
  .loc 0 3
  call %1, @down(%1)
  ret %1
.end
";

fn run_with(limits: Limits, source: &str) -> (Result<Option<Value>, Trap>, String) {
    let program = load(source).unwrap_or_else(|e| panic!("{e}\n{source}"));
    let mut output = Vec::new();
    let result = interpreter::run(&program, &mut output, limits);
    (result, String::from_utf8(output).unwrap())
}

fn run(functions: &str) -> (Result<Option<Value>, Trap>, String) {
    run_with(Limits::default(), &format!("{HEADER}{functions}"))
}

fn message(functions: &str) -> String {
    run(functions).0.unwrap_err().message
}

/// A program whose entry function has this body.
fn main_with(result: &str, body: &str) -> String {
    format!("{HEADER}.func @main() -> {result}\n{body}\n.end\n")
}

#[test]
fn a_value_stays_small() {
    assert_eq!(size_of::<Value>(), 32);
}

#[test]
fn deep_recursion_works_and_too_deep_recursion_traps() {
    let main = |n: u32| {
        format!(
            "{DEPTH}.func @main() -> Number\n  .reg %n: Number\n  .loc 0 9\n  const %n, {n}\n  \
             call %n, @down(%n)\n  ret %n\n.end\n"
        )
    };
    assert_eq!(run(&main(900_000)).0.unwrap().unwrap().to_string(), "0");

    let trap = run(&main(1_100_000)).0.unwrap_err();
    assert_eq!(trap.message, "too many nested calls");
    assert_eq!(trap.calls.len(), 21);
    assert_eq!(trap.calls[0], "at down (t.caja:3)");
    assert_eq!(trap.calls[10], "... 999980 more calls");
    assert_eq!(trap.calls[20], "at main (t.caja:9)");
}

#[test]
fn tail_calls_can_swap_arguments_and_never_grow() {
    let source = "
.func @swap(%a: Number, %b: Number, %n: Number) -> Number
  .reg %z: Number
  .reg %done: Boolean
  const %z, 0
  eq %done, %n, %z
  brtrue %done, end
  const %z, 1
  sub %n, %n, %z
  tailcall @swap(%b, %a, %n)
end:
  ret %a
.end
.func @main() -> Number
  .reg %a: Number
  .reg %b: Number
  .reg %n: Number
  const %a, 10
  const %b, 20
  const %n, 1001
  call %a, @swap(%a, %b, %n)
  ret %a
.end
";
    let limits = Limits {
        frames: 2,
        ..Limits::default()
    };
    let (result, _) = run_with(limits, &format!("{HEADER}{source}"));
    assert_eq!(result.unwrap().unwrap().to_string(), "20");
}

#[test]
fn errors_name_the_problem() {
    let gload = ".global @g: Number\n.func @main() -> Number\n  .reg %1: Number\n  \
                 gload %1, @g\n  ret %1\n.end\n";
    assert_eq!(message(gload), "'g' is read before it has a value");
    let trap = ".func @main() -> Nothing\n  trap \"stop; \\\"now\\\"\"\n.end\n";
    assert_eq!(message(trap), "stop; \"now\"");
}

#[test]
fn strings_keep_their_escapes() {
    let source = ".func @main() -> String\n  .reg %1: String\n  \
                  const %1, \"a\\n\\t\\\\\\\"\\u{1F600}é;\" ; a comment\n  ret %1\n.end\n";
    let value = run(source).0.unwrap().unwrap();
    assert_eq!(value.to_string(), "a\n\t\\\"\u{1F600}é;");
}

#[test]
fn verifier_rejects_invalid_programs() {
    let number = "  .reg %n: Number\n  .reg %b: Boolean\n  .reg %s: String\n  .reg %a: Any\n";
    let in_main = |body: &str| main_with("Nothing", &format!("{number}{body}"));
    for (source, line, wanted) in [
        ("".to_string(), 1, "must start with '.il'"),
        (".il 2\n".to_string(), 1, "IL version 2 is not supported"),
        (".il 1\n".to_string(), 1, "no '.entry'"),
        (".il 1\n.entry @x\n".to_string(), 2, "unknown function @x"),
        (".il 1\n.bogus\n".to_string(), 2, "unknown directive"),
        (
            ".il 1\n.needs magic\n.entry @x\n".to_string(),
            1,
            "unknown effect",
        ),
        (
            format!("{HEADER}.func @main() -> Nothing\n  ret\n"),
            5,
            "has no '.end'",
        ),
        (
            main_with("Nothing", "  ret\n.end\n.func @main() -> Nothing\n  ret"),
            8,
            "declared twice",
        ),
        (main_with("Nothing", ""), 7, "can run past its end"),
        (in_main("  const %n, 1"), 11, "can run past its end"),
        (in_main("  ret\nend:"), 12, "can run past its end"),
        (in_main("  jmp nowhere"), 10, "unknown label"),
        (in_main("x:\nx:\n  ret"), 11, "declared twice"),
        (in_main("  .reg %n: Number\n  ret"), 10, "declared twice"),
        (in_main("  const %x, 1\n  ret"), 10, "unknown register %x"),
        (
            in_main("  const %n, \"1\"\n  ret"),
            10,
            "expected Number, found String",
        ),
        (in_main("  const %n, 1.2.3\n  ret"), 10, "invalid number"),
        (in_main("  const %s, \"abc\n  ret"), 10, "no closing quote"),
        (in_main("  const %s, \"\\q\"\n  ret"), 10, "invalid escape"),
        (
            in_main("  const %s, \"\\u{D800}\"\n  ret"),
            10,
            "invalid \\u escape",
        ),
        (
            in_main("  const %n, 1 2\n  ret"),
            10,
            "expected the end of the line",
        ),
        (
            in_main("  add %n, %n\n  ret"),
            10,
            "unknown instruction 'add' or wrong operands",
        ),
        (
            in_main("  lt %b, %n, %s\n  ret"),
            10,
            "expected Number, found String",
        ),
        (
            in_main("  lt %b, %s, %n\n  ret"),
            10,
            "expected String, found Number",
        ),
        (
            in_main("  ge %b, %b, %b\n  ret"),
            10,
            "expected Number, found Boolean",
        ),
        (
            in_main("  neg %n, %n\n  ret"),
            10,
            "%n may be read before it is assigned",
        ),
        (
            in_main("  const %a, 1\n  copy %n, %a\n  ret"),
            11,
            "expected Number, found Any",
        ),
        (in_main("  ret %n"), 10, "returns nothing"),
        (
            main_with("Nothing", "  ret\n.end\n.func @f() -> Number\n  ret"),
            9,
            "must return Number",
        ),
        (
            in_main("  call _, @nope()\n  ret"),
            10,
            "unknown function @nope",
        ),
        (
            in_main("  call _, @f(%n)\n  ret\n.end\n.func @f() -> Nothing\n  ret"),
            10,
            "expected 0 arguments, found 1",
        ),
        (
            in_main("  call %n, @f()\n  ret\n.end\n.func @f() -> Nothing\n  ret"),
            10,
            "use '_'",
        ),
        (in_main("  call _, @main()\n  ret"), 10, "can't be called"),
        (
            in_main("  sys _, log.shout(%s, %a)\n  ret"),
            10,
            "unknown built-in 'log.shout'",
        ),
        (
            in_main("  native %n, log.info(%s, %a)\n  ret"),
            10,
            "'log.info' is a system call; use 'sys'",
        ),
        (
            in_main("  sys %n, math.abs(%n)\n  ret"),
            10,
            "'math.abs' isn't a system call; use 'native'",
        ),
        (
            in_main("  native %n, cast.to(%a, %a)\n  ret"),
            10,
            "wrong arguments for 'cast.to'",
        ),
        (
            in_main("  const %a, date\"2026-02-30\"\n  ret"),
            10,
            "invalid date '2026-02-30'",
        ),
        (
            in_main("  const %n, date\"2026-02-28\"\n  ret"),
            10,
            "expected Number, found Date",
        ),
        (in_main("  .loc 3 1\n  ret"), 10, "file 3 is not declared"),
        (
            in_main("  wait %n\n  ret"),
            10,
            "expected Task<...>, found Number",
        ),
        (
            in_main("  spawn %n, @main()\n  ret"),
            10,
            "the entry function can't be called",
        ),
        (
            in_main("  spawn %n, %s()\n  ret"),
            10,
            "expected a function, found String",
        ),
        (
            in_main("  stream %a, %n, [%n]\n  ret"),
            10,
            "expected an array, found Number",
        ),
        (
            in_main("  array %a, [%n]\n  ret").replace("%a: Any", "%a: Task<Cell<Number>>"),
            9,
            "can't be part of another type",
        ),
        (in_main("  gload %n, @g\n  ret"), 10, "unknown global"),
        (
            in_main("  const %s, \"\"\n  sys _, log.info(%s, %s)\n  ret")
                .replace(".needs log\n", ""),
            10,
            "needs '.needs log'",
        ),
    ] {
        let error = load(&source).expect_err(&source);
        assert!(
            error.message.contains(wanted),
            "{error}, wanted {wanted:?}\n{source}"
        );
        assert_eq!(error.line, line, "{error}\n{source}");
    }
}

#[test]
fn assignment_is_checked_on_every_path() {
    let program = |skipped: &str| {
        main_with(
            "Number",
            &format!(
                "  .reg %c: Boolean\n  .reg %n: Number\n  const %c, true\n  brtrue %c, set\n\
                 {skipped}  jmp end\nset:\n  const %n, 1\nend:\n  ret %n"
            ),
        )
    };
    assert!(
        load(&program(""))
            .unwrap_err()
            .message
            .contains("%n may be read")
    );
    load(&program("  const %n, 2\n")).unwrap();

    // The loop's second round reaches `top` the same way as the first.
    let looped = main_with(
        "Nothing",
        "  .reg %c: Boolean\n  .reg %n: Number\n  const %c, true\ntop:\n  brtrue %c, skip\n  \
         neg %n, %n\nskip:\n  const %n, 1\n  jmp top",
    );
    assert!(
        load(&looped)
            .unwrap_err()
            .message
            .contains("%n may be read")
    );
}

/// Damages valid files in random ways. Whatever comes out must be rejected
/// with an error or run to an end; nothing may panic.
#[test]
fn malformed_files_never_panic() {
    let main = "
.type struct t.Item { name: String, sizes: [Number], next: t.Item? }
.type struct t.Other { counts: map[String]Number }
.type union t.Any = t.Item | t.Other
.global @rate: Number
.func @data(%n: Number, %s: String) -> String
  .reg %sizes: [Number]
  .reg %item: t.Item
  .reg %item.2: t.Item?
  .reg %any: t.Any
  .reg %other: t.Other
  .reg %counts: map[String]Number
  .reg %b: Boolean
  array %sizes, [%n, %n]
  const %item.2, nil
  struct %item, t.Item { name: %s, sizes: %sizes, next: %item.2 }
  copy %item.2, %item
  set %item.next, %item.2
  const %n, 1
  set %item.next.sizes[%n], %n
  get %n, %item.next.sizes[%n]
  get %item.2, %item.next
  brnil %item.2, end
  copy %any, %item
  is %b, %any, t.Item
  check %item, %any, t.Item
  map %counts, { %s: %n }
  struct %other, t.Other { counts: %counts }
  set %other.counts[%s], %n
  native %counts, map.delete(%counts, %s)
  native %sizes, map.values(%counts)
  native %sizes, array.push(%sizes, %n)
  native %n, array.len(%sizes)
end:
  text %s, %item
  ret %s
.end
.func memo @twice [%c: Cell<Number>, %me: fn(Number) -> Number] (%n: Number) -> Number
  .reg %m: Number
  .reg %x: Active<Number>
  .reg %y: Active<Number>
  cellget %m, %c
  cellset %c, %m
  add %n, %n, %m
  active %x, %n
  react %y, %me [%x]
  aset %x, %m
  aget %n, %y
  tailcall @twice(%n)
.end
.func @once [%c: Cell<Number>] (%n: Number) -> Number
  ret %n
.end
.func @once.2(%n: Number) -> Number
  ret %n
.end
.func @perhaps(%n: Number) -> Number?
  .reg %m: Number?
  const %m, nil
  ret %m
.end
.func @main() -> Any
  .reg %n: Number
  .reg %s: String
  .reg %b: Boolean
  .reg %a: Any
  .reg %c: Cell<Number>
  .reg %f: fn(Number) -> Number
  .reg %g: fn(Number) -> Number?
  .reg %t: Task<Number>
  .reg %t.2: Task<Nothing>
  .reg %st: Task<[Number]>
  .reg %ns: [Number]
  .loc 0 9
  closure %g, @perhaps []
  const %n, 2
  cell %c, %n
  closure %f, @twice [%c, self]
  closure %f, @once [%c]
  callv %n, %f(%n)
  copy %a, %f
  check %f, %a, fn(Number) -> Number
  const %n, 3.5
  gstore @rate, %n
  const %n, 4
  call %n, @down(%n)
  const %s, \"key\"
  call %s, @data(%n, %s)
  gload %n, @rate
  const %s, \"text \\u{41}\"
  text %s, %n
  concat %s, %s, %s
  const %b, true
  xor %b, %b, %b
  brtrue %b, other
  div %n, %n, %n
  pow %n, %n, %n
other:
  copy %a, %b
  sys _, log.warn(%s, %a)
  const %a, date\"2026-12-28\"
  native %s, http.toJSON(%a)
  native %n, cast.to(%s, %n)
  native %s, string.format(%s, %n)
  array %ns, [%n, %n]
  spawn %t, @once.2(%n)
  spawn %t.2, %f(%n)
  wait %t.2
  result %n, %t
  stream %st, %ns, [%f, %g, safe %f]
  result %ns, %st
  copy %a, %t
  check %t, %a, Task<Number>
  tailcall @last(%n, %s)
.end
.func @last(%n: Number, %s: String) -> Any
  .reg %b: Boolean
  gt %b, %n, %n
  not %b, %b
  brfalse %b, end
  ret %s
end:
  trap \"end\"
.end
";
    let original = format!("{HEADER}{DEPTH}{main}");
    load(&original).unwrap();
    let words: Vec<&str> = original.split_whitespace().collect();
    let lines: Vec<&str> = original.lines().collect();

    let mut state = 0x9E37_79B9_7F4A_7C15_u64;
    let mut random = |limit: usize| {
        state ^= state << 13;
        state ^= state >> 7;
        state ^= state << 17;
        (state % limit as u64) as usize
    };
    // Few enough that a loop that doubles a string stays small.
    let limits = Limits {
        frames: 50,
        transfers: 20,
        ..Limits::default()
    };
    let mut accepted = 0;
    for _ in 0..40_000 {
        let mut damaged: Vec<String> = lines.iter().map(|l| l.to_string()).collect();
        for _ in 0..=random(3) {
            let at = random(damaged.len());
            match random(6) {
                0 => {
                    damaged.remove(at);
                }
                1 => damaged.insert(at, lines[random(lines.len())].to_string()),
                2 => {
                    let other = random(damaged.len());
                    damaged.swap(at, other);
                }
                3 => {
                    let mut parts: Vec<&str> = damaged[at].split(' ').collect();
                    let part = random(parts.len());
                    parts[part] = words[random(words.len())];
                    damaged[at] = parts.join(" ");
                }
                4 => {
                    let mut chars: Vec<char> = damaged[at].chars().collect();
                    let symbols = [
                        '%', '@', '"', '\\', '(', ')', ',', ':', '-', '.', '0', 'é', '\0', '[',
                        ']', '{', '}', '?', '|', '=',
                    ];
                    let position = random(chars.len() + 1);
                    chars.insert(position, symbols[random(symbols.len())]);
                    damaged[at] = chars.into_iter().collect();
                }
                _ => {
                    let keep = random(damaged[at].chars().count() + 1);
                    damaged[at] = damaged[at].chars().take(keep).collect();
                }
            }
        }
        if let Ok(program) = load(&damaged.join("\n")) {
            accepted += 1;
            let _ = interpreter::run(&program, &mut Vec::new(), limits);
        }
    }
    // Otherwise the test would only cover the reader.
    assert!(accepted > 2_000, "only {accepted} programs ran");
}
