//! Keeps a program ready for questions about its domains, for `serve.rs`.

use std::collections::HashSet;
use std::path::PathBuf;
use std::sync::Arc;
use std::sync::atomic::AtomicBool;
use std::time::Duration;

use crate::ask::{self, Question};
use crate::jobs::End;
use crate::json;
use crate::mcp::{self, text};
use crate::program::Program;
use crate::verify;

pub(crate) const DEFAULT_TIMEOUT: Duration = Duration::from_secs(10);

pub(crate) fn parse_timeout(value: &str) -> Result<Duration, String> {
    mcp::parse_timeout(value).ok_or_else(|| {
        let longest = mcp::LONGEST_TIMEOUT;
        format!("--timeout is a number of seconds, at most {longest}, not '{value}'")
    })
}

/// Where the program comes from.
pub(crate) enum Source<'a> {
    /// It comes with its text, since each thread needs a program of its own.
    Program(&'a Program, Arc<str>),
    /// A file that can change. If it holds no IL, its text says why there is
    /// no program.
    File(PathBuf),
}

enum Model<'a> {
    Given(&'a Program),
    Loaded(Box<Program>),
    /// Why nobody can ask anything.
    Broken(String),
}

/// A program that can be asked, and changes with its source.
pub(crate) struct Oracle<'a> {
    source: Source<'a>,
    model: Model<'a>,
    /// The text of the program, or what the file had when it was last read.
    text: Option<Arc<str>>,
    timeout: Duration,
}

impl<'a> Oracle<'a> {
    pub fn new(source: Source<'a>, timeout: Duration) -> Oracle<'a> {
        Oracle {
            source,
            model: Model::Broken(String::new()),
            text: None,
            timeout,
        }
    }

    /// Gets the program if it's another one than before.
    pub fn refresh(&mut self) {
        let model = match &self.source {
            Source::Program(..) if self.text.is_some() => return,
            Source::Program(program, text) => {
                self.text = Some(text.clone());
                Model::Given(program)
            }
            Source::File(path) => {
                let read = std::fs::read_to_string(path);
                let text = read.unwrap_or_else(|e| format!("cannot read the program: {e}"));
                if self.text.as_deref() == Some(&*text) {
                    return;
                }
                let model = load(&text);
                self.text = Some(text.into());
                model
            }
        };
        self.model = model;
    }

    pub fn ask(
        &self,
        question: &Question,
        is_cancelled: &Arc<AtomicBool>,
    ) -> Result<ask::Answer, String> {
        let program = match &self.model {
            Model::Given(program) => program,
            Model::Loaded(program) => &**program,
            Model::Broken(problem) => return Err(problem.clone()),
        };
        let end = End::new(self.timeout, is_cancelled.clone());
        ask::answer(program, question, Some(end)).map_err(|trap| trap.to_string())
    }
}

fn load<'a>(text: &str) -> Model<'a> {
    if !text.starts_with(".il") {
        return Model::Broken(text.trim_end().to_string());
    }
    match verify::load(text) {
        Ok(program) => Model::Loaded(Box::new(program)),
        Err(problem) => Model::Broken(problem.to_string()),
    }
}

/// Reads the arguments of the tools that every program has. The name isn't one
/// of them if it's known already.
pub(crate) fn read_question(
    tool: &str,
    name: Option<String>,
    arguments: &str,
) -> Result<Question, String> {
    let known: &[&str] = match tool {
        "describe" => &[],
        "verify" => &["name", "data"],
        _ => &["name", "count", "seed", "invalid", "breaks"],
    };
    let known = &known[usize::from(name.is_some())..];
    let mut question = Question {
        name,
        ..Question::new(tool)
    };
    let mut seen = HashSet::new();
    for (key, value) in json::raw_fields(arguments).unwrap_or_default() {
        if !known.contains(&key.as_str()) {
            let takes = match known {
                [] => "It takes nothing".to_string(),
                known => format!("It takes {}", known.join(", ")),
            };
            return Err(format!("{tool} has no '{key}'. {takes}"));
        }
        if !seen.insert(key.clone()) {
            return Err(format!("'{key}' appears a second time"));
        }
        let wrong = |wanted: &str| format!("{key}: expected {wanted}, got {value}");
        match key.as_str() {
            "name" => question.name = Some(text(value).ok_or_else(|| wrong("a name"))?),
            "data" => question.data = Some(value.to_string()),
            // The same as leaving it out.
            _ if value == "null" => {}
            "breaks" => question.breaks = Some(text(value).ok_or_else(|| wrong("a name"))?),
            "invalid" => {
                let is_invalid = value.parse();
                question.is_invalid = is_invalid.map_err(|_| wrong("true or false"))?;
            }
            "seed" => question.seed = value.parse().map_err(|_| wrong("a whole number"))?,
            _ => {
                let count = value.parse().ok().filter(|c| ask::COUNTS.contains(c));
                question.count = count.ok_or_else(|| wrong("a number from 1 to 1000"))?;
            }
        }
    }
    if tool != "describe" && question.name.is_none() {
        return Err(format!("{tool} needs a name. describe lists them"));
    }
    if tool == "verify" && question.data.is_none() {
        return Err("verify needs data".to_string());
    }
    Ok(question)
}
