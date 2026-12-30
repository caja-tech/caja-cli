//! Answers questions about a program's domains over HTTP, and agents at `/mcp`.
//!
//! The server is the one for Caja programs. Each of its threads has the whole
//! program, and every question runs it from its beginning.

use std::io::{self, BufRead, Write};
use std::net::{IpAddr, Ipv4Addr, SocketAddr, TcpListener};
use std::path::PathBuf;
use std::sync::mpsc::{self, Receiver};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Duration;

use crate::ask::{self, Question};
use crate::http::routes::Routes;
use crate::http::server::{self, Answer, Desk, Guard};
use crate::http::{Event, Headers, Network, Request, Response, header};
use crate::mcp::{self, Server, Source, quote};
use crate::workers::{ExitOnPanic, thread_count};
use crate::{json, verify};

/// The token that a client has to send, if any.
const TOKEN_VARIABLE: &str = "CAJA_ORACLE_TOKEN";
/// So that nobody finds it by trying.
const SHORTEST_TOKEN: usize = 16;

const DEFAULT_PORT: u16 = 8080;

const ROUTES: [(&str, &str, Kind); 5] = [
    ("GET", "/describe", Kind::Describe),
    ("POST", "/verify/:name", Kind::Verify),
    ("POST", "/run/:name", Kind::Run),
    ("POST", "/generate/:name", Kind::Generate),
    ("POST", "/mcp", Kind::Mcp),
];

#[derive(Clone, Copy)]
enum Kind {
    Describe,
    Verify,
    Run,
    Generate,
    Mcp,
}

/// Where the program comes from.
#[derive(Clone)]
pub enum Origin {
    Text(Arc<str>),
    /// A file that `caja ask` writes again after a change. If it holds no IL,
    /// its text says why there is no program.
    File(PathBuf),
}

struct Options {
    address: SocketAddr,
    timeout: Duration,
    token: Option<String>,
}

/// Answers until it is asked to stop, and returns the exit code.
pub fn run(origin: Origin, arguments: &[String]) -> u8 {
    let token = std::env::var(TOKEN_VARIABLE).ok();
    let started = Options::read(arguments, token.filter(|token| !token.is_empty()))
        .and_then(|options| Ok((options, thread_count()?)));
    let (options, threads) = match started {
        Ok(started) => started,
        Err(problem) => {
            eprintln!("error: {problem}");
            return ask::NOT_ASKED;
        }
    };
    match start(origin, options, threads) {
        Ok(0) => 0,
        Ok(unfinished) => {
            eprintln!("error: {unfinished} requests didn't end in time");
            ask::FAILED
        }
        Err(problem) => {
            eprintln!("error: {problem}");
            ask::FAILED
        }
    }
}

/// Runs the server. Returns how many requests had no answer when it stopped.
fn start(origin: Origin, options: Options, threads: usize) -> Result<usize, String> {
    let address = options.address;
    let listener = TcpListener::bind(address)
        .map_err(|error| format!("cannot listen on {address}: {error}"))?;
    let address = listener.local_addr().map_err(|error| error.to_string())?;
    let checks = match origin {
        Origin::File(_) => Some(Arc::new(Checks::start())),
        Origin::Text(_) => None,
    };
    let networks: Vec<_> = (0..threads).map(|_| Network::default()).collect();
    let desk = Desk::new(0, networks.iter().map(Network::sender));
    for network in networks {
        let (origin, checks, timeout) = (origin.clone(), checks.clone(), options.timeout);
        std::thread::Builder::new()
            .spawn(move || answer_requests(&origin, checks.as_deref(), timeout, network))
            .map_err(|error| format!("cannot start the server: {error}"))?;
    }
    let mut routes = Routes::default();
    for (method, path, _) in ROUTES {
        routes.add(method, path)?;
    }
    let guard = guard(options.token, address.ip().is_loopback());
    let (sender, events) = mpsc::channel();
    server::listen_on(listener, Some(guard), routes, desk, 0, sender)?;
    eprintln!("Listening on http://{address}");
    loop {
        match events.recv() {
            Ok(Event::Stopped { unfinished, .. }) => return Ok(unfinished),
            Ok(_) => {}
            Err(_) => return Ok(0),
        }
    }
}

impl Options {
    fn read(arguments: &[String], token: Option<String>) -> Result<Options, String> {
        let (mut host, mut port) = (IpAddr::V4(Ipv4Addr::LOCALHOST), DEFAULT_PORT);
        let mut timeout = mcp::DEFAULT_TIMEOUT;
        let mut needs_token = true;
        let mut arguments = arguments.iter();
        while let Some(argument) = arguments.next() {
            let (option, value) = match argument.split_once('=') {
                Some((option, value)) => (option, Some(value)),
                None => (argument.as_str(), None),
            };
            let has_value = value.is_some();
            let mut value = || {
                let value = value.or_else(|| arguments.next().map(String::as_str));
                value.ok_or_else(|| format!("{option} needs a value"))
            };
            match option {
                "--port" => {
                    let value = value()?;
                    port = value
                        .parse()
                        .map_err(|_| format!("--port goes from 0 to 65535, not '{value}'"))?;
                }
                "--host" => {
                    let value = value()?;
                    let given = if value == "localhost" {
                        "127.0.0.1"
                    } else {
                        value
                    };
                    host = given.parse().map_err(|_| {
                        format!("--host is an IP address of this machine, such as 0.0.0.0 for all of them, not '{value}'")
                    })?;
                }
                "--timeout" => timeout = mcp::parse_timeout(value()?)?,
                "--no-token" if !has_value => needs_token = false,
                _ => {
                    let known = "--port, --host, --timeout and --no-token";
                    return Err(format!("'serve' doesn't take '{argument}', only {known}"));
                }
            }
        }
        match &token {
            Some(_) if !needs_token => {
                return Err(format!("use either --no-token or {TOKEN_VARIABLE}"));
            }
            Some(token) => {
                let is_visible = token.bytes().all(|b| b.is_ascii_graphic());
                if token.len() < SHORTEST_TOKEN || !is_visible {
                    return Err(format!(
                        "{TOKEN_VARIABLE} needs at least {SHORTEST_TOKEN} characters: letters, digits or signs, without spaces"
                    ));
                }
            }
            None if needs_token && !host.is_loopback() => {
                return Err(format!(
                    "others can reach {host}, so {TOKEN_VARIABLE} has to hold a token for them. Suggestion: use --no-token if everybody may ask"
                ));
            }
            None => {}
        }
        Ok(Options {
            address: SocketAddr::new(host, port),
            timeout,
            token,
        })
    }
}

/// Decides who may ask.
fn guard(token: Option<String>, is_local: bool) -> Guard {
    let refuse = |status: u16, problem: &str| {
        let body = error_json(problem);
        Answer::from(json_response(status, body))
    };
    Box::new(move |headers| {
        let host = header(headers, "Host").unwrap_or("");
        // Browsers say which website sends a request. It may only be this one.
        if let Some(origin) = header(headers, "Origin") {
            let origin = origin.split_once("://").map(|(_, origin)| origin);
            if !origin.is_some_and(|origin| origin.eq_ignore_ascii_case(host)) {
                return Some(refuse(403, "other websites can't ask"));
            }
        }
        if let Some(token) = &token {
            let given = header(headers, "Authorization").and_then(|given| {
                let (kind, given) = given.split_once(' ')?;
                kind.eq_ignore_ascii_case("Bearer").then_some(given.trim())
            });
            if !given.is_some_and(|given| is_same(given, token)) {
                let mut refused =
                    refuse(401, "this needs the header Authorization: Bearer <token>");
                refused.header("WWW-Authenticate", "Bearer");
                return Some(refused);
            }
        } else if is_local && !is_this_machine(host) {
            // A website can have a name that leads to this machine. For the
            // browser, it then asks its own server.
            return Some(refuse(403, "ask for localhost or 127.0.0.1"));
        }
        None
    })
}

/// Compares in a time that doesn't tell how much of it is right.
fn is_same(given: &str, token: &str) -> bool {
    let pairs = given.bytes().zip(token.bytes());
    let different = pairs.fold(0, |different, (a, b)| different | (a ^ b));
    given.len() == token.len() && std::hint::black_box(different) == 0
}

/// Whether a `Host` header names this machine from the inside.
fn is_this_machine(host: &str) -> bool {
    if let Ok(address) = host.parse::<SocketAddr>() {
        return address.ip().is_loopback();
    }
    let name = match host.rsplit_once(':') {
        Some((name, port)) if port.bytes().all(|b| b.is_ascii_digit()) => name,
        _ => host,
    };
    let address = name.trim_start_matches('[').trim_end_matches(']');
    name.eq_ignore_ascii_case("localhost")
        || address.parse().is_ok_and(|ip: IpAddr| ip.is_loopback())
}

/// Asks `caja` whether the source has changed, before each answer. It writes
/// the new program first, and answers then.
struct Checks(Mutex<Receiver<()>>);

impl Checks {
    fn start() -> Checks {
        let (sender, checked) = mpsc::channel();
        std::thread::spawn(move || {
            for _ in io::stdin().lock().lines().map_while(Result::ok) {
                let _ = sender.send(());
            }
            // Nobody could stop this one if `caja` is gone.
            std::process::exit(ask::FAILED.into());
        });
        Checks(Mutex::new(checked))
    }

    fn wait(&self) {
        let checked = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        let mut output = io::stdout().lock();
        let _ = writeln!(output, "check").and_then(|()| output.flush());
        let _ = checked.recv();
    }
}

/// The work of one thread.
fn answer_requests(
    origin: &Origin,
    checks: Option<&Checks>,
    timeout: Duration,
    mut network: Network,
) {
    let _exit = ExitOnPanic;
    let program;
    let source = match origin {
        Origin::Text(text) => {
            program = verify::load(text).expect("it was loaded before");
            Source::Program(&program, text.clone())
        }
        Origin::File(path) => Source::File(path.clone()),
    };
    let mut server = Server::new(source, timeout);
    loop {
        network.wait(None);
        while let Some(event) = network.take() {
            let Event::Request {
                route,
                request,
                reply,
                ..
            } = event
            else {
                continue;
            };
            if let Some(checks) = checks {
                checks.wait();
            }
            // It fails if the client is gone.
            let _ = reply.send(answer(&mut server, ROUTES[route].2, request));
        }
    }
}

fn answer(server: &mut Server, kind: Kind, request: Request) -> Response {
    if let Kind::Mcp = kind {
        return match server.receive_http(&request.body, &request.headers) {
            Some(reply) => json_response(reply.status, reply.text),
            None => Response {
                status: 202,
                headers: Headers::new(),
                body: String::new(),
            },
        };
    }
    let name = request.path_parameters.into_iter().next();
    let name = name.map(|(_, name)| name);
    let body = Some(request.body).filter(|body| !body.trim().is_empty());
    let question = match kind {
        Kind::Verify if body.is_none() => Err("verify needs data".to_string()),
        Kind::Verify | Kind::Run => Ok(Question {
            name,
            data: Some(body.unwrap_or_else(|| "{}".to_string())),
            ..Question::new(if let Kind::Run = kind {
                "run"
            } else {
                "verify"
            })
        }),
        Kind::Generate => read_options(name, body.as_deref()),
        _ => Ok(Question::new("describe")),
    };
    let question = match question {
        Ok(question) => question,
        Err(problem) => return json_response(400, error_json(&problem)),
    };
    server.refresh();
    match server.ask(&question, &Arc::default()) {
        Ok(answer) => {
            let status = match answer.code {
                ask::FAILED => 500,
                ask::NOT_ASKED => 400,
                // Data that breaks a rule is an answer like any other.
                _ => 200,
            };
            json_response(status, answer.data)
        }
        Err(problem) => {
            let problem = problem.strip_prefix("error: ").unwrap_or(&problem);
            json_response(500, error_json(problem))
        }
    }
}

/// Reads what `generate` can take besides the name.
fn read_options(name: Option<String>, body: Option<&str>) -> Result<Question, String> {
    let body = body.unwrap_or("{}");
    json::parse_any(body)?;
    if json::raw_fields(body).is_none() {
        return Err("the options for generate are an object".to_string());
    }
    mcp::read_question("generate", name, body)
}

fn error_json(problem: &str) -> String {
    format!(r#"{{"error":{}}}"#, quote(problem))
}

fn json_response(status: u16, body: String) -> Response {
    Response {
        status,
        headers: vec![("Content-Type".to_string(), "application/json".to_string())],
        body,
    }
}
