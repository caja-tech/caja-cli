//! Accepts connections, each with a thread of its own, and answers them.

use std::fs::File;
use std::io::{self, ErrorKind, Read};
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, Shutdown, TcpListener, TcpStream};
use std::sync::mpsc::{self, Sender};
use std::sync::{Arc, Condvar, Mutex, PoisonError};
use std::time::{Duration, Instant, SystemTime};

use super::files::{self, http_date};
use super::routes::{Found, Routes, clean};
use super::wire::{Connection, Framing, Problem, framing, keeps_alive};
use super::{Event, Request, Response, decode, encode_url, header, is_token, parse_query};

// Without these, a client that sends nothing would keep its thread forever.
const HEAD_TIME: Duration = Duration::from_secs(5);
const BODY_TIME: Duration = Duration::from_secs(15);
const IDLE_TIME: Duration = Duration::from_secs(60);
/// For each piece of an answer.
const WRITE_TIME: Duration = Duration::from_secs(15);
const PIECE: usize = 64 * 1024;

const MOST_CONNECTIONS: usize = 1024;
const THREAD_STACK: usize = 256 * 1024;

/// Makes the server believe the client's address in a header. That is only
/// right behind a proxy that sets it, since anybody can send one.
const TRUST_PROXY_VARIABLE: &str = "CAJA_TRUST_PROXY";

struct Server {
    /// Its position in the interpreter.
    index: usize,
    routes: Routes,
    events: Sender<Event>,
    trusts_proxy: bool,
    connections: Mutex<usize>,
    has_room: Condvar,
}

/// Starts a server, which runs until the program ends.
pub fn listen(
    port: u16,
    routes: Routes,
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
    let server = Arc::new(Server {
        index,
        routes,
        events,
        trusts_proxy: std::env::var_os(TRUST_PROXY_VARIABLE).is_some_and(|v| !v.is_empty()),
        connections: Mutex::new(0),
        has_room: Condvar::new(),
    });
    std::thread::Builder::new()
        .spawn(move || accept(&listener, &server))
        .map_err(|error| format!("cannot start the server: {error}"))?;
    Ok(())
}

fn accept(listener: &TcpListener, server: &Arc<Server>) {
    loop {
        let place = Place::wait(server);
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
    fn wait(server: &Arc<Server>) -> Place {
        let count = server
            .connections
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        let mut count = server
            .has_room
            .wait_while(count, |count| *count >= MOST_CONNECTIONS)
            .unwrap_or_else(PoisonError::into_inner);
        *count += 1;
        Place(server.clone())
    }
}

impl Drop for Place {
    fn drop(&mut self) {
        *self
            .0
            .connections
            .lock()
            .unwrap_or_else(PoisonError::into_inner) -= 1;
        self.0.has_room.notify_one();
    }
}

/// Answers the requests of a connection, one after another.
fn serve(stream: TcpStream, ip: IpAddr, server: &Server) -> Result<(), Problem> {
    stream.set_nodelay(true)?;
    let mut connection = Connection::new(stream, Instant::now() + HEAD_TIME);
    loop {
        let (answer, only_head, keep) = match read(&mut connection, ip, server) {
            Ok((answer, only_head, keep)) => (answer, only_head, keep),
            Err(Problem::Closed) => return Ok(()),
            Err(Problem::Invalid(status)) => (Answer::error(status), false, false),
        };
        send(&mut connection, answer, only_head, keep)?;
        if !keep {
            return close(connection);
        }
        connection.deadline = Instant::now() + IDLE_TIME;
        if !connection.has_input() && connection.fill()? == 0 {
            return Ok(());
        }
        connection.deadline = Instant::now() + HEAD_TIME;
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
    let (reply, replies) = mpsc::channel();
    let event = Event::Request {
        server: server.index,
        route,
        request,
        reply,
    };
    // Both only fail when the program is about to end.
    server.events.send(event).map_err(|_| Problem::Closed)?;
    let response = replies.recv().map_err(|_| Problem::Closed)?;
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
