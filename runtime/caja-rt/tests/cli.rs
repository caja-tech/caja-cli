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
    assert_eq!(text(&out.stdout), "caja-rt dev (IL 1)\n");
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

const TRACED: &str = r#".il 1
.file 0 "t.caja"
.needs log
.entry @main
.func @main() -> Nothing
.reg %1: Number
.reg %s: Number
.reg %2: String
.loc 0 5
const %1, 2
call %s, @t.half(%1)
.loc 0 6
const %2, "half"
sys _, log.info(%2, %s)
ret
.end
.func @t.half(%x: Number) -> Number
.reg %1: Number
.reg %2: Boolean
.reg %3: Number
.loc 0 1
const %1, 0
eq %2, %x, %1
brtrue %2, zero
.loc 0 2
const %3, 2
div %3, %x, %3
ret %3
zero:
ret %x
.end
"#;

/// Runs `TRACED` with these options, and returns what is on standard error.
fn trace(name: &str, options: &[&str]) -> String {
    let path = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join(name);
    std::fs::write(&path, TRACED).unwrap();
    let mut arguments = options.to_vec();
    arguments.push(path.to_str().unwrap());
    let out = caja_rt(&arguments);
    assert_eq!(text(&out.stdout), "[INFO] half 1\n");
    assert!(out.status.success());
    text(&out.stderr).to_string()
}

#[test]
fn a_trace_can_be_json() {
    assert_eq!(
        trace("json.cajail", &["--trace=json"]),
        r#"{"event":"call","in":"main","file":"t.caja","line":5,"task":0,"depth":0,"function":"t.half","arguments":{"x":"2"}}
{"event":"branch","in":"t.half","file":"t.caja","line":1,"task":0,"depth":1,"condition":"x == 0","result":false}
{"event":"return","in":"t.half","file":"t.caja","line":2,"task":0,"depth":1,"value":"1","from":"x / 2"}
{"event":"assign","in":"main","file":"t.caja","line":5,"task":0,"depth":0,"variable":"s","value":"1","from":"t.half(2)"}
{"event":"builtin","in":"main","file":"t.caja","line":6,"task":0,"depth":0,"function":"log.info","arguments":["\"half\"","1"]}
"#
    );
}

#[test]
fn a_trace_stops_at_its_limit() {
    assert_eq!(
        trace("limit.cajail", &["--trace", "--trace-limit=1"]),
        "t.caja:5     call t.half(x = 2)\n\
         The trace stops here, after 1 events. --trace-limit allows more.\n"
    );
    let json = trace("json_limit.cajail", &["--trace=json", "--trace-limit=0"]);
    assert_eq!(json, "{\"event\":\"cut\",\"after\":0}\n");
    // It ends by itself.
    let exact = trace("exact.cajail", &["--trace", "--trace-limit=5"]);
    assert_eq!(exact.lines().count(), 5, "{exact}");
}

#[test]
fn a_trace_can_be_about_one_function() {
    let want = "t.caja:5     call t.half(x = 2)\n\
                t.caja:1       x == 0 is false\n\
                t.caja:2       return 1  # x / 2\n";
    for name in ["half", "t.half"] {
        let only = format!("--trace-only={name}");
        assert_eq!(trace("only.cajail", &["--trace", &only]), want);
    }
}

#[test]
fn a_trace_can_go_to_a_file() {
    let path = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join("trace.txt");
    let file = format!("--trace-file={}", path.display());
    assert_eq!(trace("to_file.cajail", &["--trace", &file]), "");
    assert_eq!(std::fs::read_to_string(path).unwrap().lines().count(), 5);
}

#[test]
fn wrong_trace_options_stop_the_program() {
    let path = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join("wrong.cajail");
    std::fs::write(&path, TRACED).unwrap();
    for (options, want) in [
        (vec!["--trace=xml"], "unknown trace format 'xml'"),
        (vec!["--trace", "--trace-limit=x"], "no whole number: 'x'"),
        (vec!["--trace", "--trace-only=alf"], "no function 'alf'"),
        (vec!["--trace", "--trace-file=/no/such/f"], "cannot write"),
        (vec!["--trace-only=half"], "need --trace"),
        (vec!["--trace", "--explain"], "either --trace or --explain"),
        (vec!["--tracing"], "unknown option '--tracing'"),
        (vec!["--other"], "unknown option '--other'"),
    ] {
        let mut arguments = options;
        arguments.push(path.to_str().unwrap());
        let out = caja_rt(&arguments);
        assert_eq!(out.status.code(), Some(2));
        assert!(out.stdout.is_empty());
        assert!(text(&out.stderr).contains(want), "{}", text(&out.stderr));
    }
}

#[test]
fn an_explanation_can_be_json() {
    assert_eq!(
        trace("explain.cajail", &["--explain=json"]),
        r#"{"event":"builtin","in":"main","file":"t.caja","line":6,"task":0,"depth":0,"function":"log.info","arguments":["\"half\"","1"],"left_out":0,"because":[{"event":"call","in":"main","file":"t.caja","line":5,"task":0,"depth":0,"function":"t.half","arguments":{"x":"2"}},{"event":"branch","in":"t.half","file":"t.caja","line":1,"task":0,"depth":1,"condition":"x == 0","result":false},{"event":"return","in":"t.half","file":"t.caja","line":2,"task":0,"depth":1,"value":"1","from":"x / 2"},{"event":"assign","in":"main","file":"t.caja","line":5,"task":0,"depth":0,"variable":"s","value":"1","from":"t.half(2)"}]}
"#
    );
}

#[test]
fn explanations_stop_at_their_limit() {
    assert_eq!(
        trace("explain_limit.cajail", &["--explain", "--trace-limit=2"]),
        "The explanations stop here, after 2 events. --trace-limit allows more.\n"
    );
}

/// Counts down from a number by tail calls. Each round has two events.
#[test]
fn a_long_explanation_leaves_out_the_start() {
    let program = r#".il 1
.file 0 "t.caja"
.needs log
.entry @main
.func @main() -> Nothing
.reg %1: Number
.reg %2: Number
.reg %3: String
.loc 0 5
const %1, 60
const %3, "left"
call %2, @t.down(%1)
sys _, log.info(%3, %2)
ret
.end
.func @t.down(%x: Number) -> Number
.reg %1: Number
.reg %2: Boolean
.reg %3: Number
.loc 0 1
const %1, 0
eq %2, %x, %1
brtrue %2, zero
const %3, 1
sub %3, %x, %3
tailcall @t.down(%3)
zero:
ret %x
.end
"#;
    let path = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join("long.cajail");
    std::fs::write(&path, program).unwrap();
    let out = caja_rt(&["--explain", path.to_str().unwrap()]);
    let lines: Vec<_> = text(&out.stderr).lines().collect();
    // 61 calls, 61 decisions and one result.
    assert_eq!(lines.len(), 102);
    assert_eq!(lines[1], "  ... 23 earlier events");
    assert!(lines[101].ends_with("return 0  # x"), "{}", lines[101]);
}

/// A program with an oracle that answers with the question. `before` runs in
/// it first.
fn oracle(directives: &str, before: &str) -> String {
    format!(
        r#".il 1
.file 0 "t.caja"
.needs log, time
.entry @main
.oracle @oracle
{directives}
.type struct t.Answer {{ code: Number, text: String, data: String, notes: String? }}
.func @main() -> Nothing
ret
.end
.func @oracle(%question: String) -> t.Answer
.reg %code: Number
.reg %data: String
.reg %notes: String?
.reg %answer: t.Answer
.reg %now: Instant
sys %now, time.now()
{before}
const %code, 4
const %data, "data"
const %notes, "notes"
struct %answer, t.Answer {{ code: %code, text: %question, data: %data, notes: %notes }}
ret %answer
.end
"#
    )
}

fn ask(name: &str, contents: &str, arguments: &[&str]) -> Output {
    let path = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join(name);
    std::fs::write(&path, contents).unwrap();
    caja_rt(&[&[path.to_str().unwrap()], arguments].concat())
}

#[test]
fn puts_questions_to_the_oracle() {
    let program = oracle("", "");
    let out = ask("oracle.cajail", &program, &["verify", "A", "{}"]);
    assert_eq!(out.status.code(), Some(4), "{}", text(&out.stderr));
    let question = r#"{"ask":"verify","name":"A","data":"{}","count":1,"seed":1,"isInvalid":false,"breaks":null}"#;
    assert_eq!(text(&out.stdout), format!("{question}\n"));
    let out = ask("oracle.cajail", &program, &["verify", "A", "{}", "--json"]);
    assert_eq!(text(&out.stdout), "data\n");
    // Without a question, it's a program like any other.
    let out = ask("oracle.cajail", &program, &[]);
    assert_eq!((out.status.code(), text(&out.stdout)), (Some(0), ""));
}

#[test]
fn refuses_to_do_more_than_answer() {
    // The compiler named the line.
    let program = oracle(".refuse log 0 7", "");
    let out = ask("refused.cajail", &program, &["describe"]);
    assert_eq!(out.status.code(), Some(2));
    assert_eq!(
        text(&out.stderr),
        "error: this program can't answer questions, because it does more than that:\n  t.caja:7 uses log\n"
    );
    // It missed one.
    let program = oracle("", "sys _, log.info(%question, %now)");
    let out = ask("missed.cajail", &program, &["describe"]);
    assert_eq!(out.status.code(), Some(1));
    assert_eq!(text(&out.stdout), "");
    assert!(
        text(&out.stderr).contains("log.info isn't allowed while answering a question"),
        "{}",
        text(&out.stderr)
    );
}

#[test]
fn checks_the_oracle() {
    let program = oracle("", "");
    let wrong = "the oracle @main has to be (String) -> a struct { code: Number, text: String, data: String, notes: String? }";
    for (from, to, message) in [
        (".oracle @oracle", ".oracle @main", wrong),
        (
            ".oracle @oracle",
            ".oracle @other",
            "unknown function @other",
        ),
        (
            ".oracle @oracle",
            ".oracle @oracle\n.oracle @oracle",
            "the oracle is already set",
        ),
        (
            ".oracle @oracle",
            ".oracle @oracle\n.refuse log 3 1",
            "unknown file 3",
        ),
    ] {
        let out = ask(
            "wrong_oracle.cajail",
            &program.replace(from, to),
            &["describe"],
        );
        assert_eq!(out.status.code(), Some(2), "{to}");
        let error = text(&out.stderr);
        assert!(error.contains(message), "{to}: {error}");
    }
}

#[test]
fn a_program_gets_the_files_of_its_options() {
    let folder = PathBuf::from(env!("CARGO_TARGET_TMPDIR"));
    let program = folder.join("options.cajail");
    let data = folder.join("options.txt");
    std::fs::write(&data, "some data").unwrap();
    std::fs::write(
        &program,
        ".il 1\n.file 0 \"t.caja\"\n.needs log, options\n.option \"data\"\n.entry @main\n.func @main() -> Nothing\n\
         .reg %name: String\n.reg %text: String?\n.loc 0 1\nconst %name, \"data\"\nsys %text, options.file(%name)\n\
         sys _, log.info(%name, %text)\nsys _, options.refuse(%name, %name)\nret\n.end\n",
    )
    .unwrap();
    let program = program.to_str().unwrap();
    let data = data.to_str().unwrap();
    let out = caja_rt(&[program, "--data", data]);
    assert_eq!(out.status.code(), Some(1));
    assert_eq!(text(&out.stdout), "[INFO] data some data\n");
    assert_eq!(text(&out.stderr), format!("error: --data {data}: data\n"));

    let out = caja_rt(&[program, "--other", data]);
    assert_eq!(out.status.code(), Some(2));
    assert_eq!(
        text(&out.stderr),
        "error: this program has no option '--other'. There is: --data\n"
    );

    let out = run_file("no_name.cajail", ".il 1\n.option data\n.entry @main\n");
    assert!(text(&out.stderr).contains("the name of an option"));
}

#[test]
fn a_program_leaves_texts_for_the_next_one() {
    let folder = PathBuf::from(env!("CARGO_TARGET_TMPDIR"));
    let kept = folder.join("kept");
    let _ = std::fs::remove_file(&kept);
    let keep = format!("--keep={}", kept.display());
    let run = |end: &str| {
        let program = folder.join("restart.cajail");
        let source = format!(
            ".il 1\n.file 0 \"t.caja\"\n.needs log, restart, shared\n.entry @main\n.func @main() -> Nothing\n\
             .reg %name: String\n.reg %texts: [String]\n.reg %s: Shared<String>\n.reg %old: String\n.loc 0 1\n\
             const %name, \"n\"\nsys %texts, restart.kept(%name)\nsys _, log.info(%name, %texts)\n\
             sys _, restart.keep(%name, %name)\nsys %s, shared.new(%name)\nsys %old, shared.startUpdate(%s)\n\
             sys _, restart.keep(%name, %old)\nsys _, restart.tell(%old)\n{end}\n.end\n"
        );
        std::fs::write(&program, source).unwrap();
        let out = caja_rt(&[&keep, program.to_str().unwrap()]);
        (text(&out.stdout).to_string(), text(&out.stderr).to_string())
    };
    // An update that fails leaves nothing, and says nothing.
    let (stdout, stderr) = run("trap \"no\"");
    assert_eq!(stdout, "[INFO] n []\n");
    assert_eq!(stderr, "error: no\n    at main (t.caja:1)\n");
    let (stdout, stderr) = run("sys _, shared.endUpdate(%s, %old)\nret");
    assert_eq!(
        (stdout.as_str(), stderr.as_str()),
        ("[INFO] n [n]\n", "[watch] n\n")
    );
    let (stdout, _) = run("sys _, shared.endUpdate(%s, %old)\nret");
    assert_eq!(stdout, "[INFO] n [n, n, n]\n");
    let out = caja_rt(&[&keep, "--record=x", "restart.cajail"]);
    assert_eq!(out.status.code(), Some(2));
}
