//! Tasks, streams and the order they run in.

use std::time::{Duration, Instant};

use caja_rt::interpreter::{self, Limits};
use caja_rt::verify::load;

/// Functions the programs below start, and the registers they use.
const FUNCTIONS: &str = "
.func @say(%s: String) -> String
  sys _, log.info(%s, %s)
  ret %s
.end
.func @quiet(%n: Number) -> Nothing
  ret
.end
.func @same(%n: Number) -> Number
  ret %n
.end
.func @divide(%n: Number) -> Number
  .reg %one: Number
  .loc 0 3
  const %one, 1
  div %n, %one, %n
  ret %n
.end
.func @wait_for(%t: Task<Number>) -> Number
  .reg %n: Number
  .loc 0 5
  result %n, %t
  ret %n
.end
.func @nap(%s: String, %n: Number) -> String
  .reg %d: Duration
  native %d, time.milliseconds(%n)
  sys _, time.sleep(%d)
  sys _, log.info(%s, %n)
  ret %s
.end
.func @count(%s: String, %n: Number) -> Number
  .reg %i: Number
  .reg %one: Number
  .reg %more: Boolean
  const %i, 0
  const %one, 1
again:
  add %i, %i, %one
  lt %more, %i, %n
  brtrue %more, again
  sys _, log.info(%s, %i)
  ret %i
.end
.func @forever(%s: String) -> Nothing
again:
  jmp again
.end
.func @odd(%n: Number) -> Number?
  .reg %two: Number
  .reg %rest: Number
  .reg %b: Boolean
  .reg %none: Number?
  const %two, 2
  mod %rest, %n, %two
  const %two, 1
  eq %b, %rest, %two
  brtrue %b, yes
  const %none, nil
  ret %none
yes:
  ret %n
.end
.func @show [%s: String] (%n: Number) -> Number
  sys _, log.info(%s, %n)
  ret %n
.end
.func @join(%n: Number) -> Number
  .reg %a: Task<Number>
  .reg %b: Task<Number>
  .reg %m: Number
  spawn %a, @same(%n)
  spawn %b, @same(%n)
  result %n, %a
  result %m, %b
  add %n, %n, %m
  ret %n
.end
";

fn source(body: &str) -> String {
    format!(
        ".il 1\n.file 0 \"t.caja\"\n.needs log, time\n.entry @main\n{FUNCTIONS}
.func @main() -> Any
  .reg %n: Number
  .reg %m: Number
  .reg %a: Any
  .reg %b: Boolean
  .reg %s: String
  .reg %s.2: String
  .reg %ns: [Number]
  .reg %t: Task<Number>
  .reg %t.2: Task<Number>
  .reg %u: Task<String>
  .reg %u.2: Task<String>
  .reg %x: Task<Nothing>
  .reg %ts: [Task<Number>]
  .reg %xs: [Task<Nothing>]
  .reg %st: Task<[Number]>
  .reg %f: fn(Number) -> Number
  .reg %g: fn(Number) -> Number
  .reg %o: fn(Number) -> Number?
  .loc 0 20
{body}
.end
"
    )
}

fn run_with(limits: Limits, body: &str) -> String {
    let source = source(body);
    let program = load(&source).unwrap_or_else(|e| panic!("{e}\n{source}"));
    let mut output = Vec::new();
    let result = match interpreter::run(&program, &mut output, limits) {
        Ok(value) => value.map_or(String::new(), |v| v.to_string()),
        Err(trap) => trap.to_string(),
    };
    #[cfg(debug_assertions)]
    assert_eq!(caja_rt::value::live_containers(), 0, "{body}");
    String::from_utf8(output).unwrap().replace("[INFO] ", "") + &result
}

/// What a program prints, then its result or its error.
fn run(body: &str) -> String {
    run_with(Limits::default(), body)
}

#[test]
fn a_task_runs_when_the_current_one_waits() {
    let start = "  const %s, \"a\"\n  const %s.2, \"b\"\n  spawn %u, @say(%s)\n  \
                 spawn %u.2, @say(%s.2)\n  const %s, \"main\"\n  sys _, log.info(%s, %s)\n";
    assert_eq!(
        run(&format!("{start}  result %s, %u.2\n  ret %s")),
        "main main\na a\nb b\nb"
    );
    // A result can be read again, and a task dropped before it ran.
    assert_eq!(
        run(&format!(
            "{start}  result %s, %u\n  result %s, %u\n  wait %u\n  ret %s"
        )),
        "main main\na a\nb b\na"
    );
    assert_eq!(run(&format!("{start}  ret %s")), "main main\nmain");
}

#[test]
fn a_task_can_be_a_value() {
    let start = "  const %n, 4\n  spawn %t, @same(%n)\n  copy %a, %t\n";
    assert_eq!(run(&format!("{start}  ret %a")), "task");
    assert_eq!(
        run(&format!(
            "{start}  check %t.2, %a, Task<Number>\n  result %n, %t.2\n  ret %n"
        )),
        "4"
    );
    assert!(run(&format!("{start}  check %u, %a, Task<String>\n  ret %a")).starts_with("error: "));
    assert_eq!(
        run(&format!(
            "{start}  spawn %t.2, @same(%n)\n  eq %b, %t, %t.2\n  ret %b"
        )),
        "false"
    );
    assert_eq!(
        run(&format!("{start}  native %s, http.toJSON(%a)\n  ret %s"))
            .lines()
            .next(),
        Some("error: a task has no JSON form")
    );
    // A function value can be spawned too, with what it holds.
    assert_eq!(
        run(
            "  const %n, 4\n  const %s, \"held\"\n  closure %f, @show [%s]\n  \
             spawn %t, %f(%n)\n  result %n, %t\n  ret %n"
        ),
        "held 4\n4"
    );
}

#[test]
fn a_long_loop_does_not_keep_others_waiting() {
    assert_eq!(
        run(
            "  const %s, \"long\"\n  const %n, 100000\n  spawn %t, @count(%s, %n)\n  \
             const %s, \"short\"\n  const %n, 10\n  spawn %t.2, @count(%s, %n)\n  \
             wait %t\n  wait %t.2\n  ret %n"
        ),
        "short 10\nlong 100000\n10"
    );
    // One that never ends doesn't keep the program from ending.
    assert_eq!(
        run(
            "  const %s, \"x\"\n  spawn %x, @forever(%s)\n  const %n, 3\n  \
             spawn %t, @same(%n)\n  result %n, %t\n  ret %n"
        ),
        "3"
    );
}

/// Naps end by their length, whatever the order they begin in.
const NAPS: &str = "  const %s, \"late\"\n  const %n, 30\n  spawn %u, @nap(%s, %n)\n  \
    const %s, \"soon\"\n  const %n, 5\n  spawn %u.2, @nap(%s, %n)\n  wait %u\n  wait %u.2\n";

#[test]
fn sleeping_tasks_wake_by_deadline() {
    let started = Instant::now();
    assert_eq!(run(&format!("{NAPS}  ret %n")), "soon 5\nlate 30\n5");
    let passed = started.elapsed();
    assert!(passed >= Duration::from_millis(30), "{passed:?}");
    // Equal deadlines wake in the order the tasks went to sleep, and a nap of
    // no length doesn't wait.
    let naps = |length: &str| {
        format!(
            "  const %n, {length}\n  const %s, \"a\"\n  spawn %u, @nap(%s, %n)\n  \
             const %s, \"b\"\n  spawn %u.2, @nap(%s, %n)\n  wait %u.2\n  wait %u\n  ret %n"
        )
    };
    assert_eq!(run(&naps("0")), "a 0\nb 0\n0");
    assert_eq!(run(&naps("-5")), "a -5\nb -5\n-5");
    assert_eq!(run(&naps("2")), "a 2\nb 2\n2");
}

#[test]
fn a_thousand_runs_are_identical() {
    let body = "  const %s, \"x\"\n  const %n, 1\n  spawn %u, @nap(%s, %n)\n  \
        const %s, \"long\"\n  const %n, 12000\n  spawn %t, @count(%s, %n)\n  \
        const %s, \"other\"\n  const %n, 11000\n  spawn %t.2, @count(%s, %n)\n  \
        const %s, \"one\"\n  closure %f, @show [%s]\n  const %s, \"two\"\n  \
        closure %g, @show [%s]\n  const %n, 1\n  const %m, 2\n  array %ns, [%n, %m, %n]\n  \
        stream %st, %ns, [%f, %g]\n  result %ns, %st\n  wait %t\n  wait %t.2\n  \
        wait %u\n  ret %ns";
    let first = run(body);
    assert_eq!(first.lines().count(), 10, "{first}");
    for _ in 1..1000 {
        assert_eq!(run(body), first);
    }
}

#[test]
fn many_tasks_can_wait() {
    // Every task waits for the one before, and the first for a nap.
    let chain = "  const %n, 0\n  spawn %t, @same(%n)\n  const %n, 100000\n  const %m, 1\nagain:\n  \
        spawn %t, @wait_for(%t)\n  sub %n, %n, %m\n  gt %b, %n, %m\n  brtrue %b, again\n  \
        result %n, %t\n  ret %n";
    assert_eq!(run(chain), "0");
    // They can also be dropped while they wait.
    let dropped = chain.replace("  result %n, %t\n", "");
    assert_eq!(run(&dropped), "1");
    // Many asleep at once.
    let naps = "  const %s, \"nap\"\n  const %n, 100000\n  const %m, 1\nagain:\n  \
        spawn %t, @doze(%n)\n  sub %n, %n, %m\n  gt %b, %n, %m\n  brtrue %b, again\n  \
        result %n, %t\n  ret %n\n.end\n\
        .func @doze(%n: Number) -> Number\n  .reg %d: Duration\n  const %n, 20\n  \
        native %d, time.milliseconds(%n)\n  sys _, time.sleep(%d)\n  ret %n";
    assert_eq!(run(naps), "20");
}

#[test]
fn tasks_count_towards_the_limits() {
    let limits = Limits {
        frames: 100,
        ..Limits::default()
    };
    let spawning = "  const %n, 1\nagain:\n  spawn %t, @same(%n)\n  jmp again";
    assert_eq!(
        run_with(limits, spawning),
        "error: too many tasks\n    at main (t.caja:20)"
    );
    let limits = Limits {
        registers: 100,
        ..Limits::default()
    };
    assert_eq!(
        run_with(limits, spawning),
        "error: too many tasks\n    at main (t.caja:20)"
    );
    // The ones that have ended don't count.
    let limits = Limits {
        frames: 5,
        ..Limits::default()
    };
    let in_turn = "  const %m, 1\n  const %n, 1000\nagain:\n  spawn %x, @quiet(%n)\n  wait %x\n  \
        sub %n, %n, %m\n  gt %b, %n, %m\n  brtrue %b, again\n  ret %n";
    assert_eq!(run_with(limits, in_turn), "1");
}

#[test]
fn a_failure_is_raised_where_the_task_is_waited_for() {
    let failing = "  const %n, 0\n  spawn %t, @divide(%n)\n";
    let direct = "error: division by zero\n    at divide (t.caja:3)\n    at main (t.caja:21)";
    for wait in ["wait %t", "result %n, %t"] {
        assert_eq!(
            run(&format!("{failing}  .loc 0 21\n  {wait}\n  ret %n")),
            direct
        );
    }
    assert_eq!(
        run(&format!(
            "{failing}  spawn %t.2, @wait_for(%t)\n  .loc 0 21\n  wait %t.2\n  ret %n"
        )),
        "error: division by zero\n    at divide (t.caja:3)\n    at wait_for (t.caja:5)\n    \
         at main (t.caja:21)"
    );
}

#[test]
fn a_failure_nobody_waited_for_is_reported_at_the_end() {
    let body = "  const %n, 0\n  spawn %t, @divide(%n)\n  const %n, 5\n  spawn %t.2, @same(%n)\n  \
        result %n, %t.2\n  const %s, \"end\"\n  sys _, log.info(%s, %n)\n  ret %n";
    assert_eq!(
        run(body),
        "end 5\nerror: division by zero\n    at divide (t.caja:3)"
    );
    // This one never got to run.
    assert_eq!(run("  const %n, 0\n  spawn %t, @divide(%n)\n  ret %n"), "0");
}

#[test]
fn streams_keep_the_order_and_overlap_stages() {
    let start = "  const %n, 1\n  const %m, 2\n  array %ns, [%n, %m]\n  const %s, \"one\"\n  \
        closure %f, @show [%s]\n  const %s, \"two\"\n  closure %g, @show [%s]\n";
    assert_eq!(
        run(&format!(
            "{start}  stream %st, %ns, [%f, %g]\n  result %ns, %st\n  ret %ns"
        )),
        "one 1\ntwo 1\none 2\ntwo 2\n[1, 2]"
    );
    let ones = "  const %n, 1\n  const %m, 2\n  array %ns, [%n, %m, %n, %m, %n]\n  \
        closure %o, @odd []\n  closure %f, @join []\n";
    assert_eq!(
        run(&format!(
            "{ones}  stream %st, %ns, [%o, safe %f]\n  result %ns, %st\n  ret %ns"
        )),
        "[2, 2, 2]"
    );
    assert_eq!(
        run(&format!(
            "{ones}  array %ns, []\n  stream %st, %ns, [%f]\n  result %ns, %st\n  ret %ns"
        )),
        "[]"
    );
}

#[test]
fn a_failing_stage_stops_the_stream() {
    let body = "  const %n, 1\n  const %m, 0\n  array %ns, [%n, %m, %n, %n]\n  \
        const %s, \"got\"\n  closure %f, @show [%s]\n  closure %g, @divide []\n  \
        stream %st, %ns, [%f, %g, %f]\n  .loc 0 21\n  result %ns, %st\n  ret %ns";
    let text = run(body);
    assert!(
        text.ends_with(
            "error: division by zero\n    at divide (t.caja:3)\n    at main (t.caja:21)"
        ),
        "{text}"
    );
    assert!(text.lines().count() < 8, "{text}");
}

#[test]
fn tasks_that_wait_for_each_other_trap() {
    let source = "
.il 1
.file 0 \"t.caja\"
.entry @main
.global @t: Task<Number>
.func @look() -> Number
  .reg %t: Task<Number>
  .reg %n: Number
  gload %t, @t
  result %n, %t
  ret %n
.end
.func @main() -> Number
  .reg %t: Task<Number>
  .reg %n: Number
  .loc 0 7
  spawn %t, @look()
  gstore @t, %t
  .loc 0 8
  result %n, %t
  ret %n
.end
";
    let program = load(source.trim_start()).unwrap();
    let trap = interpreter::run(&program, &mut Vec::new(), Limits::default()).unwrap_err();
    assert_eq!(
        trap.to_string(),
        "error: every task is waiting for another\n    at main (t.caja:8)"
    );
}
