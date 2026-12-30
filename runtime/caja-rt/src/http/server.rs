//! Accepts connections, each with a thread of its own, and answers them.

use std::fs::File;
use std::io::{self, ErrorKind, Read};
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, Shutdown, SocketAddr, TcpListener, TcpStream};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::mpsc::{self, Sender};
use std::sync::{Arc, Condvar, Mutex, MutexGuard, PoisonError};
use std::time::{Duration, Instant, SystemTime};

use super::files::{self, http_date};
use super::routes::{Found, Routes, clean};
use super::wire::{Connection, Framing, Problem, framing, keeps_alive};
use super::{Event, Request, Response, decode, encode_url, header, is_token, parse_query, stop};

// Without these, a client that sends nothing would keep its thread forever.
const HEAD_TIME: Duration = Duration::from_secs(5);
const BODY_TIME: Duration = Duration::from_secs(15);
const IDLE_TIME: Duration = Duration::from_secs(60);
/// For each piece of an answer.
const WRITE_TIME: Duration = Duration::from_secs(15);
const PIECE: usize = 64 * 1024;

/// For the requests that are there when the program is asked to stop.
const STOP_TIME: Duration = Duration::from_secs(10);

const MOST_CONNECTIONS: usize = 1024;
const THREAD_STACK: usize = 256 * 1024;

/// Makes the server believe the client's address in a header. That is only
/// right behind a proxy that sets it, since anybody can send one.
const TRUST_PROXY_VARIABLE: &str = "CAJA_TRUST_PROXY";

/// Gives each request to one of the interpreters that can answer it.
pub struct Desk {
    /// The server's position in each of them.
    server: usize,
    lines: Vec<Line>,
    /// Where to look first for the next request, so that all get some.
    next: AtomicUsize,
}

struct Line {
    events: Sender<Event>,
    /// The requests that aren't answered yet.
    open: Arc<AtomicUsize>,
}

impl Desk {
    pub fn new(server: usize, interpreters: impl IntoIterator<Item = Sender<Event>>) -> Desk {
        let line = |events| Line {
            events,
            open: Arc::default(),
        };
        Desk {
            server,
            lines: interpreters.into_iter().map(line).collect(),
            next: AtomicUsize::new(0),
        }
    }

    /// Has a request answered by the one with the fewest. `None` if the program
    /// is about to end.
    fn ask(&self, route: usize, request: Request) -> Option<Response> {
        let (reply, replies) = mpsc::channel();
        let _pending = self.pass(|server, pending| {
            let event = Event::Request {
                server,
                route,
                request,
                reply,
            };
            (event, pending)
        })?;
        replies.recv().ok()
    }

    /// Sends an event to the one with the fewest that aren't done. It isn't
    /// done until what `make` gets is dropped.
    pub fn pass<T>(&self, make: impl FnOnce(usize, Pending) -> (Event, T)) -> Option<T> {
        let first = self.next.fetch_add(1, Ordering::Relaxed) % self.lines.len();
        let (before, after) = self.lines.split_at(first);
        let line = after
            .iter()
            .chain(before)
            .min_by_key(|line| line.open.load(Ordering::Relaxed))?;
        line.open.fetch_add(1, Ordering::Relaxed);
        let (event, kept) = make(self.server, Pending(line.open.clone()));
        line.events.send(event).ok().map(|()| kept)
    }
}

/// Something that an interpreter still has to do.
pub struct Pending(Arc<AtomicUsize>);

impl Drop for Pending {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::Relaxed);
    }
}

/// Decides about a request by its headers, before anything else happens. An
/// answer refuses it.
pub type Guard = Box<dyn Fn(&super::Headers) -> Option<Answer> + Send + Sync>;

struct Server {
    guard: Option<Guard>,
    routes: Routes,
    desk: Desk,
    trusts_proxy: bool,
    state: Mutex<State>,
    /// Tells when the state has changed.
    changed: Condvar,
}

#[derive(Default)]
struct State {
    connections: usize,
    /// The connections with a request that isn't answered yet.
    busy: usize,
    is_stopping: bool,
}

impl Server {
    fn state(&self) -> MutexGuard<'_, State> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Changes the state, and wakes whoever waits for that.
    fn update(&self, change: impl FnOnce(&mut State)) {
        change(&mut self.state());
        self.changed.notify_all();
    }

    /// Takes no more connections, and waits for the requests that are there.
    /// Returns how many didn't end in time.
    fn stop(&self, address: SocketAddr) -> usize {
        self.update(|state| state.is_stopping = true);
        // The thread that accepts connections only looks after the next one.
        let _ = TcpStream::connect_timeout(&address, Duration::from_secs(1));
        let is_busy = |state: &mut State| state.busy > 0;
        let waited = self
            .changed
            .wait_timeout_while(self.state(), STOP_TIME, is_busy);
        waited.unwrap_or_else(PoisonError::into_inner).0.busy
    }
}

/// Starts a server, which runs until the program is asked to stop. The events
/// go to the interpreter that started it, where it has this position.
pub fn listen(
    port: u16,
    routes: Routes,
    desk: Desk,
    index: usize,
    events: Sender<Event>,
) -> Result<(), String> {
    // The first also accepts connections to addresses of the old kind, except
    // on machines without the new one.
    let listener = TcpListener::bind((Ipv6Addr::UNSPECIFIED, port))
        .or_else(|error| match error.kind() {
            ErrorKind::AddrInUse | ErrorKind::PermissionDenied => Err(error),
            _ => TcpListener::bind((Ipv4Addr::UNSPECIFIED, port)),
        })
        .map_err(|error| format!("cannot listen on port {port}: {error}"))?;
    listen_on(listener, None, routes, desk, index, events)
}

/// The same for a listener that is there already, maybe with a guard.
pub fn listen_on(
    listener: TcpListener,
    guard: Option<Guard>,
    routes: Routes,
    desk: Desk,
    index: usize,
    events: Sender<Event>,
) -> Result<(), String> {
    let server = Arc::new(Server {
        guard,
        routes,
        desk,
        trusts_proxy: std::env::var_os(TRUST_PROXY_VARIABLE).is_some_and(|v| !v.is_empty()),
        state: Mutex::default(),
        changed: Condvar::new(),
    });
    let cannot_start = |error| format!("cannot start the server: {error}");
    let mut address = listener.local_addr().map_err(cannot_start)?;
    if address.ip().is_unspecified() {
        address.set_ip(match address {
            SocketAddr::V4(_) => Ipv4Addr::LOCALHOST.into(),
            SocketAddr::V6(_) => Ipv6Addr::LOCALHOST.into(),
        });
    }
    stop::prepare()?;
    let stopping = server.clone();
    std::thread::Builder::new()
        .spawn(move || {
            stop::wait();
            let unfinished = stopping.stop(address);
            // It fails if the program has ended by itself.
            let _ = events.send(Event::Stopped {
                server: index,
                unfinished,
            });
        })
        .map_err(cannot_start)?;
    std::thread::Builder::new()
        .spawn(move || accept(&listener, &server))
        .map_err(cannot_start)?;
    Ok(())
}

fn accept(listener: &TcpListener, server: &Arc<Server>) {
    while let Some(place) = Place::wait(server) {
        match listener.accept() {
            Ok((stream, address)) => {
                let thread = std::thread::Builder::new().stack_size(THREAD_STACK);
                // If it can't start, the connection closes.
                let _ = thread.spawn(move || {
                    let ip = address.ip().to_canonical();
                    // What goes wrong here is the client's business.
                    let _ = serve(stream, ip, &place.0);
                });
            }
            // Probably too many open files. It gets better when others close.
            Err(_) => std::thread::sleep(Duration::from_millis(20)),
        }
    }
}

/// One of the connections a server can have, until it is dropped.
struct Place(Arc<Server>);

impl Place {
    /// Waits for a place. There is none in a server that stops.
    fn wait(server: &Arc<Server>) -> Option<Place> {
        let is_full =
            |state: &mut State| state.connections >= MOST_CONNECTIONS && !state.is_stopping;
        let mut state = server
            .changed
            .wait_while(server.state(), is_full)
            .unwrap_or_else(PoisonError::into_inner);
        if state.is_stopping {
            return None;
        }
        state.connections += 1;
        Some(Place(server.clone()))
    }
}

impl Drop for Place {
    fn drop(&mut self) {
        self.0.update(|state| state.connections -= 1);
    }
}

/// A request that a server is working on, until it is dropped.
struct Work<'a>(&'a Server);

impl Work<'_> {
    fn start(server: &Server) -> Work<'_> {
        server.state().busy += 1;
        Work(server)
    }
}

impl Drop for Work<'_> {
    fn drop(&mut self) {
        self.0.update(|state| state.busy -= 1);
    }
}

/// Answers the requests of a connection, one after another.
fn serve(stream: TcpStream, ip: IpAddr, server: &Server) -> Result<(), Problem> {
    stream.set_nodelay(true)?;
    let mut connection = Connection::new(stream, Instant::now() + HEAD_TIME);
    loop {
        if !connection.has_input() && connection.fill()? == 0 {
            return Ok(());
        }
        let _work = Work::start(server);
        connection.deadline = Instant::now() + HEAD_TIME;
        let (answer, only_head, keep) = match read(&mut connection, ip, server) {
            Ok((answer, only_head, keep)) => (answer, only_head, keep),
            Err(Problem::Closed) => return Ok(()),
            Err(Problem::Invalid(status)) => (Answer::error(status), false, false),
        };
        let keep = keep && !server.state().is_stopping;
        send(&mut connection, answer, only_head, keep)?;
        if !keep {
            return close(connection);
        }
        connection.deadline = Instant::now() + IDLE_TIME;
    }
}

/// Closes a connection so that the client can still read the answer. If there
/// were bytes nobody read, the system would throw it away.
fn close(mut connection: Connection<TcpStream>) -> Result<(), Problem> {
    connection.stream.shutdown(Shutdown::Write)?;
    connection.deadline = Instant::now() + Duration::from_millis(500);
    while connection.fill()? > 0 {
        connection.discard();
    }
    Ok(())
}

/// Reads a request and finds its answer. Also tells whether to send the head
/// of it only, and whether to keep the connection.
fn read(
    connection: &mut Connection<TcpStream>,
    ip: IpAddr,
    server: &Server,
) -> Result<(Answer, bool, bool), Problem> {
    let invalid = Problem::Invalid(400);
    let head = connection.head()?;
    let mut parts = head.start.split(' ');
    let (Some(method), Some(target), Some(version), None) =
        (parts.next(), parts.next(), parts.next(), parts.next())
    else {
        return Err(invalid);
    };
    if !matches!(version, "HTTP/1.1" | "HTTP/1.0") {
        return Err(Problem::Invalid(505));
    }
    let hosts = head
        .headers
        .iter()
        .filter(|(name, _)| name == "Host")
        .count();
    if !is_token(method) || hosts > 1 || hosts == 0 && version == "HTTP/1.1" {
        return Err(invalid);
    }
    let body_framing = framing(&head.headers)?;
    if version == "HTTP/1.0" && body_framing == Some(Framing::Chunked) {
        return Err(invalid);
    }
    if let Some(refused) = server.guard.as_ref().and_then(|guard| guard(&head.headers)) {
        // Nobody reads the body, so the connection can't go on.
        return Ok((refused, method == "HEAD", false));
    }
    connection.deadline = Instant::now() + BODY_TIME;
    if version == "HTTP/1.1"
        && header(&head.headers, "Expect").is_some_and(|v| v.eq_ignore_ascii_case("100-continue"))
    {
        connection.write(b"HTTP/1.1 100 Continue\r\n\r\n")?;
    }
    let body = connection.body(&body_framing.unwrap_or(Framing::Length(0)))?;

    // A proxy's client sends the whole URL.
    let target = match target.split_once("://") {
        Some((scheme, rest)) if !scheme.contains('/') => {
            rest.find('/').map_or("/", |start| &rest[start..])
        }
        _ => target,
    };
    let (path, query) = target.split_once('?').unwrap_or((target, ""));
    if !path.starts_with('/') {
        return Err(invalid);
    }
    let only_head = method == "HEAD";
    let keep = keeps_alive(version, &head.headers);
    let done = |answer| Ok((answer, only_head, keep));
    let redirect = |path: &str| {
        let mark = if query.is_empty() { "" } else { "?" };
        let mut answer = Answer::error(301);
        // Browsers take a backslash for a slash, and two at the start for
        // another site.
        answer.header("Location", &encode_url(&format!("{path}{mark}{query}")));
        done(answer)
    };
    let cleaned = clean(path);
    if cleaned != path {
        return redirect(&cleaned);
    }
    let (route, path_parameters) = match server.routes.find(method, path).ok_or(invalid)? {
        Found::Route(route, parameters) => (route, parameters),
        Found::File(folder, parts) => {
            let answer = files::serve(folder, &parts, &head.headers);
            if answer.needs_slash {
                return redirect(&format!("{path}/"));
            }
            return done(answer);
        }
        Found::WithSlash => return redirect(&format!("{path}/")),
        Found::OtherMethod(methods) => {
            let mut answer = Answer::error(405);
            answer.header("Allow", &methods.join(", "));
            return done(answer);
        }
        Found::Nothing => return done(Answer::error(404)),
    };
    let ip = client_ip(ip, server, &head.headers);
    let mut headers = head.headers;
    headers.retain(|(name, _)| name != "Host");
    let request = Request {
        method: method.to_string(),
        path: decode(path, false).ok_or(Problem::Invalid(400))?,
        path_parameters,
        query: parse_query(query),
        headers,
        body: String::from_utf8(body)
            .unwrap_or_else(|e| String::from_utf8_lossy(e.as_bytes()).into()),
        ip,
    };
    let response = server.desk.ask(route, request).ok_or(Problem::Closed)?;
    done(Answer::from(response))
}

fn client_ip(ip: IpAddr, server: &Server, headers: &super::Headers) -> String {
    let given = |name| {
        let value = header(headers, name).unwrap_or("");
        let first = value.split(',').next().unwrap_or("").trim();
        (!first.is_empty()).then(|| first.to_string())
    };
    let given = if server.trusts_proxy {
        given("X-Forwarded-For").or_else(|| given("X-Real-Ip"))
    } else {
        None
    };
    given.unwrap_or_else(|| ip.to_string())
}

pub enum Content {
    Text(String),
    /// This many bytes from where the file is.
    File(File, u64),
}

/// What goes back to the client.
pub struct Answer {
    pub status: u16,
    headers: super::Headers,
    pub content: Content,
    /// The path is right, but for a slash at its end.
    pub needs_slash: bool,
}

impl Answer {
    pub fn new(status: u16) -> Answer {
        Answer {
            status,
            headers: Vec::new(),
            content: Content::Text(String::new()),
            needs_slash: false,
        }
    }

    /// An answer that only says what its status means.
    pub fn error(status: u16) -> Answer {
        let text = match status {
            404 => "404 page not found\n".to_string(),
            status => format!("{}\n", reason(status)),
        };
        Answer {
            content: Content::Text(text),
            ..Answer::new(status)
        }
    }

    pub fn with_slash() -> Answer {
        Answer {
            needs_slash: true,
            ..Answer::new(301)
        }
    }

    pub fn header(&mut self, name: &str, value: &str) {
        self.headers.push((name.to_string(), value.to_string()));
    }
}

impl From<Response> for Answer {
    fn from(response: Response) -> Answer {
        Answer {
            headers: response.headers,
            content: Content::Text(response.body),
            ..Answer::new(response.status)
        }
    }
}

fn send(
    connection: &mut Connection<TcpStream>,
    answer: Answer,
    only_head: bool,
    keep: bool,
) -> io::Result<()> {
    let has_body = !matches!(answer.status, 204 | 304);
    let length = match &answer.content {
        Content::Text(text) => text.len() as u64,
        Content::File(_, length) => *length,
    };
    let mut head = format!("HTTP/1.1 {} {}\r\n", answer.status, reason(answer.status));
    let mut add = |name: &str, value: &str| {
        head.push_str(&format!("{name}: {value}\r\n"));
    };
    for (name, value) in &answer.headers {
        // The connection is this side's business.
        let is_ours = ["Content-Length", "Transfer-Encoding", "Connection", "Date"];
        if !is_ours.iter().any(|ours| ours.eq_ignore_ascii_case(name)) {
            add(name, value);
        }
    }
    if has_body {
        add("Content-Length", &length.to_string());
        if let Content::Text(text) = &answer.content
            && header(&answer.headers, "Content-Type").is_none()
        {
            add("Content-Type", guess_type(text));
        }
    }
    if let Some(date) = http_date(SystemTime::now()) {
        add("Date", &date);
    }
    // Clients that use HTTP/1.0 only keep a connection if this says so.
    add("Connection", if keep { "keep-alive" } else { "close" });
    head.push_str("\r\n");
    let mut head = head.into_bytes();
    connection.deadline = Instant::now() + WRITE_TIME;
    if only_head || !has_body {
        return connection.write(&head);
    }
    match answer.content {
        Content::Text(text) => {
            // One write for a small answer.
            let first = text.len().min(PIECE);
            head.extend_from_slice(&text.as_bytes()[..first]);
            connection.write(&head)?;
            for piece in text.as_bytes()[first..].chunks(PIECE) {
                connection.deadline = Instant::now() + WRITE_TIME;
                connection.write(piece)?;
            }
        }
        Content::File(mut file, mut length) => {
            connection.write(&head)?;
            let mut piece = vec![0; PIECE];
            while length > 0 {
                let wanted = length.min(PIECE as u64) as usize;
                // If the file has become shorter, the connection must close:
                // the client waits for the length it was told.
                let count = file.read(&mut piece[..wanted])?;
                if count == 0 {
                    return Err(ErrorKind::UnexpectedEof.into());
                }
                connection.deadline = Instant::now() + WRITE_TIME;
                connection.write(&piece[..count])?;
                length -= count as u64;
            }
        }
    }
    Ok(())
}

/// The type of a body whose program doesn't say.
fn guess_type(text: &str) -> &'static str {
    const TAGS: [&str; 17] = [
        "<!doctype html",
        "<html",
        "<head",
        "<script",
        "<iframe",
        "<h1",
        "<div",
        "<font",
        "<table",
        "<a",
        "<style",
        "<title",
        "<b",
        "<body",
        "<br",
        "<p",
        "<!--",
    ];
    let start = text.trim_start().as_bytes();
    let is_html = TAGS.iter().any(|tag| {
        let has_tag = start
            .get(..tag.len())
            .is_some_and(|s| s.eq_ignore_ascii_case(tag.as_bytes()));
        has_tag && (*tag == "<!--" || matches!(start.get(tag.len()), Some(b' ' | b'>')))
    });
    if is_html {
        "text/html; charset=utf-8"
    } else if start.starts_with(b"<?xml") {
        "text/xml; charset=utf-8"
    } else {
        "text/plain; charset=utf-8"
    }
}

fn reason(status: u16) -> &'static str {
    match status {
        200 => "OK",
        201 => "Created",
        202 => "Accepted",
        204 => "No Content",
        206 => "Partial Content",
        301 => "Moved Permanently",
        302 => "Found",
        303 => "See Other",
        304 => "Not Modified",
        307 => "Temporary Redirect",
        308 => "Permanent Redirect",
        400 => "Bad Request",
        401 => "Unauthorized",
        403 => "Forbidden",
        404 => "Not Found",
        405 => "Method Not Allowed",
        409 => "Conflict",
        410 => "Gone",
        413 => "Content Too Large",
        415 => "Unsupported Media Type",
        416 => "Range Not Satisfiable",
        422 => "Unprocessable Content",
        429 => "Too Many Requests",
        431 => "Request Header Fields Too Large",
        500 => "Internal Server Error",
        501 => "Not Implemented",
        502 => "Bad Gateway",
        503 => "Service Unavailable",
        504 => "Gateway Timeout",
        505 => "HTTP Version Not Supported",
        _ => "",
    }
}
