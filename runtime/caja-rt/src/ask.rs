//! Asks a program about its domains, as the command line does. The answers come
//! from the library `@caja/domain`, which the program contains.

use std::ffi::OsString;
use std::io::{self, Read, Write};

use crate::host::Host;
use crate::interpreter::{self, Limits};
use crate::jobs::End;
use crate::json;
use crate::oracle::{self, Source};
use crate::program::Program;
use crate::serve::{self, Origin};
use crate::trap::Trap;
use crate::value::Value;

/// The program failed, or it can't give what was asked for.
/// How many samples one question can ask for.
pub(crate) const COUNTS: std::ops::RangeInclusive<u32> = 1..=1000;

pub(crate) const FAILED: u8 = 1;
/// Wrong usage, unreadable data, or an unknown name.
pub(crate) const NOT_ASKED: u8 = 2;

const USAGE: &str = "\
Ask this program about its domains:
  describe                          what it contains
  verify <concept or rule> <data>   whether data follows the rules
  run <action> <data>               what an action gives
  generate <concept>                sample data
  mcp                               answers agents over MCP, until its input ends
  serve                             answers over HTTP

<data> is JSON, or - to read it from standard input.
  --file <path>     read the data from a file instead
  --json            write the answer as JSON
For generate:
  --count <n>       how many samples (1)
  --seed <n>        where to start (1). The same seed gives the same sample
  --invalid         samples that break a rule
  --breaks <rule>   samples that break this rule
For mcp and serve:
  --timeout <s>     how many seconds a question may take (10)
For serve:
  --port <n>        where to listen (8080)
  --host <address>  who can reach it (127.0.0.1, only this machine). 0.0.0.0 is
                    for everybody, who then need the token in CAJA_ORACLE_TOKEN
  --no-token        let everybody ask without one

The exit code is 0 for an answer, 1 for a failure, 2 for a question that can't
be answered, and 4 for data that breaks a rule.";

/// One of the four questions, and what it is about.
#[derive(Debug, Default, PartialEq, Eq)]
pub struct Question {
    /// `describe`, `verify`, `run` or `generate`.
    pub ask: String,
    pub name: Option<String>,
    /// The JSON to verify, or with the arguments of an action.
    pub data: Option<String>,
    pub count: u32,
    pub seed: i64,
    pub is_invalid: bool,
    pub breaks: Option<String>,
}

impl Question {
    pub fn new(ask: &str) -> Question {
        Question {
            ask: ask.to_string(),
            count: 1,
            seed: 1,
            ..Question::default()
        }
    }

    /// The form that the library reads.
    fn json(&self) -> String {
        let text = |text: &str| json::write(&Value::String(text.into())).unwrap_or_default();
        let optional = |value: &Option<String>| value.as_deref().map_or("null".to_string(), text);
        format!(
            r#"{{"ask":{},"name":{},"data":{},"count":{},"seed":{},"isInvalid":{},"breaks":{}}}"#,
            text(&self.ask),
            optional(&self.name),
            optional(&self.data),
            self.count,
            self.seed,
            self.is_invalid,
            optional(&self.breaks),
        )
    }
}

#[derive(Debug, PartialEq, Eq)]
pub struct Answer {
    /// The exit code of the command.
    pub code: u8,
    /// For people.
    pub text: String,
    /// The same as JSON.
    pub data: String,
}

/// Runs a program and asks it something, until the end if there is one.
pub fn answer(program: &Program, question: &Question, end: Option<End>) -> Result<Answer, Trap> {
    let trap = |message: &str| Trap {
        message: message.to_string(),
        calls: Vec::new(),
    };
    let oracle = program.oracle.ok_or_else(|| trap(NO_DOMAINS))?;
    if let Some(problem) = refusal(program) {
        return Err(trap(&problem));
    }
    let mut output = io::sink();
    let host = Host::new(&mut output);
    let result = interpreter::ask(
        program,
        oracle,
        &question.json(),
        host,
        Limits::default(),
        end,
    )?;
    let Some(Value::Struct(result)) = result else {
        unreachable!("the verifier checks what the oracle returns");
    };
    let [
        Value::Number(code),
        Value::String(text),
        Value::String(data),
    ] = &*result.fields
    else {
        unreachable!("the verifier checks what the oracle returns");
    };
    Ok(Answer {
        code: code.to_string().parse().unwrap_or(FAILED),
        text: text.to_string(),
        data: data.to_string(),
    })
}

pub(crate) const NO_DOMAINS: &str = "this program has no domains, so it can't answer questions";

/// Why nobody can ask the program, if so.
pub(crate) fn refusal(program: &Program) -> Option<String> {
    const SHOWN: usize = 5;
    if program.refusals.is_empty() {
        return None;
    }
    let mut message =
        "this program can't answer questions, because it does more than that:".to_string();
    for refusal in program.refusals.iter().take(SHOWN) {
        let file = &program.files[refusal.file];
        message += &format!("\n  {file}:{} uses {}", refusal.line, refusal.effect);
    }
    if program.refusals.len() > SHOWN {
        message += &format!("\n  and {} more lines", program.refusals.len() - SHOWN);
    }
    Some(message)
}

/// Whether the arguments of a program are a question. One without domains does
/// nothing with its arguments, but a question must not just run it.
pub fn is_question(program: &Program, arguments: &[OsString]) -> bool {
    let is_command = |a: &OsString| {
        a.to_str()
            .is_some_and(|a| ["describe", "verify", "run", "generate", "mcp", "serve"].contains(&a))
    };
    match arguments.first() {
        Some(first) => program.oracle.is_some() || is_command(first),
        None => false,
    }
}

/// Answers a question from the command line, and returns the exit code. The text
/// is that of the program.
pub fn answer_command(program: &Program, text: &str, arguments: Vec<String>) -> u8 {
    if matches!(arguments[0].as_str(), "help" | "--help" | "-h") {
        let _ = writeln!(io::stdout(), "{USAGE}");
        return 0;
    }
    if program.oracle.is_none() {
        eprintln!("error: {NO_DOMAINS}");
        return NOT_ASKED;
    }
    if let Some(problem) = refusal(program) {
        eprintln!("error: {problem}");
        return NOT_ASKED;
    }
    if arguments[0] == "mcp" {
        return oracle::serve(Source::Program(program, text.into()), &arguments[1..]);
    }
    if arguments[0] == "serve" {
        return serve::run(Origin::Text(text.into()), &arguments[1..]);
    }
    let read = read_command(arguments, &mut io::stdin());
    let (question, wants_json) = match read {
        Ok(read) => read,
        Err(problem) => {
            eprintln!("error: {problem}");
            return NOT_ASKED;
        }
    };
    let answer = match answer(program, &question, None) {
        Ok(answer) => answer,
        Err(trap) => {
            eprintln!("{trap}");
            return FAILED;
        }
    };
    // If nobody reads the output any more, that's no failure of the program.
    if wants_json {
        let _ = writeln!(io::stdout(), "{}", answer.data);
    } else if matches!(answer.code, FAILED | NOT_ASKED) {
        eprintln!("error: {}", answer.text);
    } else {
        let _ = writeln!(io::stdout(), "{}", answer.text);
    }
    answer.code
}

/// Reads a command, and whether the answer should be JSON.
fn read_command(arguments: Vec<String>, input: &mut dyn Read) -> Result<(Question, bool), String> {
    let mut arguments = arguments.into_iter();
    let ask = arguments.next().unwrap_or_default();
    let (takes_name, takes_data) = match ask.as_str() {
        "describe" => (false, false),
        "verify" | "run" => (true, true),
        "generate" => (true, false),
        _ => return Err(format!("unknown command '{ask}'\n\n{USAGE}")),
    };
    let mut question = Question::new(&ask);
    let mut wants_json = false;
    let mut only_plain = false;
    while let Some(argument) = arguments.next() {
        let is_option = !only_plain && argument.starts_with("--");
        if !is_option {
            if takes_name && question.name.is_none() {
                question.name = Some(argument);
            } else if takes_data && question.data.is_none() {
                question.data = Some(if argument == "-" {
                    read_text(input).map_err(|e| format!("cannot read standard input: {e}"))?
                } else {
                    argument
                });
            } else {
                return Err(format!("'{ask}' doesn't take '{argument}'"));
            }
            continue;
        }
        let (option, value) = match argument.split_once('=') {
            Some((option, value)) => (option.to_string(), Some(value.to_string())),
            None => (argument, None),
        };
        let has_value = value.is_some();
        let mut value = || {
            let value = value.clone().or_else(|| arguments.next());
            value.ok_or_else(|| format!("{option} needs a value"))
        };
        match (option.as_str(), ask.as_str()) {
            ("--", _) if !has_value => only_plain = true,
            ("--json", _) if !has_value => wants_json = true,
            ("--invalid", "generate") if !has_value => question.is_invalid = true,
            ("--breaks", "generate") => question.breaks = Some(value()?),
            ("--count", "generate") => {
                let count = value()?;
                let number = count.parse().ok();
                question.count = number
                    .filter(|count| COUNTS.contains(count))
                    .ok_or_else(|| format!("--count goes from 1 to 1000, not '{count}'"))?;
            }
            ("--seed", "generate") => {
                let seed = value()?;
                let number = seed.parse();
                question.seed =
                    number.map_err(|_| format!("--seed is no whole number: '{seed}'"))?;
            }
            ("--file", "verify" | "run") => {
                let path = value()?;
                if question.data.is_some() {
                    return Err("give the data only once".to_string());
                }
                let text = std::fs::read_to_string(&path);
                let text = text.map_err(|e| format!("cannot read '{path}': {e}"))?;
                question.data = Some(text);
            }
            _ => return Err(format!("'{ask}' has no option '{option}'\n\n{USAGE}")),
        }
    }
    if takes_name && question.name.is_none() {
        let what = match ask.as_str() {
            "verify" => "a concept or a rule",
            "run" => "an action",
            _ => "a concept",
        };
        return Err(format!(
            "'{ask}' needs the name of {what}. 'describe' lists them"
        ));
    }
    if ask == "verify" && question.data.is_none() {
        return Err(
            "'verify' needs data, as JSON, with --file, or - for standard input".to_string(),
        );
    }
    if ask == "run" {
        // An action can do without arguments.
        question.data.get_or_insert_with(|| "{}".to_string());
    }
    Ok((question, wants_json))
}

fn read_text(input: &mut dyn Read) -> io::Result<String> {
    let mut text = String::new();
    input.read_to_string(&mut text)?;
    Ok(text)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn read(arguments: &[&str]) -> Result<(Question, bool), String> {
        let arguments = arguments.iter().map(|a| a.to_string()).collect();
        read_command(arguments, &mut "from input".as_bytes())
    }

    #[test]
    fn reads_commands() {
        let question = |ask: &str, change: fn(&mut Question)| {
            let mut question = Question::new(ask);
            change(&mut question);
            question
        };
        for (arguments, wanted, wants_json) in [
            (&["describe"][..], question("describe", |_| {}), false),
            (
                &["verify", "A", "{}", "--json"],
                question("verify", |q| {
                    q.name = Some("A".to_string());
                    q.data = Some("{}".to_string());
                }),
                true,
            ),
            (
                &["verify", "--json", "A", "-"],
                question("verify", |q| {
                    q.name = Some("A".to_string());
                    q.data = Some("from input".to_string());
                }),
                true,
            ),
            // A negative number is data, and not an option.
            (
                &["verify", "A", "-5"],
                question("verify", |q| {
                    q.name = Some("A".to_string());
                    q.data = Some("-5".to_string());
                }),
                false,
            ),
            (
                &["run", "a"],
                question("run", |q| {
                    q.name = Some("a".to_string());
                    q.data = Some("{}".to_string());
                }),
                false,
            ),
            (
                &[
                    "generate",
                    "A",
                    "--count=3",
                    "--seed",
                    "-7",
                    "--breaks",
                    "b",
                    "--invalid",
                ],
                question("generate", |q| {
                    q.name = Some("A".to_string());
                    (q.count, q.seed, q.is_invalid) = (3, -7, true);
                    q.breaks = Some("b".to_string());
                }),
                false,
            ),
        ] {
            assert_eq!(read(arguments), Ok((wanted, wants_json)), "{arguments:?}");
        }
    }

    #[test]
    fn refuses_wrong_commands() {
        for (arguments, problem) in [
            (&["delete"][..], "unknown command 'delete'"),
            (&["describe", "A"], "'describe' doesn't take 'A'"),
            (
                &["verify"],
                "'verify' needs the name of a concept or a rule",
            ),
            (&["run"], "'run' needs the name of an action"),
            (&["generate"], "'generate' needs the name of a concept"),
            (&["verify", "A"], "'verify' needs data"),
            (&["verify", "A", "{}", "{}"], "'verify' doesn't take '{}'"),
            (
                &["verify", "A", "{}", "--count", "1"],
                "'verify' has no option '--count'",
            ),
            (
                &["generate", "A", "--count", "0"],
                "--count goes from 1 to 1000, not '0'",
            ),
            (
                &["generate", "A", "--count", "1001"],
                "--count goes from 1 to 1000",
            ),
            (
                &["generate", "A", "--seed", "1.5"],
                "--seed is no whole number: '1.5'",
            ),
            (&["generate", "A", "--seed"], "--seed needs a value"),
            (
                &["generate", "A", "--invalid=1"],
                "'generate' has no option '--invalid'",
            ),
            (
                &["verify", "A", "--file", "/no/file"],
                "cannot read '/no/file'",
            ),
            (
                &["verify", "A", "{}", "--file", "x"],
                "give the data only once",
            ),
        ] {
            let error = read(arguments).unwrap_err();
            assert!(error.starts_with(problem), "{arguments:?}: {error}");
        }
    }

    #[test]
    fn writes_questions() {
        let mut question = Question::new("verify");
        question.data = Some("{\"a\":\n1}".to_string());
        assert_eq!(
            question.json(),
            r#"{"ask":"verify","name":null,"data":"{\"a\":\n1}","count":1,"seed":1,"isInvalid":false,"breaks":null}"#
        );
    }
}
