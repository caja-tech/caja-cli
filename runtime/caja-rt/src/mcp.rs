//! The protocol by which agents use tools, MCP: on standard input and output,
//! or as a route of a server. It doesn't know what the tools do.
//!
//! The current version has no handshake: each request says which version it
//! uses. Clients of older versions start with `initialize`, and leave it out
//! afterwards. Over HTTP, each request stands alone in any version.

use std::cell::Cell;
use std::collections::HashMap;
use std::io::{self, BufRead, Write};
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::Sender;
use std::sync::{Arc, Condvar, Mutex, MutexGuard, PoisonError};
use std::thread::Builder;
use std::time::Duration;

use crate::VERSION;
use crate::http::guard::json_response;
use crate::http::server::Desk;
use crate::http::{Event, Headers, Response, header, stop};
use crate::json;
use crate::number::Number;
use crate::value::Value;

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

/// An executable never changes, so its tools can be kept for an hour.
const FIXED_FOR: u32 = 3_600_000;

const LONGEST_TIMEOUT: f64 = 86_400.0;

/// Reads a time limit in seconds.
pub fn read_seconds(value: Number) -> Option<Duration> {
    let seconds = value.to_string().parse().ok();
    let seconds = seconds.filter(|s| (0.001..=LONGEST_TIMEOUT).contains(s));
    seconds.map(Duration::from_secs_f64)
}

/// Reads the time limit that a program gives for its tools.
pub fn read_limit(limit: Number) -> Result<Duration, String> {
    read_seconds(limit).ok_or_else(|| {
        format!(
            "a call of a tool may take from 0.001 to {LONGEST_TIMEOUT} seconds, and not {limit}"
        )
    })
}

/// What a server calls itself: the name of the main file.
pub fn name_of(file: Option<&Path>) -> String {
    let stem = file.and_then(Path::file_stem);
    stem.map_or("caja".to_string(), |stem| {
        stem.to_string_lossy().into_owned()
    })
}

/// Takes the place of a program that can't run, so that its agents stay
/// connected and hear why. It ends with its input.
pub fn explain(name: String, problem: &str) {
    let tool = tool(
        "problem",
        "This program can't run at the moment, and has no other tools until it is repaired. This says why.",
        r#"{"type":"object","additionalProperties":false}"#,
        true,
    );
    let catalog = Catalog {
        tools: format!("[{tool}]"),
        names: HashMap::new(),
        is_open: true,
        instructions: "The program behind this server can't run at the moment.".to_string(),
    };
    let mut conversation = Conversation::new(name, Arc::new(catalog), true);
    for line in io::stdin().lock().split(b'\n') {
        let Ok(line) = line else { return };
        for call in conversation.receive(&String::from_utf8_lossy(&line)) {
            call.reply.send(Answer {
                text: format!("error: {problem}"),
                data: None,
                is_error: true,
            });
        }
    }
}

/// What the tools offer.
#[derive(Debug, Default)]
pub struct Catalog {
    /// The list of tools as JSON.
    pub tools: String,
    /// The position of each tool.
    pub names: HashMap<String, usize>,
    /// Whether every other tool can be called too, because agents may still
    /// know those from before.
    pub is_open: bool,
    /// What the server is for.
    pub instructions: String,
}

/// What a tool gives.
pub struct Answer {
    pub text: String,
    /// A JSON object.
    pub data: Option<String>,
    pub is_error: bool,
}

/// The call of a tool.
pub struct Call {
    pub tool: String,
    /// A JSON object.
    pub arguments: String,
    pub reply: Reply,
}

/// Where the answer to a call goes. Without one, the client gets none.
pub struct Reply {
    id: String,
    /// Fields that the current version wants, before and after the others.
    extra: (&'static str, String),
    /// Set if the client doesn't want the answer any more.
    pub is_cancelled: Arc<AtomicBool>,
    line: Arc<OutputLine>,
    is_sent: Cell<bool>,
}

impl Reply {
    pub fn send(&self, answer: Answer) {
        let data = answer.data.map_or(String::new(), |data| {
            format!(r#""structuredContent":{},"#, one_line(&data))
        });
        let fields = format!(
            r#""content":[{{"type":"text","text":{}}}],{data}"isError":{}"#,
            quote(&answer.text),
            answer.is_error
        );
        let (before, after) = &self.extra;
        self.finish(Some(result(&self.id, &format!("{before}{fields}{after}"))));
    }

    fn finish(&self, answer: Option<String>) {
        if !self.is_sent.replace(true) {
            // A client doesn't expect an answer to what it has cancelled.
            let is_wanted = !self.is_cancelled.load(Ordering::Relaxed);
            self.line.forget(&self.is_cancelled);
            self.line.finish_one(answer.filter(|_| is_wanted));
        }
    }
}

impl Drop for Reply {
    fn drop(&mut self) {
        self.finish(None);
    }
}

/// Where the answers to a message go.
#[derive(Clone)]
pub enum Output {
    Standard,
    /// To the task with this number, which answers a request over HTTP.
    Task(Sender<Event>, u64),
}

impl Output {
    fn write(&self, status: u16, text: String) {
        match self {
            Output::Standard if text.is_empty() => {}
            Output::Standard => write(&text),
            Output::Task(events, number) => {
                let response = match text.is_empty() {
                    // There was nothing to answer.
                    true => Response {
                        status: 202,
                        headers: Vec::new(),
                        body: text,
                    },
                    false => json_response(status, text),
                };
                // It fails if the program has ended.
                let _ = events.send(Event::Answer {
                    number: *number,
                    response: Some(response),
                });
            }
        }
    }
}

/// The answers to a message that are there so far.
struct Answers {
    texts: Vec<String>,
    missing: usize,
    /// For HTTP.
    status: u16,
}

/// A line of the output that waits for the answers in it. Only a batch has
/// several.
struct OutputLine {
    is_batch: bool,
    output: Output,
    state: Mutex<Answers>,
    requests: Arc<Requests>,
}

impl OutputLine {
    /// The message itself counts as missing too, until it is read.
    fn new(is_batch: bool, output: Output, requests: &Arc<Requests>) -> Arc<OutputLine> {
        requests.state().open += 1;
        Arc::new(OutputLine {
            is_batch,
            output,
            state: Mutex::new(Answers {
                texts: Vec::new(),
                missing: 1,
                status: 200,
            }),
            requests: requests.clone(),
        })
    }

    fn answers(&self) -> MutexGuard<'_, Answers> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn expect_one(&self) {
        self.answers().missing += 1;
    }

    fn set_status(&self, status: u16) {
        if !self.is_batch {
            self.answers().status = status;
        }
    }

    fn forget(&self, is_cancelled: &Arc<AtomicBool>) {
        let running = &mut self.requests.state().running;
        running.retain(|_, other| !Arc::ptr_eq(other, is_cancelled));
    }

    fn finish_one(&self, answer: Option<String>) {
        let mut state = self.answers();
        state.texts.extend(answer);
        state.missing -= 1;
        if state.missing > 0 {
            return;
        }
        let (text, status) = (state.texts.join(","), state.status);
        drop(state);
        let is_list = self.is_batch && !text.is_empty();
        let text = if is_list { format!("[{text}]") } else { text };
        self.output.write(status, text);
        self.requests.state().open -= 1;
        self.requests.changed.notify_all();
    }
}

/// Writes one line, never inside of another one.
fn write(line: &str) {
    let mut output = io::stdout().lock();
    // It fails if the client is gone. Then the input ends too.
    let _ = writeln!(output, "{line}").and_then(|()| output.flush());
}

/// Reads the tools that a program offers, with the functions behind them. The
/// verifier has checked the fields.
pub fn read_tools(tools: &[Value], instructions: &str) -> Result<(Catalog, Vec<Value>), String> {
    let mut catalog = Catalog {
        instructions: instructions.to_string(),
        ..Catalog::default()
    };
    let (mut described, mut calls) = (Vec::new(), Vec::new());
    for value in tools {
        let Value::Struct(value) = value else {
            unreachable!("the verifier checks the type of every operand");
        };
        let [
            name,
            description,
            schema,
            Value::Boolean(is_read_only),
            call,
        ] = &value.fields[..]
        else {
            unreachable!("the verifier checks these fields");
        };
        let [name, description, schema] =
            [name, description, schema].map(|field| field.to_string());
        check_name(&name)?;
        let ty = match json::parse_any(&schema) {
            Ok(_) => field(&schema, "type").and_then(text),
            Err(_) => None,
        };
        if ty.as_deref() != Some("object") {
            return Err(format!(
                "the schema of the tool '{name}' must be a JSON Schema with \"type\": \"object\""
            ));
        }
        described.push(tool(&name, &description, &schema, *is_read_only));
        if catalog.names.insert(name.clone(), calls.len()).is_some() {
            return Err(format!("two tools have the name '{name}'"));
        }
        calls.push(call.clone());
    }
    catalog.tools = format!("[{}]", described.join(","));
    Ok((catalog, calls))
}

/// The function behind a tool.
pub fn function_of(tool: &Value) -> &Value {
    let Value::Struct(tool) = tool else {
        unreachable!("the verifier checks the type of every operand");
    };
    &tool.fields[4]
}

/// Clients refuse other names, and some refuse longer ones.
fn check_name(name: &str) -> Result<(), String> {
    const LONGEST: usize = 64;
    let is_allowed = |c: char| c.is_ascii_alphanumeric() || c == '_' || c == '-';
    if name.is_empty() || name.len() > LONGEST || !name.chars().all(is_allowed) {
        return Err(format!(
            "the name of a tool has 1 to {LONGEST} letters, digits, _ or -, and not '{name}'"
        ));
    }
    Ok(())
}

/// Reads the `mcp.Answer` of a tool.
pub fn read_answer(value: &Value) -> Result<Answer, String> {
    let Value::Struct(value) = value else {
        unreachable!("the verifier checks what a tool returns");
    };
    let [Value::String(text), data, Value::Boolean(is_error)] = &value.fields[..] else {
        unreachable!("the verifier checks these fields");
    };
    let data = match data {
        Value::String(data) => Some(data.to_string()),
        _ => None,
    };
    let is_object = |data: &String| data.trim_start().starts_with('{');
    if let Some(data) = &data
        && (!is_object(data) || json::parse_any(data).is_err())
    {
        return Err("the data of an mcp.Answer must be a JSON object".to_string());
    }
    Ok(Answer {
        text: text.to_string(),
        data,
        is_error: *is_error,
    })
}

/// Whether some program part reads standard input for agents already.
static IS_LISTENING: AtomicBool = AtomicBool::new(false);

/// The requests that have no answer yet.
#[derive(Default)]
struct Requests {
    state: Mutex<Open>,
    changed: Condvar,
}

#[derive(Default)]
struct Open {
    /// What cancels each call, by its ID.
    running: HashMap<String, Arc<AtomicBool>>,
    /// How many lines aren't written yet.
    open: usize,
}

impl Requests {
    fn state(&self) -> MutexGuard<'_, Open> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }
}

/// One field of an object, as it's written. The last one counts if there are
/// several.
pub(crate) fn field<'a>(object: &'a str, name: &str) -> Option<&'a str> {
    let fields = json::raw_fields(object)?;
    let found = fields.into_iter().rev().find(|(key, _)| key == name);
    found.map(|(_, value)| value)
}

/// The text of a JSON string, or `None` for anything else.
pub(crate) fn text(value: &str) -> Option<String> {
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

/// An error of the protocol, not of a tool.
struct Refused {
    code: i32,
    message: String,
    data: Option<String>,
    /// For HTTP.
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
}

/// The tools for agents that use HTTP.
#[derive(Debug)]
pub struct Tools {
    name: String,
    /// Whether they can change.
    can_change: bool,
    catalog: Arc<Catalog>,
    pub limit: Duration,
}

impl Tools {
    pub fn new(name: String, catalog: Catalog, can_change: bool, limit: Duration) -> Tools {
        Tools {
            name,
            can_change,
            catalog: Arc::new(catalog),
            limit,
        }
    }

    /// Handles the body of a request, and returns the calls in it, each with
    /// the position of its tool. The task gets the response once all have their
    /// answer.
    pub fn receive(&self, body: &str, headers: &Headers, output: Output) -> Vec<(usize, Call)> {
        let mut conversation =
            Conversation::new(self.name.clone(), self.catalog.clone(), self.can_change);
        conversation.can_tell = false;
        let calls = conversation.receive_request(body, headers, output);
        let calls = calls.into_iter();
        calls
            .map(|call| (self.catalog.names[&call.tool], call))
            .collect()
    }
}

/// What a client and this server have said so far.
pub struct Conversation {
    name: String,
    /// Whether the tools can change.
    can_change: bool,
    /// Whether the client can hear about that without asking.
    can_tell: bool,
    catalog: Arc<Catalog>,
    /// The version of a client that started with a handshake.
    older: Option<&'static str>,
    requests: Arc<Requests>,
}

/// What a request leads to.
enum Handled {
    /// The fields of the result.
    Result(String),
    Call(String, String),
}

impl Conversation {
    pub fn new(name: String, catalog: Arc<Catalog>, can_change: bool) -> Conversation {
        Conversation {
            name,
            can_change,
            can_tell: can_change,
            catalog,
            older: None,
            requests: Arc::default(),
        }
    }

    /// Starts a thread that reads standard input, and gives the calls to the
    /// server at this position. The server stops when the input ends and all
    /// have their answer, or when the program is asked to stop.
    pub fn listen(
        mut self,
        limit: Duration,
        desk: Desk,
        server: usize,
        events: Sender<Event>,
    ) -> Result<(), String> {
        if IS_LISTENING.swap(true, Ordering::Relaxed) {
            return Err(
                "this program already offers tools, and there is only one standard input"
                    .to_string(),
            );
        }
        let cannot_start = |error| format!("cannot offer the tools: {error}");
        stop::prepare()?;
        let stopped = move || Event::Stopped {
            server,
            unfinished: 0,
        };
        let stopping = events.clone();
        let wait = move || {
            stop::wait();
            // It fails if the program has ended by itself.
            let _ = stopping.send(stopped());
        };
        Builder::new().spawn(wait).map_err(cannot_start)?;
        let read = move || {
            for line in io::stdin().lock().split(b'\n') {
                let Ok(line) = line else { break };
                for call in self.receive(&String::from_utf8_lossy(&line)) {
                    let tool = self.catalog.names[&call.tool];
                    desk.pass(|server, pending| {
                        let event = Event::Call {
                            server,
                            tool,
                            call,
                            limit,
                            pending,
                        };
                        (event, ())
                    });
                }
            }
            self.finish();
            IS_LISTENING.store(false, Ordering::Relaxed);
            let _ = events.send(stopped());
        };
        Builder::new().spawn(read).map_err(cannot_start)?;
        Ok(())
    }

    /// Waits until every call has its answer.
    fn finish(&self) {
        let is_open = |state: &mut Open| state.open > 0;
        let waited = self
            .requests
            .changed
            .wait_while(self.requests.state(), is_open);
        drop(waited);
    }

    /// Handles a line, and returns the calls in it. Everything else has its
    /// answer already.
    pub fn receive(&mut self, line: &str) -> Vec<Call> {
        if line.trim().is_empty() {
            return Vec::new();
        }
        if let Err(problem) = json::parse_any(line) {
            write(&error("null", &Refused::new(PARSE_ERROR, problem)));
            return Vec::new();
        }
        self.receive_json(line, Output::Standard)
    }

    /// Handles the body of a request over HTTP.
    fn receive_request(&mut self, body: &str, headers: &Headers, output: Output) -> Vec<Call> {
        let refuse = |id: &str, refused: Refused| {
            output.write(400, error(id, &refused));
            Vec::new()
        };
        if let Err(problem) = json::parse_any(body) {
            return refuse("null", Refused::new(PARSE_ERROR, problem));
        }
        match check_headers(body, headers) {
            Ok(older) => self.older = older,
            Err(refused) => return refuse(field(body, "id").unwrap_or("null"), refused),
        }
        self.receive_json(body, output)
    }

    /// Handles valid JSON.
    fn receive_json(&mut self, line: &str, output: Output) -> Vec<Call> {
        let refuse = |refused: Refused| {
            output.write(400, error("null", &refused));
            Vec::new()
        };
        let items = json::raw_items(line);
        // Only the version 2025-03-26 has several messages in one.
        let is_strange = |items: &Vec<&str>| self.older != Some("2025-03-26") || items.is_empty();
        if items.as_ref().is_some_and(is_strange) {
            return refuse(Refused::new(INVALID_REQUEST, "send one message at a time"));
        }
        let output = OutputLine::new(items.is_some(), output, &self.requests);
        let messages = items.unwrap_or_else(|| vec![line]);
        let calls = messages
            .into_iter()
            .filter_map(|message| self.receive_one(message, &output))
            .collect();
        output.finish_one(None);
        calls
    }

    fn receive_one(&mut self, message: &str, output: &Arc<OutputLine>) -> Option<Call> {
        let answer = |text: String| {
            output.expect_one();
            output.finish_one(Some(text));
            None
        };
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
            if is_answer {
                return None;
            }
            output.set_status(400);
            return answer(error("null", &refused));
        };
        let params = field(message, "params").unwrap_or("{}");
        // Notifications get no answer.
        let Some(id) = id else {
            if method == "notifications/cancelled" {
                self.cancel(params);
            }
            return None;
        };
        let is_older = self.older.is_some();
        let refuse = |refused: Refused| {
            // Clients of older versions take another status for a problem of
            // the connection.
            output.set_status(if is_older { 200 } else { refused.status });
            answer(error(id, &refused))
        };
        let is_current = match self.check_version(&method, params) {
            Ok(is_current) => is_current,
            Err(refused) => return refuse(refused),
        };
        let extra = match is_current {
            true => (r#""resultType":"complete","#, self.server_info()),
            false => ("", String::new()),
        };
        match self.handle(&method, params, is_current) {
            Err(refused) => refuse(refused),
            Ok(Handled::Result(fields)) => {
                let (before, after) = extra;
                answer(result(id, &format!("{before}{fields}{after}")))
            }
            Ok(Handled::Call(tool, arguments)) => {
                output.expect_one();
                let is_cancelled = Arc::new(AtomicBool::new(false));
                let running = &mut self.requests.state().running;
                running.insert(id.to_string(), is_cancelled.clone());
                Some(Call {
                    tool,
                    arguments,
                    reply: Reply {
                        id: id.to_string(),
                        extra,
                        is_cancelled,
                        line: output.clone(),
                        is_sent: Cell::new(false),
                    },
                })
            }
        }
    }

    /// Cancels the call that a notification names.
    fn cancel(&self, params: &str) {
        let state = self.requests.state();
        let id = field(params, "requestId");
        if let Some(is_cancelled) = id.and_then(|id| state.running.get(id)) {
            is_cancelled.store(true, Ordering::Relaxed);
        }
    }

    fn handle(&mut self, method: &str, params: &str, is_current: bool) -> Result<Handled, Refused> {
        let fields = match method {
            "initialize" if !is_current => self.initialize(params),
            "ping" if !is_current => String::new(),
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
            "tools/call" => return self.read_call(params),
            _ => {
                let message = format!("unknown method '{method}'");
                return Err(Refused::new(UNKNOWN_METHOD, message).with_status(404));
            }
        };
        Ok(Handled::Result(fields))
    }

    fn read_call(&self, params: &str) -> Result<Handled, Refused> {
        let refuse = |problem: String| Err(Refused::new(INVALID_PARAMS, problem));
        let Some(name) = field(params, "name").and_then(text) else {
            return refuse("the name of the tool is missing".to_string());
        };
        let arguments = field(params, "arguments").unwrap_or("{}");
        if !arguments.starts_with('{') {
            return refuse("the arguments of a tool are an object".to_string());
        }
        if !self.catalog.names.contains_key(&name) && !self.catalog.is_open {
            return refuse(format!("Unknown tool: {name}"));
        }
        Ok(Handled::Call(name, arguments.to_string()))
    }

    /// The last field of each result in the current version.
    fn server_info(&self) -> String {
        let info = self.info();
        format!(r#","_meta":{{"io.modelcontextprotocol/serverInfo":{info}}}"#)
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
        let can_tell = self.can_tell;
        format!(
            r#""protocolVersion":"{version}","capabilities":{{"tools":{{"listChanged":{can_tell}}}}},"serverInfo":{},"instructions":{}"#,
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
        let time = if self.can_change { 0 } else { FIXED_FOR };
        format!(r#""ttlMs":{time},"cacheScope":"public""#)
    }
}

/// Finds the version of a request over HTTP, `None` for the current one. That
/// has headers with a part of the body, for whatever is between the client and
/// this server. They must not say something else.
fn check_headers(body: &str, headers: &Headers) -> Result<Option<&'static str>, Refused> {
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
        // Names of tools never need the encoding for special characters, so an
        // encoded one is unknown anyway.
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

fn result(id: &str, fields: &str) -> String {
    format!(r#"{{"jsonrpc":"2.0","id":{id},"result":{{{fields}}}}}"#)
}

/// JSON without line breaks, as each message is one line. Inside of a text,
/// valid JSON has none.
fn one_line(json: &str) -> String {
    json.replace(['\n', '\r'], " ")
}

/// A tool as JSON. If it's read-only, it changes nothing and knows no more than
/// the program does, so clients can call several at a time.
pub fn tool(name: &str, description: &str, schema: &str, is_read_only: bool) -> String {
    let hints = match is_read_only {
        true => r#","annotations":{"readOnlyHint":true,"openWorldHint":false}"#,
        false => "",
    };
    format!(
        r#"{{"name":{},"description":{},"inputSchema":{}{hints}}}"#,
        quote(name),
        quote(description),
        one_line(schema)
    )
}
