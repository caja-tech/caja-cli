//! Writes down what a program learns from outside, and runs it again with those
//! answers. Section 16 of `docs/runtime/IL.md` describes the file.
//!
//! Everything that comes from outside passes here: the calls that ask for
//! something, and the events of the network. Between those, a run only depends
//! on the program. So it is enough to know the answers, and at which look at the
//! network each event was there.

use std::collections::{BTreeMap, HashMap, HashSet, VecDeque};
use std::fmt::{self, Write as _};
use std::fs::{File, OpenOptions};
use std::io::Write;
use std::path::Path;
use std::sync::Arc;
use std::sync::mpsc;
use std::time;

use crate::builtins::{system_call, system_name};
use crate::http::limits::Decision;
use crate::http::{Event, Headers, Request, Response};
use crate::json::{self, write_string};
use crate::number::Number;
use crate::program::SystemCall;
use crate::time::{Date, Duration, Instant};
use crate::value::{Key, Map, Value};

const FORMAT: usize = 1;

/// The longest text in a report, in characters.
const SHOWN: usize = 200;
/// How much of what is the same comes before a difference in a long text.
const SHOWN_BEFORE: usize = 30;

type Result<T> = std::result::Result<T, String>;

pub enum Tape {
    Record(Recorder),
    Replay(Box<Replayer>),
}

/// A call that has to do with the world outside.
#[derive(Clone, Debug)]
pub struct Call {
    pub call: SystemCall,
    /// As the program would print them.
    pub arguments: Vec<String>,
    /// The file and the line.
    pub place: String,
    /// The request that it is a part of, or 0.
    pub request: u64,
}

impl Call {
    fn is_same(&self, other: &Call) -> bool {
        self.call == other.call && self.arguments == other.arguments
    }

    /// Without the place.
    fn text(&self) -> String {
        format!("{}({})", system_name(self.call), self.arguments.join(", "))
    }
}

impl fmt::Display for Call {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{} at {}", excerpt(&self.text(), 0), self.place)
    }
}

/// What a call learns.
#[derive(Clone, Debug)]
pub enum Answer {
    /// Nil if it only had to work.
    Value(Value),
    Decision(Decision),
    /// It arrives as an event.
    Later,
}

/// The name of a program's text. It only has to tell versions of a program
/// apart (FNV-1a).
fn fingerprint(program: &str) -> String {
    let hash = program.bytes().fold(0xcbf2_9ce4_8422_2325, |hash, byte| {
        (hash ^ u64::from(byte)).wrapping_mul(0x0000_0100_0000_01b3)
    });
    format!("{hash:016x}")
}

/// A line of JSON.
struct Line(String);

impl Line {
    fn new(kind: &str, value: &str) -> Line {
        Line(String::from("{")).text(kind, value)
    }

    fn name(&mut self, name: &str) {
        if self.0.len() > 1 {
            self.0.push(',');
        }
        write_string(&mut self.0, name);
        self.0.push(':');
    }

    fn text(mut self, name: &str, value: &str) -> Line {
        self.name(name);
        write_string(&mut self.0, value);
        self
    }

    fn plain(mut self, name: &str, value: impl fmt::Display) -> Line {
        self.name(name);
        let _ = write!(self.0, "{value}");
        self
    }

    fn texts<'t>(mut self, name: &str, values: impl Iterator<Item = &'t str>) -> Line {
        self.name(name);
        self.list(values);
        self
    }

    fn list<'t>(&mut self, values: impl Iterator<Item = &'t str>) {
        self.0.push('[');
        for (index, value) in values.enumerate() {
            if index > 0 {
                self.0.push(',');
            }
            write_string(&mut self.0, value);
        }
        self.0.push(']');
    }

    /// `[["name","value"]]`, which keeps the order and names that come twice.
    fn pairs<'t>(mut self, name: &str, pairs: impl Iterator<Item = (&'t str, &'t str)>) -> Line {
        self.name(name);
        self.0.push('[');
        for (index, (name, value)) in pairs.enumerate() {
            if index > 0 {
                self.0.push(',');
            }
            self.list([name, value].into_iter());
        }
        self.0.push(']');
        self
    }

    fn response(self, response: &Response) -> Line {
        self.plain("status", response.status)
            .pairs("headers", texts(&response.headers))
            .text("body", &response.body)
    }

    fn decision(self, decision: &Decision) -> Line {
        let headers = decision.headers.iter();
        let line = self.pairs("headers", headers.map(|(n, v)| (n.as_ref(), v.as_str())));
        match &decision.refusal {
            Some(refusal) => line.text("refusal", refusal),
            None => line,
        }
    }
}

fn texts(pairs: &[(String, String)]) -> impl Iterator<Item = (&str, &str)> {
    pairs.iter().map(|(n, v)| (n.as_str(), v.as_str()))
}

pub struct Recorder {
    file: File,
    /// How often the program has looked for events.
    looks: u64,
    /// The routes of each server, such as `GET /users`.
    routes: Vec<Vec<String>>,
    /// Why the recording isn't complete.
    problem: Option<String>,
}

impl Recorder {
    /// Only the owner can read the file, since it can hold secrets.
    pub fn create(path: &Path, program: &str, version: &str) -> Result<Recorder> {
        let fail = |error| format!("cannot write '{}': {error}", path.display());
        let mut options = OpenOptions::new();
        options.write(true).create(true).truncate(true);
        #[cfg(unix)]
        std::os::unix::fs::OpenOptionsExt::mode(&mut options, 0o600);
        let file = options.open(path).map_err(fail)?;
        // The mode is only for a new file. Anything else, such as a pipe, is
        // not ours to change.
        #[cfg(unix)]
        if file.metadata().map_err(fail)?.is_file() {
            let owner = std::os::unix::fs::PermissionsExt::from_mode(0o600);
            file.set_permissions(owner).map_err(fail)?;
        }
        let mut recorder = Recorder {
            file,
            looks: 0,
            routes: Vec::new(),
            problem: None,
        };
        let line = Line(String::from("{")).plain("caja_recording", FORMAT);
        let line = line.text("runtime", version);
        recorder.write(line.text("program", &fingerprint(program)));
        match recorder.problem.take() {
            Some(problem) => Err(problem),
            None => Ok(recorder),
        }
    }

    /// Writes each line at once, so that a program which is killed leaves
    /// everything until then.
    fn write(&mut self, mut line: Line) {
        if self.problem.is_some() {
            return;
        }
        line.0.push_str("}\n");
        if let Err(error) = self.file.write_all(line.0.as_bytes()) {
            self.problem = Some(format!("cannot write the recording: {error}"));
        }
    }

    /// Writes a call and what came of it. The number is for its answer, if that
    /// comes later.
    pub fn call(&mut self, call: &Call, number: Option<u64>, answer: &Result<Answer>) {
        let line = Line::new("call", system_name(call.call))
            .text("place", &call.place)
            .texts("arguments", call.arguments.iter().map(String::as_str));
        let line = match call.request {
            0 => line,
            request => line.plain("request", request),
        };
        let line = match number {
            Some(number) => line.plain("id", number),
            None => line,
        };
        self.write(match answer {
            Err(error) => line.text("error", error),
            Ok(Answer::Value(Value::Nil) | Answer::Later) => line,
            Ok(Answer::Value(Value::Instant(instant))) => {
                line.text("result", &instant.to_rfc3339())
            }
            Ok(Answer::Value(value)) => line.text("result", &value.to_string()),
            Ok(Answer::Decision(decision)) => line.decision(decision),
        });
    }

    fn event(&mut self, name: &str) -> Line {
        Line::new("event", name).plain("look", self.looks)
    }

    fn arrived(&mut self, event: &Event) {
        let line = match event {
            Event::Request {
                server,
                route,
                request,
                ..
            } => self
                .event("request")
                .plain("server", server)
                .text("route", &self.routes[*server][*route])
                .text("method", &request.method)
                .text("path", &request.path)
                .pairs("path_parameters", texts(&request.path_parameters))
                .pairs("query", texts(&request.query))
                .pairs("headers", texts(&request.headers))
                .text("body", &request.body)
                .text("ip", &request.ip),
            Event::Answer { number, response } => {
                let line = self.event("answer").plain("id", number);
                match response {
                    Some(response) => line.response(response),
                    None => line,
                }
            }
            Event::Decision { number, decision } => {
                let line = self.event("decision").plain("id", number);
                line.decision(decision)
            }
            Event::Stopped { server, unfinished } => self
                .event("stopped")
                .plain("server", server)
                .plain("unfinished", unfinished),
            // Only threads get it, and there are none while recording.
            // A program that offers tools isn't recorded. Turns come from the
            // program itself.
            Event::Call { .. } | Event::Ended | Event::Turn { .. } => return,
        };
        self.write(line);
    }

    /// Writes how long the program had nothing to do, and whether that ended
    /// because something arrived.
    pub fn waited(&mut self, waited: time::Duration, arrived: bool) {
        let line = self.event("wait").plain("nanoseconds", waited.as_nanos());
        self.write(line.plain("arrived", arrived));
    }
}

/// Something that came from the network. Numbers of calls are as in the file.
enum Arrival {
    Request {
        server: usize,
        route: String,
        request: Request,
    },
    Answer {
        id: u64,
        response: Option<Response>,
    },
    Decision {
        id: u64,
        decision: Decision,
    },
    Stopped {
        server: usize,
        unfinished: usize,
        /// How many responses there were before.
        responses: usize,
    },
    Wait {
        waited: time::Duration,
        arrived: bool,
    },
}

/// What a replay goes through in order.
enum Entry {
    Question {
        call: Call,
        id: Option<u64>,
        answer: Result<Answer>,
    },
    Arrival {
        look: u64,
        arrival: Arrival,
    },
}

pub struct Replayer {
    entries: VecDeque<Entry>,
    /// What the program did, apart for each kind and request, so that another
    /// line in the log says nothing about the files.
    actions: BTreeMap<Kind, VecDeque<(Call, Option<String>)>>,
    responses: HashMap<u64, Response>,
    /// How many the program has given.
    responded: usize,
    /// How the program ended, if it wasn't killed: with the message of a
    /// failure, or without one.
    end: Option<Option<String>>,
    /// The runtime and the program are the same as before, so that everything
    /// happens at the same look. Otherwise, things only have the same order.
    is_exact: bool,
    looks: u64,
    /// What a changed program could have had already.
    due: VecDeque<Arrival>,
    /// The number of each call that waits for an answer, by the one it had.
    numbers: HashMap<u64, u64>,
    routes: Vec<Vec<String>>,
    /// Why the replay can't go on.
    stopped: Option<String>,
    /// The kinds of actions with a difference. What comes after one is often
    /// different too, and says nothing new.
    reported: HashSet<Kind>,
    is_different: bool,
}

/// A kind of action, and the request that it is a part of.
type Kind = (&'static str, u64);

/// What a call does outside, if it learns nothing from it.
fn action(call: SystemCall) -> Option<&'static str> {
    use SystemCall::{LogError, LogExport, LogInfo, LogWarn, Sleep, WriteFile};
    match call {
        LogInfo | LogWarn | LogError | LogExport => Some("log"),
        WriteFile => Some("doc"),
        Sleep => Some("time"),
        _ => None,
    }
}

impl Replayer {
    pub fn open(path: &Path, program: &str, version: &str) -> Result<Replayer> {
        let name = path.display();
        let text = std::fs::read_to_string(path)
            .map_err(|error| format!("cannot read '{name}': {error}"))?;
        // The last line isn't complete if the program was killed.
        let mut lines = text.split_inclusive('\n').filter(|l| l.ends_with('\n'));
        let first = lines.next().and_then(|line| Members::read(line).ok());
        let Some(first) = first.filter(|m| m.get("caja_recording").is_some()) else {
            return Err(format!("'{name}' is not a recording"));
        };
        if first.number("caja_recording") != Ok(FORMAT as u64) {
            return Err(format!("'{name}' is from another version of Caja"));
        }
        let is_same = |member, value: &str| first.text(member).is_ok_and(|text| text == value);
        let mut replayer = Replayer {
            entries: VecDeque::new(),
            actions: BTreeMap::new(),
            responses: HashMap::new(),
            responded: 0,
            end: None,
            is_exact: is_same("program", &fingerprint(program)) && is_same("runtime", version),
            looks: 0,
            due: VecDeque::new(),
            numbers: HashMap::new(),
            routes: Vec::new(),
            stopped: None,
            reported: HashSet::new(),
            is_different: false,
        };
        for (index, line) in lines.enumerate() {
            Members::read(line)
                .and_then(|members| replayer.add(&members))
                .map_err(|error| format!("line {} of '{name}': {error}", index + 2))?;
        }
        Ok(replayer)
    }

    fn add(&mut self, line: &Members) -> Result<()> {
        if line.get("call").is_some() {
            let call = line.call()?;
            let error = line.get("error").map(|_| line.text("error")).transpose()?;
            if let Some(kind) = action(call.call) {
                let actions = self.actions.entry((kind, call.request)).or_default();
                actions.push_back((call, error));
                return Ok(());
            }
            let id = line.get("id").map(|_| line.number("id")).transpose()?;
            let answer = match error {
                Some(error) => Err(error),
                None => Ok(line.answer(call.call, id)?),
            };
            self.entries.push_back(Entry::Question { call, id, answer });
            return Ok(());
        }
        let arrival = match line.text("event")?.as_str() {
            "response" => {
                let request = line.number("request")?;
                self.responses.insert(request, line.response()?);
                return Ok(());
            }
            "end" => {
                let error = line.get("error").map(|_| line.text("error"));
                self.end = Some(error.transpose()?);
                return Ok(());
            }
            "request" => Arrival::Request {
                server: line.number("server")? as usize,
                route: line.text("route")?,
                request: Request {
                    method: line.text("method")?,
                    path: line.text("path")?,
                    path_parameters: line.pairs("path_parameters")?,
                    query: line.pairs("query")?,
                    headers: line.pairs("headers")?,
                    body: line.text("body")?,
                    ip: line.text("ip")?,
                },
            },
            "answer" => Arrival::Answer {
                id: line.number("id")?,
                response: line.get("status").map(|_| line.response()).transpose()?,
            },
            "decision" => Arrival::Decision {
                id: line.number("id")?,
                decision: line.decision()?,
            },
            "stopped" => Arrival::Stopped {
                server: line.number("server")? as usize,
                unfinished: line.number("unfinished")? as usize,
                responses: self.responses.len(),
            },
            "wait" => Arrival::Wait {
                waited: time::Duration::from_nanos(line.number("nanoseconds")?),
                arrived: matches!(line.get("arrived"), Some(Value::Boolean(true))),
            },
            other => return Err(format!("unknown event '{other}'")),
        };
        let look = line.number("look")?;
        self.entries.push_back(Entry::Arrival { look, arrival });
        Ok(())
    }

    fn stop(&mut self, message: String) -> String {
        self.is_different = true;
        self.stopped = Some(message.clone());
        message
    }

    /// Gives a call the recorded answer. An error that stops the replay is not
    /// one that the program had.
    pub fn ask(&mut self, now: &Call, number: Option<u64>) -> Result<Answer> {
        let entry = match self.is_exact {
            true => self.entries.pop_front(),
            false => self.next_question(now.request),
        };
        match entry {
            Some(Entry::Question { call, id, answer }) if call.is_same(now) => {
                if let (Some(id), Some(number)) = (id, number) {
                    self.numbers.insert(id, number);
                }
                answer
            }
            Some(Entry::Question { call, .. }) => {
                let both = compare(&call, now);
                Err(self.stop(format!(
                    "the program asks for something else than in the recording\n{both}"
                )))
            }
            Some(Entry::Arrival { .. }) => Err(self.stop(format!(
                "the program asks for {now}, but in the recording something arrives before that"
            ))),
            None => Err(self.stop(format!(
                "the recording has nothing more when the program asks for {now}"
            ))),
        }
    }

    /// Compares what the program does. If it failed then, it fails now.
    pub fn act(&mut self, now: &Call) -> Result<()> {
        let kind = (action(now.call).expect("only for actions"), now.request);
        let before = self.actions.get_mut(&kind).and_then(VecDeque::pop_front);
        match before {
            Some((call, error)) if call.is_same(now) => error.map_or(Ok(()), Err),
            Some((call, _)) => {
                self.report(kind, &compare(&call, now));
                Ok(())
            }
            // One that was killed may have done more than it could write down.
            None if self.end.is_none() && self.entries.is_empty() => Ok(()),
            None => {
                self.report(
                    kind,
                    &format!("  recorded: nothing more\n  now:      {now}"),
                );
                Ok(())
            }
        }
    }

    /// Compares the answer to a request.
    pub fn respond(&mut self, request: u64, now: &Response) {
        self.responded += 1;
        let before = self.responses.remove(&request);
        if before.as_ref() == Some(now) || (before.is_none() && self.end.is_none()) {
            return;
        }
        let describe = |response: &Response| {
            let mut line = Line(String::new()).pairs("headers", texts(&response.headers));
            let _ = write!(line.0, " {}", response.body);
            format!("status {} {}", response.status, line.0)
        };
        let before = before.map_or_else(|| "nothing".to_string(), |before| describe(&before));
        let now = describe(now);
        let same = common(&before, &now);
        let (before, now) = (excerpt(&before, same), excerpt(&now, same));
        self.is_different = true;
        eprintln!(
            "replay: another response to request {request}\n  recorded: {before}\n  now:      {now}"
        );
    }

    fn report(&mut self, kind: Kind, both: &str) {
        self.is_different = true;
        if self.reported.insert(kind) {
            let (name, request) = kind;
            let place = match request {
                0 => String::new(),
                request => format!(" in request {request}"),
            };
            eprintln!("replay: the first difference of {name}{place}\n{both}");
        }
    }

    /// Takes the next question of a request in a changed program. The tasks of
    /// other requests can be faster or slower now. What arrived before the
    /// question can arrive from now on.
    fn next_question(&mut self, request: u64) -> Option<Entry> {
        let position = self.entries.iter().position(
            |entry| matches!(entry, Entry::Question { call, .. } if call.request == request),
        )?;
        let after = self.entries.split_off(position + 1);
        let question = self.entries.pop_back();
        let before = std::mem::replace(&mut self.entries, after);
        let mut others = Vec::new();
        for entry in before {
            match entry {
                Entry::Arrival { arrival, .. } => self.due.push_back(arrival),
                // Its request hasn't come so far yet.
                question => others.push(question),
            }
        }
        for entry in others.into_iter().rev() {
            self.entries.push_front(entry);
        }
        question
    }

    /// Whether this can arrive. An answer can't before its question, and a server
    /// only stops after its responses.
    fn is_wanted(&self, arrival: &Arrival) -> bool {
        match arrival {
            Arrival::Answer { id, .. } | Arrival::Decision { id, .. } => {
                self.numbers.contains_key(id)
            }
            Arrival::Stopped { responses, .. } => self.responded >= *responses,
            _ => true,
        }
    }

    /// Where the next thing is that arrives, if it does at this moment. A
    /// changed program gets it when it has nothing else to do.
    fn next_arrival(&self, is_idle: bool) -> Option<usize> {
        self.entries
            .iter()
            .take(if self.is_exact { 1 } else { usize::MAX })
            .position(|entry| match entry {
                Entry::Arrival { look, .. } if self.is_exact => *look == self.looks,
                Entry::Arrival { arrival, .. } => is_idle && self.is_wanted(arrival),
                Entry::Question { .. } => false,
            })
    }

    /// The next event, if there is one at this moment.
    fn arrival(&mut self, is_idle: bool) -> Option<Event> {
        self.due.retain(|a| !matches!(a, Arrival::Wait { .. }));
        let due = self.due.iter().position(|a| self.is_wanted(a));
        let arrival = match due {
            Some(position) => self.due.remove(position)?,
            None => {
                let position = self.next_arrival(is_idle)?;
                match self.entries.get(position)? {
                    // That is for `wait`.
                    Entry::Arrival {
                        arrival: Arrival::Wait { .. },
                        ..
                    } => return None,
                    _ => self.entries.remove(position),
                }
                .and_then(|entry| match entry {
                    Entry::Arrival { arrival, .. } => Some(arrival),
                    Entry::Question { .. } => None,
                })?
            }
        };
        match self.event(arrival) {
            Ok(event) => Some(event),
            Err(message) => {
                self.stop(message);
                None
            }
        }
    }

    fn event(&mut self, arrival: Arrival) -> Result<Event> {
        const NOT_ASKED: &str = "the recording has an answer that the program did not ask for";
        let mut number = |id| self.numbers.remove(&id).ok_or(NOT_ASKED);
        Ok(match arrival {
            Arrival::Request {
                server,
                route,
                request,
            } => {
                let routes = self.routes.get(server);
                let position = routes.and_then(|routes| routes.iter().position(|r| *r == route));
                let Some(position) = position else {
                    return Err(format!(
                        "the recording has a request for {route}, which the program doesn't answer now"
                    ));
                };
                Event::Request {
                    server,
                    route: position,
                    request,
                    // Nobody is there to receive it.
                    reply: mpsc::channel().0,
                }
            }
            Arrival::Answer { id, response } => Event::Answer {
                number: number(id)?,
                response,
            },
            Arrival::Decision { id, decision } => Event::Decision {
                number: number(id)?,
                decision,
            },
            Arrival::Stopped {
                server, unfinished, ..
            } => {
                if server >= self.routes.len() {
                    return Err("the recording has a server that the program didn't start".into());
                }
                Event::Stopped { server, unfinished }
            }
            Arrival::Wait { .. } => unreachable!("it is no event"),
        })
    }

    /// How long the program waited at this moment, and whether that ended
    /// because something arrived.
    pub fn wait(&mut self, is_idle: bool) -> Option<(time::Duration, bool)> {
        let position = self.next_arrival(is_idle)?;
        let wait = match &self.entries[position] {
            Entry::Arrival {
                arrival: Arrival::Wait { waited, arrived },
                ..
            } => (*waited, *arrived),
            _ => return None,
        };
        self.entries.remove(position);
        Some(wait)
    }

    /// Stops a program that can only wait for something from outside, if the
    /// recording has nothing for it.
    pub fn check_idle(&mut self) {
        let has_more = match self.entries.front() {
            Some(Entry::Arrival { look, .. }) if self.is_exact => *look > self.looks,
            _ => !self.is_exact && self.next_arrival(true).is_some(),
        };
        if has_more {
            return;
        }
        let message = match self.entries.is_empty() {
            true => "the recording ends here, before the program",
            false => "the program waits for something that the recording doesn't have",
        };
        self.stop(message.to_string());
    }

    fn finish(&mut self, failure: Option<&str>) -> bool {
        if self.stopped.is_some() {
            return false;
        }
        let question = self.entries.iter().find_map(|entry| match entry {
            Entry::Question { call, .. } => Some(call.to_string()),
            Entry::Arrival { .. } => None,
        });
        if let Some(call) = question {
            self.is_different = true;
            eprintln!("replay: the program ends, but in the recording it asks for {call}");
        }
        for (kind, mut left) in std::mem::take(&mut self.actions) {
            if let Some((call, _)) = left.pop_front() {
                self.report(
                    kind,
                    &format!("  recorded: {call}\n  now:      nothing more"),
                );
            }
        }
        if let Some(request) = self.responses.keys().min() {
            self.is_different = true;
            eprintln!("replay: there is no response to request {request} now");
        }
        if let Some(before) = &self.end
            && before.as_deref() != failure
        {
            self.is_different = true;
            let describe = |end: Option<&str>| match end {
                Some(message) => format!("error: {message}"),
                None => "no error".to_string(),
            };
            let (before, now) = (describe(before.as_deref()), describe(failure));
            eprintln!(
                "replay: the program ends in another way\n  recorded: {before}\n  now:      {now}"
            );
        }
        !self.is_different
    }
}

impl Tape {
    /// Goes on to the next look at what has arrived.
    pub fn look(&mut self) {
        match self {
            Tape::Record(recorder) => recorder.looks += 1,
            Tape::Replay(replayer) => replayer.looks += 1,
        }
    }

    /// Something arrives: from the network, or from the recording.
    pub fn arrival(&mut self, live: Option<Event>, is_idle: bool) -> Option<Event> {
        match self {
            Tape::Record(recorder) => {
                recorder.arrived(live.as_ref()?);
                live
            }
            Tape::Replay(replayer) => replayer.arrival(is_idle),
        }
    }

    /// A server starts, with these routes.
    pub fn serve(&mut self, routes: Vec<String>) {
        match self {
            Tape::Record(recorder) => recorder.routes.push(routes),
            Tape::Replay(replayer) => replayer.routes.push(routes),
        }
    }

    pub fn respond(&mut self, request: u64, response: &Response) {
        match self {
            Tape::Record(recorder) => {
                let line = Line::new("event", "response").plain("request", request);
                recorder.write(line.response(response));
            }
            Tape::Replay(replayer) => replayer.respond(request, response),
        }
    }

    /// Why the replay can't go on.
    pub fn stopped(&self) -> Option<&str> {
        match self {
            Tape::Record(_) => None,
            Tape::Replay(replayer) => replayer.stopped.as_deref(),
        }
    }

    /// Says how the program ended. False if the recording isn't complete, or
    /// the replay was different. It has told the user then.
    pub fn finish(&mut self, failure: Option<&str>) -> bool {
        match self {
            Tape::Record(recorder) => {
                let line = Line::new("event", "end");
                recorder.write(match failure {
                    Some(message) => line.text("error", message),
                    None => line,
                });
                if let Some(problem) = &recorder.problem {
                    eprintln!("error: {problem}");
                }
                recorder.problem.is_none()
            }
            Tape::Replay(replayer) => replayer.finish(failure),
        }
    }
}

/// How many characters are the same at the start of both.
fn common(a: &str, b: &str) -> usize {
    a.chars().zip(b.chars()).take_while(|(a, b)| a == b).count()
}

/// A line with the part of the text around this character.
fn excerpt(text: &str, position: usize) -> String {
    let count = text.chars().count();
    let start = match position {
        _ if count <= SHOWN => 0,
        position => position.saturating_sub(SHOWN_BEFORE),
    };
    let part: String = text.chars().skip(start).take(SHOWN).collect();
    let before = if start > 0 { "..." } else { "" };
    let after = if start + SHOWN < count { "..." } else { "" };
    format!("{before}{part}{after}")
        .replace('\r', "\\r")
        .replace('\n', "\\n")
}

fn compare(before: &Call, now: &Call) -> String {
    let (old, new) = (before.text(), now.text());
    let same = common(&old, &new);
    let (old, new) = (excerpt(&old, same), excerpt(&new, same));
    format!(
        "  recorded: {old} at {}\n  now:      {new} at {}",
        before.place, now.place
    )
}

/// The members of a line.
struct Members(Arc<Map>);

impl Members {
    fn read(line: &str) -> Result<Members> {
        match json::parse(line)? {
            Value::Map(map) => Ok(Members(map)),
            _ => unreachable!("it only reads objects"),
        }
    }

    fn get(&self, name: &str) -> Option<&Value> {
        self.0.entries.get(&Key::String(name.into()))
    }

    fn text(&self, name: &str) -> Result<String> {
        match self.get(name) {
            Some(Value::String(text)) => Ok(text.to_string()),
            _ => Err(format!("'{name}' has to be a text")),
        }
    }

    fn number(&self, name: &str) -> Result<u64> {
        let index = match self.get(name) {
            Some(Value::Number(number)) => number.to_index(),
            _ => None,
        };
        let number = index.and_then(|index| u64::try_from(index).ok());
        number.ok_or_else(|| format!("'{name}' has to be a whole number"))
    }

    fn list(&self, name: &str) -> Result<&[Value]> {
        match self.get(name) {
            Some(Value::Array(array)) => Ok(&array.items),
            _ => Err(format!("'{name}' has to be a list")),
        }
    }

    fn pairs(&self, name: &str) -> Result<Headers> {
        let pair = |item: &Value| match item {
            Value::Array(pair) => match &*pair.items {
                [Value::String(name), Value::String(value)] => {
                    Some((name.to_string(), value.to_string()))
                }
                _ => None,
            },
            _ => None,
        };
        let pairs: Option<Headers> = self.list(name)?.iter().map(pair).collect();
        pairs.ok_or_else(|| format!("'{name}' has to have pairs of texts"))
    }

    fn call(&self) -> Result<Call> {
        let name = self.text("call")?;
        let call = system_call(&name).ok_or_else(|| format!("unknown call '{name}'"))?;
        let argument = |item: &Value| match item {
            Value::String(text) => Ok(text.to_string()),
            _ => Err("'arguments' has to have texts".to_string()),
        };
        let arguments = self.list("arguments")?.iter().map(argument);
        Ok(Call {
            call,
            arguments: arguments.collect::<Result<_>>()?,
            place: self.text("place")?,
            request: match self.get("request") {
                Some(_) => self.number("request")?,
                None => 0,
            },
        })
    }

    fn answer(&self, call: SystemCall, id: Option<u64>) -> Result<Answer> {
        let value = match call {
            SystemCall::Serve => return Ok(Answer::Value(Value::Nil)),
            SystemCall::Send => return Ok(Answer::Later),
            SystemCall::Admit if id.is_some() => return Ok(Answer::Later),
            SystemCall::Admit => return self.decision().map(Answer::Decision),
            SystemCall::OptionFile => {
                let text = self.get("result").map(|_| self.text("result"));
                return Ok(Answer::Value(
                    text.transpose()?
                        .map_or(Value::Nil, |text| Value::String(text.into())),
                ));
            }
            _ => {
                let text = self.text("result")?;
                match call {
                    SystemCall::Now => Instant::from_rfc3339(&text).map(Value::Instant),
                    SystemCall::Since => Duration::parse(&text).map(Value::Duration),
                    SystemCall::Today => Date::parse(&text).map(Value::Date),
                    SystemCall::Random => Number::parse(&text).map(Value::Number),
                    _ => return Err(format!("'{}' has no answer", system_name(call))),
                }
            }
        };
        let value = value.ok_or("'result' has another form")?;
        Ok(Answer::Value(value))
    }

    fn response(&self) -> Result<Response> {
        let status = u16::try_from(self.number("status")?);
        Ok(Response {
            status: status.map_err(|_| "'status' is too big")?,
            headers: self.pairs("headers")?,
            body: self.text("body")?,
        })
    }

    fn decision(&self) -> Result<Decision> {
        let headers = self.pairs("headers")?.into_iter();
        let refusal = self.get("refusal").map(|_| self.text("refusal"));
        Ok(Decision {
            refusal: refusal.transpose()?.map(Into::into),
            headers: headers.map(|(name, value)| (name.into(), value)).collect(),
        })
    }
}
