//! Keeps a program ready for questions about its domains, and offers them to
//! agents. `mcp.rs` has the protocol, and `ask.rs` the questions.
//!
//! One thread reads what the agent sends, and has a changed program ready.
//! Others answer the questions, several at a time.

use std::collections::{HashMap, HashSet};
use std::io::{self, BufRead};
use std::path::{Path, PathBuf};
use std::sync::atomic::AtomicBool;
use std::sync::mpsc::{self, Receiver};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Duration;

use crate::ask::{self, Question};
use crate::jobs::End;
use crate::json;
use crate::mcp::{self, Call, Conversation, field, text, tool};
use crate::program::Program;
use crate::verify;
use crate::workers::{ExitOnPanic, thread_count};

pub(crate) const DEFAULT_TIMEOUT: Duration = Duration::from_secs(10);
pub(crate) const LONGEST_TIMEOUT: f64 = 86_400.0;

/// Where the program comes from.
pub enum Source<'a> {
    /// It comes with its text, since each thread needs a program of its own.
    Program(&'a Program, Arc<str>),
    /// A file that can change. If it holds no IL, its text says why there is
    /// no program.
    File(PathBuf),
}

/// Answers until the input ends, and returns the exit code.
pub fn serve(source: Source, arguments: &[String]) -> u8 {
    let options = read_timeout(arguments).and_then(|timeout| Ok((timeout, thread_count()?)));
    let (timeout, threads) = match options {
        Ok(options) => options,
        Err(problem) => {
            eprintln!("error: {problem}");
            return ask::NOT_ASKED;
        }
    };
    let can_change = matches!(source, Source::File(_));
    let mut conversation = Conversation::new(name_of(&source), can_change);
    let mut oracle = Oracle::new(source, timeout);
    let (questions, waiting) = mpsc::channel();
    let waiting = Arc::new(Mutex::new(waiting));
    let helpers: Vec<_> = (0..threads)
        .map(|_| {
            let waiting = waiting.clone();
            std::thread::spawn(move || answer_questions(&waiting, timeout))
        })
        .collect();
    for line in io::stdin().lock().split(b'\n') {
        let Ok(line) = line else { break };
        // A question is about the program at the time when it came.
        oracle.refresh();
        conversation.offer(oracle.catalog.clone());
        for call in conversation.receive(&String::from_utf8_lossy(&line)) {
            let asked = Asked {
                call,
                text: oracle.text.clone().unwrap_or_default(),
                actions: oracle.actions.clone(),
            };
            // It fails if no thread is left, and then the process ends anyway.
            let _ = questions.send(asked);
        }
    }
    // What was asked before the end still gets its answer.
    drop(questions);
    for helper in helpers {
        let _ = helper.join();
    }
    0
}

/// A question, and what was true when it came.
struct Asked {
    call: Call,
    /// The text of the program.
    text: Arc<str>,
    actions: Arc<HashMap<String, String>>,
}

/// The work of a thread that answers questions.
fn answer_questions(waiting: &Mutex<Receiver<Asked>>, timeout: Duration) {
    let _exit = ExitOnPanic;
    // It never reads the file, as each question has its program.
    let mut oracle = Oracle::new(Source::File(PathBuf::new()), timeout);
    loop {
        // Whoever is free takes the next one.
        let next = waiting.lock();
        let next = next.unwrap_or_else(PoisonError::into_inner).recv();
        let Ok(asked) = next else { return };
        if oracle.text.as_ref() != Some(&asked.text) {
            oracle.model = load(&asked.text);
            oracle.text = Some(asked.text);
        }
        oracle.actions = asked.actions;
        let answer = oracle.call(&asked.call);
        asked.call.reply.send(answer);
    }
}

fn read_timeout(arguments: &[String]) -> Result<Duration, String> {
    let value = match arguments {
        [] => return Ok(DEFAULT_TIMEOUT),
        [option, value] if option == "--timeout" => value,
        [option] if option == "--timeout" => return Err("--timeout needs a value".to_string()),
        [option] if option.starts_with("--timeout=") => &option["--timeout=".len()..],
        [other, ..] => return Err(format!("'mcp' doesn't take '{other}', only --timeout")),
    };
    parse_timeout(value)
}

pub(crate) fn parse_timeout(value: &str) -> Result<Duration, String> {
    let seconds = value.parse().ok();
    let seconds = seconds.filter(|s| (0.001..=LONGEST_TIMEOUT).contains(s));
    seconds.map(Duration::from_secs_f64).ok_or_else(|| {
        format!("--timeout is a number of seconds, at most {LONGEST_TIMEOUT}, not '{value}'")
    })
}

/// What the server calls itself: the name of the main file.
fn name_of(source: &Source) -> String {
    match source {
        Source::Program(program, _) => program_name(program),
        Source::File(path) => stem_of(Some(path)),
    }
}

pub fn program_name(program: &Program) -> String {
    stem_of(program.files.first().map(Path::new))
}

fn stem_of(path: Option<&Path>) -> String {
    let stem = path.and_then(Path::file_stem);
    stem.map_or("caja".to_string(), |stem| {
        stem.to_string_lossy().into_owned()
    })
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
    catalog: Arc<mcp::Catalog>,
    /// The full name of the action behind each tool.
    actions: Arc<HashMap<String, String>>,
    timeout: Duration,
}

impl<'a> Oracle<'a> {
    pub fn new(source: Source<'a>, timeout: Duration) -> Oracle<'a> {
        Oracle {
            source,
            model: Model::Broken(String::new()),
            text: None,
            catalog: Arc::default(),
            actions: Arc::default(),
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
        // Without domains, or with mistakes in them, only the tools for every
        // program are left. They say what is wrong.
        let described = self.ask(&Question::new("describe"), &Arc::default());
        let data = described.ok().filter(|answer| answer.code == 0);
        let is_broken = matches!(self.model, Model::Broken(_));
        let offered = Offered::new(data.as_ref().map_or("{}", |answer| &answer.data));
        self.actions = Arc::new(offered.actions);
        self.catalog = Arc::new(mcp::Catalog {
            names: offered.names,
            // Another one may exist again once the program is repaired.
            is_open: is_broken,
            tools: format!("[{}]", offered.tools.join(",")),
            instructions: offered.instructions,
        });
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

    /// Answers the call of a tool.
    fn call(&self, call: &Call) -> mcp::Answer {
        let name = call.tool.as_str();
        let question = match (name, self.actions.get(name)) {
            ("describe" | "verify" | "generate", _) => read_question(name, None, &call.arguments),
            (_, Some(action)) => Ok(Question {
                name: Some(action.clone()),
                data: Some(call.arguments.clone()),
                ..Question::new("run")
            }),
            _ => Ok(Question::new("describe")),
        };
        let answer = question.and_then(|question| self.ask(&question, &call.reply.is_cancelled));
        // A mistake in the question is an answer too, so that the agent sees it
        // and can ask again.
        let (text, data, is_error) = match answer {
            Ok(answer) if matches!(answer.code, ask::FAILED | ask::NOT_ASKED) => {
                (format!("error: {}", answer.text), Some(answer.data), true)
            }
            Ok(answer) => (answer.text, Some(answer.data), false),
            Err(problem) if problem.starts_with("error: ") => (problem, None, true),
            Err(problem) => (format!("error: {problem}"), None, true),
        };
        mcp::Answer {
            text,
            data,
            is_error,
        }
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

/// Something in a domain, from the answer to `describe`.
struct Part {
    domain: String,
    name: String,
    description: Option<String>,
    /// All of its fields, as they're written.
    raw: String,
}

impl Part {
    fn full_name(&self) -> String {
        format!("{}.{}", self.domain, self.name)
    }

    /// The name that means only this one of them.
    fn shortest_name(&self, all: &[Part]) -> String {
        if all.iter().filter(|other| other.name == self.name).count() == 1 {
            return self.name.clone();
        }
        self.full_name()
    }

    fn field(&self, name: &str) -> &str {
        field(&self.raw, name).unwrap_or("null")
    }
}

/// What a program offers to agents.
#[derive(Default)]
struct Offered {
    /// Each as JSON.
    tools: Vec<String>,
    names: HashMap<String, usize>,
    actions: HashMap<String, String>,
    instructions: String,
}

impl Offered {
    /// Makes the tools out of what `describe` gives.
    fn new(described: &str) -> Offered {
        let domains = field(described, "domains").and_then(json::raw_items);
        let domains = domains.unwrap_or_default();
        let parts = |section: &str| -> Vec<Part> {
            let of_domain = |domain: &&str| {
                let name = field(domain, "name").and_then(text).unwrap_or_default();
                let items = field(domain, section).and_then(json::raw_items);
                let items = items.unwrap_or_default().into_iter();
                let part = |raw: &str| Part {
                    domain: name.clone(),
                    name: field(raw, "name").and_then(text).unwrap_or_default(),
                    description: field(raw, "description").and_then(text),
                    raw: raw.to_string(),
                };
                items.map(part).collect::<Vec<_>>()
            };
            domains.iter().flat_map(of_domain).collect()
        };
        let (concepts, rules, actions) = (parts("concepts"), parts("rules"), parts("actions"));
        // Both can be verified, so a name has to tell them apart too.
        let mut checked = concepts;
        let concept_count = checked.len();
        checked.extend(rules);
        let (concepts, rules) = checked.split_at(concept_count);
        let mut made = concepts.iter().filter(|c| c.field("canGenerate") == "true");

        let names = |parts: &mut dyn Iterator<Item = &Part>, all: &[Part]| {
            let names: Vec<_> = parts.map(|part| part.shortest_name(all)).collect();
            if names.is_empty() {
                return "none".to_string();
            }
            names.join(", ")
        };
        let verify = format!(
            "Checks data against the business rules, and says which it breaks. Give a concept with its data, to check every rule about that concept alone. Or give one rule, with an object that has the rule's parameters. The answer also lists rules that weren't checked.\nConcepts: {}\nRules: {}",
            names(&mut concepts.iter(), &checked),
            names(&mut rules.iter(), &checked),
        );
        let generate = format!(
            "Makes sample data for a concept: valid by the rules, or with 'invalid' or 'breaks' data that breaks them. The same seed gives the same sample.\nConcepts with samples: {}",
            names(&mut made, concepts),
        );
        let tools = vec![
            tool(
                "describe",
                "Lists what this program knows: its domains with their concepts, rules and actions, what they mean, and the JSON Schema of their data. Ask this first.",
                r#"{"type":"object","additionalProperties":false}"#,
                true,
            ),
            tool("verify", &verify, VERIFY_SCHEMA, true),
            tool("generate", &generate, GENERATE_SCHEMA, true),
        ];
        let mut offered = Offered {
            tools,
            ..Offered::default()
        };
        for name in ["describe", "verify", "generate"] {
            offered.names.insert(name.to_string(), offered.names.len());
        }
        for action in &actions {
            let name = offered.tool_name(&action.shortest_name(&actions));
            let description = describe_action(action);
            let schema = action.field("schema");
            offered.tools.push(tool(&name, &description, schema, true));
            offered.names.insert(name.clone(), offered.names.len());
            offered.actions.insert(name, action.full_name());
        }
        offered.instructions = instructions(&domains);
        offered
    }

    /// A name that clients accept, and that no other tool has.
    fn tool_name(&self, action: &str) -> String {
        const LONGEST: usize = 60;
        let allowed = |c: char| if c.is_ascii_alphanumeric() { c } else { '_' };
        let name: String = action.chars().map(allowed).take(LONGEST - 4).collect();
        let name = format!("run_{name}");
        let numbered = (2..).map(|number| format!("{name}_{number}"));
        std::iter::once(name.clone())
            .chain(numbered)
            .find(|name| !self.actions.contains_key(name))
            .unwrap_or_default()
    }
}

const VERIFY_SCHEMA: &str = r#"{"type":"object","properties":{"name":{"type":"string","description":"A concept or a rule"},"data":{"description":"The data itself, not a text with JSON in it"}},"required":["name","data"],"additionalProperties":false}"#;

const GENERATE_SCHEMA: &str = r#"{"type":"object","properties":{"name":{"type":"string","description":"A concept"},"count":{"type":"integer","minimum":1,"maximum":1000,"description":"How many samples, 1 if left out"},"seed":{"type":"integer","description":"Where to start, 1 if left out"},"invalid":{"type":"boolean","description":"Samples that break any rule"},"breaks":{"type":"string","description":"Samples that break this rule"}},"required":["name"],"additionalProperties":false}"#;

fn describe_action(action: &Part) -> String {
    let result = text(action.field("result")).unwrap_or_default();
    let mut description = match &action.description {
        Some(description) => format!("{description}\n"),
        None => String::new(),
    };
    description += &format!(
        "The action {} of {}. Its result is a {result}.",
        action.name, action.domain
    );
    let causes = json::raw_items(action.field("dependsOn")).unwrap_or_default();
    let causes: Vec<_> = causes.into_iter().filter_map(text).collect();
    if !causes.is_empty() {
        let causes = causes.join(", ");
        description += &format!(" It can be another one next time, because it uses: {causes}.");
    }
    description
}

fn instructions(domains: &[&str]) -> String {
    let mut instructions = "This server answers questions about business rules, by running them. Use its tools instead of guessing, start with describe, and say so if the model doesn't cover a question.".to_string();
    for domain in domains {
        let name = field(domain, "name").and_then(text).unwrap_or_default();
        instructions += &match field(domain, "description").and_then(text) {
            Some(description) => format!("\n- {name}: {description}"),
            None => format!("\n- {name}"),
        };
    }
    instructions
}
