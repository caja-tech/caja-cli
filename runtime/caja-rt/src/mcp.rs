//! Lets agents ask a program about its domains, over MCP on standard input and
//! output. Everything about the protocol is here; `ask.rs` has the questions.
//!
//! The current version has no handshake: each request says which version it
//! uses. Clients of older versions start with `initialize`, and leave it out
//! afterwards.
//!
//! On standard input, one thread keeps the conversation: the handshake, the
//! tools and changes of the program. Others answer the questions, several at a
//! time.

use std::collections::{HashMap, HashSet};
use std::io::{self, BufRead, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{self, Receiver};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Duration;

use crate::ask::{self, Question};
use crate::host::End;
use crate::http::{Headers, header};
use crate::json;
use crate::program::Program;
use crate::value::Value;
use crate::workers::{ExitOnPanic, thread_count};
use crate::{VERSION, verify};

const CURRENT: &str = "2026-07-28";
/// The versions with a handshake, latest first.
const OLDER: [&str; 4] = ["2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"];

const PARSE_ERROR: i32 = -32700;
const INVALID_REQUEST: i32 = -32600;
const UNKNOWN_METHOD: i32 = -32601;
const INVALID_PARAMS: i32 = -32602;
const HEADER_MISMATCH: i32 = -32020;
const UNSUPPORTED_VERSION: i32 = -32022;

const VERSION_KEY: &str = "io.modelcontextprotocol/protocolVersion";

pub(crate) const DEFAULT_TIMEOUT: Duration = Duration::from_secs(10);
const LONGEST_TIMEOUT: f64 = 86_400.0;

/// An executable never changes, so its tools can be kept for an hour.
const FIXED_FOR: u32 = 3_600_000;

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
    let mut server = Server::new(source, timeout);
    let requests = Requests::default();
    let (sender, lines) = mpsc::channel();
    let reader = requests.clone();
    // It reads ahead, to notice that a request is cancelled.
    std::thread::spawn(move || {
        for line in io::stdin().lock().split(b'\n') {
            let Ok(line) = line else { return };
            let line = String::from_utf8_lossy(&line).into_owned();
            if line.trim().is_empty() || reader.cancel(&line) {
                continue;
            }
            let is_cancelled = reader.add(&line);
            if sender.send((line, is_cancelled)).is_err() {
                return;
            }
        }
    });
    let (questions, waiting) = mpsc::channel();
    let waiting = Arc::new(Mutex::new(waiting));
    let helpers: Vec<_> = (0..threads)
        .map(|_| {
            let helper = Helper {
                name: server.name.clone(),
                timeout,
                waiting: waiting.clone(),
                requests: requests.clone(),
            };
            std::thread::spawn(move || helper.run())
        })
        .collect();
    for (line, is_cancelled) in lines {
        if let Some(question) = server.receive(line, &is_cancelled) {
            // It fails if no thread is left, and then the process ends anyway.
            let _ = questions.send(question);
        } else {
            requests.remove(&is_cancelled);
        }
    }
    // What was asked before the end still gets its answer.
    drop(questions);
    for helper in helpers {
        let _ = helper.join();
    }
    0
}

/// Writes one line, never inside of another one.
fn write(line: &str) {
    let mut output = io::stdout().lock();
    let written = writeln!(output, "{line}").and_then(|()| output.flush());
    if written.is_err() {
        // The client is gone.
        std::process::exit(0);
    }
}

/// A message with questions, and what was true when it came.
struct Asked {
    message: String,
    is_cancelled: Arc<AtomicBool>,
    /// The text of the program. A change doesn't matter to earlier questions.
    text: Arc<str>,
    catalog: Arc<Catalog>,
    older: Option<&'static str>,
}

/// A thread that answers questions.
struct Helper {
    name: String,
    timeout: Duration,
    waiting: Arc<Mutex<Receiver<Asked>>>,
    requests: Requests,
}

impl Helper {
    fn run(self) {
        let _exit = ExitOnPanic;
        let mut server = Server {
            name: self.name,
            // It never reads the file, as each question has its program.
            source: Source::File(PathBuf::new()),
            model: Model::Broken(String::new()),
            text: None,
            catalog: Arc::default(),
            timeout: self.timeout,
            older: None,
            can_tell: false,
        };
        loop {
            // Whoever is free takes the next one.
            let next = self.waiting.lock();
            let next = next.unwrap_or_else(PoisonError::into_inner).recv();
            let Ok(asked) = next else { return };
            if server.text.as_ref() != Some(&asked.text) {
                server.model = load(&asked.text);
                server.text = Some(asked.text);
            }
            server.catalog = asked.catalog;
            server.older = asked.older;
            let reply = server.answer_message(&asked.message, &asked.is_cancelled);
            self.requests.remove(&asked.is_cancelled);
            if let Some(reply) = reply {
                write(&reply.text);
            }
        }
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
    let path = match source {
        Source::Program(program, _) => program.files.first().map(|file| Path::new(&**file)),
        Source::File(path) => Some(path.as_path()),
    };
    let stem = path.and_then(Path::file_stem);
    stem.map_or("caja".to_string(), |stem| {
        stem.to_string_lossy().into_owned()
    })
}

/// The requests that have no answer yet, with what cancels each.
#[derive(Clone, Default)]
struct Requests(Arc<Mutex<HashMap<String, Arc<AtomicBool>>>>);

impl Requests {
    fn add(&self, line: &str) -> Arc<AtomicBool> {
        let is_cancelled = Arc::new(AtomicBool::new(false));
        if let Some(id) = field(line, "id") {
            let mut waiting = self.0.lock().unwrap_or_else(PoisonError::into_inner);
            waiting.insert(id.to_string(), is_cancelled.clone());
        }
        is_cancelled
    }

    fn remove(&self, done: &Arc<AtomicBool>) {
        let mut waiting = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        waiting.retain(|_, is_cancelled| !Arc::ptr_eq(is_cancelled, done));
    }

    /// Cancels a request if this message says so.
    fn cancel(&self, line: &str) -> bool {
        // Most lines aren't, and long ones take time to read.
        if !line.contains("notifications/cancelled") || json::parse_any(line).is_err() {
            return false;
        }
        if field(line, "method").and_then(text).as_deref() != Some("notifications/cancelled") {
            return false;
        }
        let id = field(line, "params").and_then(|params| field(params, "requestId"));
        let waiting = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some(is_cancelled) = id.and_then(|id| waiting.get(id)) {
            is_cancelled.store(true, Ordering::Relaxed);
        }
        true
    }
}

/// One field of an object, as it's written. The last one counts if there are
/// several.
fn field<'a>(object: &'a str, name: &str) -> Option<&'a str> {
    let fields = json::raw_fields(object)?;
    let found = fields.into_iter().rev().find(|(key, _)| key == name);
    found.map(|(_, value)| value)
}

/// The text of a JSON string, or `None` for anything else.
fn text(value: &str) -> Option<String> {
    match json::parse_any(value) {
        Ok(Value::String(text)) => Some(text.to_string()),
        _ => None,
    }
}

pub(crate) fn quote(text: &str) -> String {
    let mut quoted = String::new();
    json::write_string(&mut quoted, text);
    quoted
}

enum Model<'a> {
    Given(&'a Program),
    Loaded(Box<Program>),
    /// Why nobody can ask anything.
    Broken(String),
}

/// Answers messages of the protocol, and questions.
pub(crate) struct Server<'a> {
    name: String,
    source: Source<'a>,
    model: Model<'a>,
    /// The text of the program, or what the file had when it was last read.
    text: Option<Arc<str>>,
    catalog: Arc<Catalog>,
    timeout: Duration,
    /// The version of a client that started with a handshake.
    older: Option<&'static str>,
    /// Whether the client can hear about new tools before it asks.
    can_tell: bool,
}

/// The answer to a message.
pub(crate) struct Reply {
    /// For HTTP.
    pub status: u16,
    pub text: String,
}

/// What the tools offer.
#[derive(Default)]
struct Catalog {
    /// The list of tools as JSON.
    tools: String,
    /// The full name of the action behind each tool.
    actions: HashMap<String, String>,
    instructions: String,
}

/// An error of the protocol, not of a question.
struct Refused {
    code: i32,
    message: String,
    data: Option<String>,
    status: u16,
}

impl Refused {
    fn new(code: i32, message: impl Into<String>) -> Refused {
        Refused {
            code,
            message: message.into(),
            data: None,
            status: 200,
        }
    }

    /// With another status for HTTP than that of an answer.
    fn with_status(self, status: u16) -> Refused {
        Refused { status, ..self }
    }

    fn reply(&self, id: &str) -> Reply {
        Reply {
            status: self.status,
            text: error(id, self),
        }
    }
}

impl<'a> Server<'a> {
    pub fn new(source: Source<'a>, timeout: Duration) -> Server<'a> {
        Server {
            name: name_of(&source),
            model: Model::Broken(String::new()),
            text: None,
            catalog: Arc::default(),
            can_tell: matches!(source, Source::File(_)),
            source,
            timeout,
            older: None,
        }
    }

    /// Answers a message that came over HTTP, where each stands alone. `None`
    /// if it needs no answer.
    pub fn receive_http(&mut self, body: &str, headers: &Headers) -> Option<Reply> {
        self.can_tell = false;
        self.refresh();
        if let Err(problem) = json::parse_any(body) {
            let refused = Refused::new(PARSE_ERROR, problem).with_status(400);
            return Some(refused.reply("null"));
        }
        match self.check_headers(body, headers) {
            Ok(older) => self.older = older,
            Err(refused) => {
                let id = field(body, "id").unwrap_or("null");
                return Some(refused.with_status(400).reply(id));
            }
        }
        self.answer_message(body, &Arc::default())
    }

    /// Finds the version of a request over HTTP, `None` for the current one.
    /// That has headers with a part of the body, for whatever is between the
    /// client and this server. They must not say something else.
    fn check_headers(
        &self,
        body: &str,
        headers: &Headers,
    ) -> Result<Option<&'static str>, Refused> {
        let params = field(body, "params").unwrap_or("{}");
        let in_body = field(params, "_meta")
            .and_then(|meta| field(meta, VERSION_KEY))
            .and_then(text);
        let given = header(headers, "MCP-Protocol-Version");
        if in_body.is_none() && given != Some(CURRENT) {
            // Clients of the oldest version with HTTP don't send any.
            let version = given.unwrap_or("2025-03-26");
            let known = OLDER.into_iter().find(|older| *older == version);
            return known.map(Some).ok_or_else(|| unsupported(&quote(version)));
        }
        let method = field(body, "method").and_then(text);
        let name = match method.as_deref() {
            Some("tools/call") => field(params, "name").and_then(text),
            _ => None,
        };
        // Without a version in the body, there is a better message later.
        let version = in_body.or_else(|| Some(CURRENT.to_string()));
        for (key, wanted) in [
            ("MCP-Protocol-Version", version),
            ("Mcp-Method", method),
            // Names of tools never need the encoding for special characters,
            // so an encoded one is unknown anyway.
            ("Mcp-Name", name),
        ] {
            if let Some(wanted) = wanted
                && header(headers, key) != Some(&wanted)
            {
                let message = format!("the header {key} has to be '{wanted}', like in the body");
                return Err(Refused::new(HEADER_MISMATCH, message));
            }
        }
        Ok(None)
    }

    /// Handles a line, or returns it if it has questions, which take longer.
    fn receive(&mut self, line: String, is_cancelled: &Arc<AtomicBool>) -> Option<Asked> {
        let has_changed = self.refresh();
        // Clients of the current version look again, because of `ttlMs`.
        if has_changed && self.older.is_some() {
            let method = "notifications/tools/list_changed";
            write(&format!(r#"{{"jsonrpc":"2.0","method":"{method}"}}"#));
        }
        let reply = if let Err(problem) = json::parse_any(&line) {
            Some(Refused::new(PARSE_ERROR, problem).reply("null"))
        } else if json::raw_items(&line).is_some()
            || field(&line, "method").and_then(text).as_deref() == Some("tools/call")
        {
            return Some(Asked {
                message: line,
                is_cancelled: is_cancelled.clone(),
                text: self.text.clone().unwrap_or_default(),
                catalog: self.catalog.clone(),
                older: self.older,
            });
        } else {
            self.answer_message(&line, is_cancelled)
        };
        if let Some(reply) = reply {
            write(&reply.text);
        }
        None
    }

    /// Answers valid JSON.
    fn answer_message(&mut self, message: &str, is_cancelled: &Arc<AtomicBool>) -> Option<Reply> {
        match json::raw_items(message) {
            Some(items) => self.receive_batch(&items, is_cancelled),
            None => self.receive_one(message, is_cancelled),
        }
    }

    /// Only the version 2025-03-26 has several messages in one.
    fn receive_batch(&mut self, items: &[&str], is_cancelled: &Arc<AtomicBool>) -> Option<Reply> {
        if self.older != Some("2025-03-26") || items.is_empty() {
            let refused = Refused::new(INVALID_REQUEST, "send one message at a time");
            return Some(refused.with_status(400).reply("null"));
        }
        let answers = items
            .iter()
            .filter_map(|item| self.receive_one(item, is_cancelled));
        let answers: Vec<_> = answers.map(|reply| reply.text).collect();
        (!answers.is_empty()).then(|| Reply {
            status: 200,
            text: format!("[{}]", answers.join(",")),
        })
    }

    fn receive_one(&mut self, message: &str, is_cancelled: &Arc<AtomicBool>) -> Option<Reply> {
        let method = field(message, "method").and_then(text);
        let id = field(message, "id");
        let is_id = |id: &str| {
            let is_number = id.strip_prefix('-').unwrap_or(id);
            id.starts_with('"') || is_number.bytes().all(|c| c.is_ascii_digit())
        };
        let (Some(method), true) = (method, id.is_none_or(is_id)) else {
            // Nobody asked for anything, so this is no answer to a question.
            let mut answers = ["result", "error"].iter();
            let is_answer = answers.any(|key| field(message, key).is_some());
            let refused = Refused::new(INVALID_REQUEST, "this isn't a request");
            return (!is_answer).then(|| refused.with_status(400).reply("null"));
        };
        // Notifications get no answer. `caja ask` sends one after each change
        // of the file, so that the client hears about new tools at once.
        let id = id?;
        let params = field(message, "params").unwrap_or("{}");
        let answer = match self.handle(&method, params, is_cancelled) {
            Ok(result) => Reply {
                status: 200,
                text: format!(r#"{{"jsonrpc":"2.0","id":{id},"result":{{{result}}}}}"#),
            },
            // Clients of older versions take another status for a problem of
            // the connection.
            Err(refused) if self.older.is_some() => refused.with_status(200).reply(id),
            Err(refused) => refused.reply(id),
        };
        // A client doesn't expect an answer to what it has cancelled.
        (!is_cancelled.load(Ordering::Relaxed)).then_some(answer)
    }

    /// Returns the fields of the result.
    fn handle(
        &mut self,
        method: &str,
        params: &str,
        is_cancelled: &Arc<AtomicBool>,
    ) -> Result<String, Refused> {
        let is_current = self.check_version(method, params)?;
        let fields = match method {
            "initialize" => return Ok(self.initialize(params)),
            "ping" if !is_current => return Ok(String::new()),
            "server/discover" if is_current => format!(
                r#""supportedVersions":{},"capabilities":{{"tools":{{}}}},"instructions":{},{}"#,
                versions(),
                quote(&self.catalog.instructions),
                self.lifetime(),
            ),
            "tools/list" if field(params, "cursor").is_some() => {
                return Err(Refused::new(INVALID_PARAMS, "Invalid cursor"));
            }
            "tools/list" if is_current => {
                format!(r#""tools":{},{}"#, self.catalog.tools, self.lifetime())
            }
            "tools/list" => format!(r#""tools":{}"#, self.catalog.tools),
            "tools/call" => self.call(params, is_cancelled)?,
            _ => {
                let message = format!("unknown method '{method}'");
                return Err(Refused::new(UNKNOWN_METHOD, message).with_status(404));
            }
        };
        if !is_current {
            return Ok(fields);
        }
        let info = self.info();
        Ok(format!(
            r#""resultType":"complete",{fields},"_meta":{{"io.modelcontextprotocol/serverInfo":{info}}}"#
        ))
    }

    /// Whether a request uses the current version, and not an older one.
    fn check_version(&self, method: &str, params: &str) -> Result<bool, Refused> {
        let meta = field(params, "_meta").unwrap_or("{}");
        let Some(version) = field(meta, VERSION_KEY) else {
            // Only `server/discover` is never a part of an older version.
            let is_older = self.older.is_some() || matches!(method, "initialize" | "ping");
            if is_older && method != "server/discover" {
                return Ok(false);
            }
            let message = "_meta needs io.modelcontextprotocol/protocolVersion, or start with initialize for an older version";
            return Err(Refused::new(INVALID_PARAMS, message).with_status(400));
        };
        if text(version).as_deref() != Some(CURRENT) {
            return Err(unsupported(version));
        }
        let capabilities = field(meta, "io.modelcontextprotocol/clientCapabilities");
        if capabilities.is_none_or(|c| !c.starts_with('{')) {
            let message = "_meta needs io.modelcontextprotocol/clientCapabilities, an object";
            return Err(Refused::new(INVALID_PARAMS, message).with_status(400));
        }
        Ok(true)
    }

    fn initialize(&mut self, params: &str) -> String {
        let wanted = field(params, "protocolVersion").and_then(text);
        let known = OLDER
            .into_iter()
            .find(|older| Some(*older) == wanted.as_deref());
        let version = known.unwrap_or(OLDER[0]);
        self.older = Some(version);
        let can_change = self.can_tell;
        format!(
            r#""protocolVersion":"{version}","capabilities":{{"tools":{{"listChanged":{can_change}}}}},"serverInfo":{},"instructions":{}"#,
            self.info(),
            quote(&self.catalog.instructions),
        )
    }

    fn info(&self) -> String {
        format!(
            r#"{{"name":{},"version":{}}}"#,
            quote(&self.name),
            quote(VERSION)
        )
    }

    /// How long the client may keep what it got.
    fn lifetime(&self) -> String {
        let time = match self.source {
            Source::Program(..) => FIXED_FOR,
            Source::File(_) => 0,
        };
        format!(r#""ttlMs":{time},"cacheScope":"public""#)
    }

    /// Gets the program if it's another one than before, and returns whether
    /// that changed the tools.
    pub fn refresh(&mut self) -> bool {
        let model = match &self.source {
            Source::Program(..) if !self.catalog.tools.is_empty() => return false,
            Source::Program(program, text) => {
                self.text = Some(text.clone());
                Model::Given(program)
            }
            Source::File(path) => {
                let read = std::fs::read_to_string(path);
                let text = read.unwrap_or_else(|e| format!("cannot read the program: {e}"));
                if self.text.as_deref() == Some(&*text) {
                    return false;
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
        let catalog = Catalog::new(data.as_ref().map_or("{}", |answer| &answer.data));
        let has_changed = !self.catalog.tools.is_empty() && self.catalog.tools != catalog.tools;
        self.catalog = Arc::new(catalog);
        has_changed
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

    /// Calls a tool, and returns the fields of the result.
    fn call(&self, params: &str, is_cancelled: &Arc<AtomicBool>) -> Result<String, Refused> {
        let Some(name) = field(params, "name").and_then(text) else {
            return Err(Refused::new(
                INVALID_PARAMS,
                "the name of the tool is missing",
            ));
        };
        let arguments = field(params, "arguments").unwrap_or("{}");
        if !arguments.starts_with('{') {
            let message = "the arguments of a tool are an object";
            return Err(Refused::new(INVALID_PARAMS, message));
        }
        let question = match (name.as_str(), self.catalog.actions.get(&name)) {
            ("describe" | "verify" | "generate", _) => read_question(&name, None, arguments),
            (_, Some(action)) => Ok(Question {
                name: Some(action.clone()),
                data: Some(arguments.to_string()),
                ..Question::new("run")
            }),
            // It may exist again once the program is repaired.
            _ if matches!(self.model, Model::Broken(_)) => Ok(Question::new("describe")),
            _ => {
                let message = format!("Unknown tool: {name}");
                return Err(Refused::new(INVALID_PARAMS, message));
            }
        };
        let answer = question.and_then(|question| self.ask(&question, is_cancelled));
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
        let data = data.map_or(String::new(), |data| {
            format!(r#""structuredContent":{data},"#)
        });
        Ok(format!(
            r#""content":[{{"type":"text","text":{}}}],{data}"isError":{is_error}"#,
            quote(&text)
        ))
    }
}

/// The version is JSON.
fn unsupported(version: &str) -> Refused {
    let data = format!(r#"{{"supported":{},"requested":{version}}}"#, versions());
    Refused {
        data: Some(data),
        ..Refused::new(UNSUPPORTED_VERSION, "Unsupported protocol version").with_status(400)
    }
}

fn versions() -> String {
    let versions = std::iter::once(CURRENT).chain(OLDER);
    let versions: Vec<_> = versions.map(quote).collect();
    format!("[{}]", versions.join(","))
}

fn error(id: &str, refused: &Refused) -> String {
    let data = refused.data.as_ref();
    let data = data.map_or(String::new(), |data| format!(r#","data":{data}"#));
    format!(
        r#"{{"jsonrpc":"2.0","id":{id},"error":{{"code":{},"message":{}{data}}}}}"#,
        refused.code,
        quote(&refused.message)
    )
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

impl Catalog {
    /// Makes the tools out of what `describe` gives.
    fn new(described: &str) -> Catalog {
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
        let mut tools = vec![
            tool(
                "describe",
                "Lists what this program knows: its domains with their concepts, rules and actions, what they mean, and the JSON Schema of their data. Ask this first.",
                r#"{"type":"object","additionalProperties":false}"#,
            ),
            tool("verify", &verify, VERIFY_SCHEMA),
            tool("generate", &generate, GENERATE_SCHEMA),
        ];
        let mut catalog = Catalog::default();
        for action in &actions {
            let name = catalog.tool_name(&action.shortest_name(&actions));
            let description = describe_action(action);
            tools.push(tool(&name, &description, action.field("schema")));
            catalog.actions.insert(name, action.full_name());
        }
        catalog.tools = format!("[{}]", tools.join(","));
        catalog.instructions = instructions(&domains);
        catalog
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

/// A tool as JSON. None of them changes anything, or knows more than the
/// program does.
fn tool(name: &str, description: &str, schema: &str) -> String {
    format!(
        r#"{{"name":{},"description":{},"inputSchema":{schema},"annotations":{{"readOnlyHint":true,"openWorldHint":false}}}}"#,
        quote(name),
        quote(description)
    )
}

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
