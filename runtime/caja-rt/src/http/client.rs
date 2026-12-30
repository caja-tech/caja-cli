//! Sends requests. Each one has a thread and a connection of its own.

use std::io::{self, ErrorKind};
use std::net::{SocketAddr, TcpStream, ToSocketAddrs};
use std::sync::mpsc::{self, Sender};
use std::sync::{Arc, OnceLock};
use std::time::{Duration, Instant};

use rustls::pki_types::ServerName;
use rustls::{ClientConfig, ClientConnection, RootCertStore, StreamOwned};

use super::wire::{Connection, Framing, Problem, Stream, framing};
use super::{Event, Headers, Response, check_header, encode_url, header};

/// For a whole request, with the ones it is sent on to.
const TIME: Duration = Duration::from_secs(15);
const MOST_REDIRECTS: usize = 10;

/// What a program's `http.Client` stands for.
#[derive(Clone, Debug)]
pub struct Client {
    base: String,
    headers: Headers,
}

impl Client {
    pub fn new(base: &str, headers: Headers) -> Result<Client, String> {
        Url::parse(base).map_err(|reason| format!("invalid URL '{base}': {reason}"))?;
        for (name, value) in &headers {
            check_header(name, value)?;
        }
        Ok(Client {
            base: base.to_string(),
            headers,
        })
    }

    pub fn url(&self, endpoint: &str) -> String {
        let base = self.base.strip_suffix('/').unwrap_or(&self.base);
        format!("{base}/{}", endpoint.strip_prefix('/').unwrap_or(endpoint))
    }

    /// Sends a request. The answer comes as an event with this number.
    pub fn send(
        &self,
        method: &str,
        endpoint: &str,
        body: &str,
        number: u64,
        events: Sender<Event>,
    ) -> Result<(), String> {
        let url = self.url(endpoint);
        let headers = self.headers.clone();
        let (method, body) = (method.to_string(), body.to_string());
        let run = move || {
            let response = exchange(method, &url, headers, body);
            // Nobody is there any more if the program has ended.
            let _ = events.send(Event::Answer { number, response });
        };
        match std::thread::Builder::new().spawn(run) {
            Ok(_) => Ok(()),
            Err(error) => Err(format!("cannot start a request: {error}")),
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
struct Url {
    is_secure: bool,
    /// Without the brackets around an address.
    host: String,
    port: u16,
    /// With the query, and encoded.
    path: String,
}

impl Url {
    fn parse(text: &str) -> Result<Url, &'static str> {
        const WANTED: &str = "it has to start with http:// or https://";
        let (scheme, rest) = text.split_once("://").ok_or(WANTED)?;
        let is_secure = match scheme.to_ascii_lowercase().as_str() {
            "http" => false,
            "https" => true,
            _ => return Err(WANTED),
        };
        let end = rest.find(['/', '?', '#']).unwrap_or(rest.len());
        let (place, path) = rest.split_at(end);
        if place.contains('@') {
            return Err("send a user name in the Authorization header instead");
        }
        let (host, port) = match place.strip_prefix('[') {
            Some(place) => {
                let (host, port) = place.split_once(']').ok_or("a ']' is missing")?;
                if host.parse::<std::net::Ipv6Addr>().is_err() {
                    return Err("the address in brackets isn't valid");
                }
                (host, port)
            }
            None => {
                let (host, port) = place.split_at(place.find(':').unwrap_or(place.len()));
                let is_allowed = |c: char| c.is_ascii_alphanumeric() || "-._".contains(c);
                if host.is_empty() || !host.chars().all(is_allowed) {
                    return Err("it has no valid host");
                }
                (host, port)
            }
        };
        let port = match port.strip_prefix(':') {
            Some(digits) if digits.bytes().all(|b| b.is_ascii_digit()) => {
                digits.parse().map_err(|_| "its port isn't valid")?
            }
            None if port.is_empty() => {
                if is_secure {
                    443
                } else {
                    80
                }
            }
            _ => return Err("its port isn't valid"),
        };
        let path = encode_url(path.split('#').next().unwrap_or(""));
        let slash = if path.starts_with('/') { "" } else { "/" };
        Ok(Url {
            is_secure,
            host: host.to_string(),
            port,
            path: format!("{slash}{path}"),
        })
    }

    /// The URL that a `Location` header means.
    fn join(&self, location: &str) -> Option<Url> {
        let scheme = if self.is_secure { "https" } else { "http" };
        if let Some(rest) = location.strip_prefix("//") {
            return Url::parse(&format!("{scheme}://{rest}")).ok();
        }
        let before = location.split(['/', '?', '#']).next().unwrap_or("");
        if before.contains(':') {
            return Url::parse(location).ok();
        }
        let path = self.path.split('?').next().unwrap_or("/");
        let path = if location.starts_with('/') {
            location.to_string()
        } else if location.starts_with(['?', '#']) {
            format!("{path}{location}")
        } else {
            let folder = &path[..path.rfind('/').unwrap_or(0)];
            format!("{folder}/{location}")
        };
        let (path, query) = match path.split_once(['?', '#']) {
            Some((before, _)) => (before.to_string(), path[before.len()..].to_string()),
            None => (path, String::new()),
        };
        let path = super::routes::clean(&path) + &query;
        let path = path.split('#').next().unwrap_or("");
        Some(Url {
            path: encode_url(path),
            ..self.clone()
        })
    }

    fn has_same_origin(&self, other: &Url) -> bool {
        self.is_secure == other.is_secure
            && self.port == other.port
            && self.host.eq_ignore_ascii_case(&other.host)
    }

    fn host_header(&self) -> String {
        let host = if self.host.contains(':') {
            format!("[{}]", self.host)
        } else {
            self.host.clone()
        };
        match (self.is_secure, self.port) {
            (true, 443) | (false, 80) => host,
            (_, port) => format!("{host}:{port}"),
        }
    }
}

/// Sends a request, and again wherever the answer says. `None` if anything goes
/// wrong.
fn exchange(
    mut method: String,
    url: &str,
    mut headers: Headers,
    mut body: String,
) -> Option<Response> {
    let deadline = Instant::now() + TIME;
    let mut url = Url::parse(url).ok()?;
    for _ in 0..=MOST_REDIRECTS {
        let response = send_once(&method, &url, &headers, &body, deadline).ok()?;
        let keeps_method = matches!(response.status, 307 | 308);
        if !keeps_method && !matches!(response.status, 301..=303) {
            return Some(response);
        }
        let Some(location) = header(&response.headers, "Location") else {
            return Some(response);
        };
        let next = url.join(location)?;
        if !keeps_method {
            method = "GET".to_string();
            body = String::new();
        }
        // They can hold keys that are only meant for the first one.
        if !next.has_same_origin(&url) {
            headers.clear();
        }
        url = next;
    }
    None
}

fn send_once(
    method: &str,
    url: &Url,
    headers: &Headers,
    body: &str,
    deadline: Instant,
) -> Result<Response, Problem> {
    let stream = connect(url, deadline)?;
    stream.set_nodelay(true)?;
    if url.is_secure {
        let host = ServerName::try_from(url.host.clone()).map_err(|_| Problem::Closed)?;
        let session = ClientConnection::new(security(), host).map_err(|_| Problem::Closed)?;
        let stream = StreamOwned::new(session, stream);
        talk(
            Connection::new(stream, deadline),
            method,
            url,
            headers,
            body,
        )
    } else {
        talk(
            Connection::new(stream, deadline),
            method,
            url,
            headers,
            body,
        )
    }
}

impl Stream for StreamOwned<ClientConnection, TcpStream> {
    fn socket(&self) -> &TcpStream {
        &self.sock
    }
}

/// The certificates that this machine trusts.
fn security() -> Arc<ClientConfig> {
    static CONFIG: OnceLock<Arc<ClientConfig>> = OnceLock::new();
    let config = CONFIG.get_or_init(|| {
        let mut roots = RootCertStore::empty();
        roots.add_parsable_certificates(rustls_native_certs::load_native_certs().certs);
        let provider = Arc::new(rustls::crypto::aws_lc_rs::default_provider());
        let config = ClientConfig::builder_with_provider(provider)
            .with_safe_default_protocol_versions()
            .expect("the provider supports them");
        Arc::new(config.with_root_certificates(roots).with_no_client_auth())
    });
    config.clone()
}

fn connect(url: &Url, deadline: Instant) -> io::Result<TcpStream> {
    let left = || deadline.saturating_duration_since(Instant::now());
    // Looking up a name has no time limit of its own.
    let (sender, addresses) = mpsc::channel();
    let place = (url.host.clone(), url.port);
    std::thread::Builder::new().spawn(move || {
        let addresses = place.to_socket_addrs().map(Iterator::collect::<Vec<_>>);
        let _ = sender.send(addresses);
    })?;
    let addresses: Vec<SocketAddr> = addresses
        .recv_timeout(left())
        .map_err(|_| io::Error::from(ErrorKind::TimedOut))??;
    let mut problem = ErrorKind::NotFound.into();
    for (index, address) in addresses.iter().enumerate() {
        // Leave some time for the other addresses.
        let limit = left() / (addresses.len() - index) as u32;
        if limit.is_zero() {
            return Err(ErrorKind::TimedOut.into());
        }
        match TcpStream::connect_timeout(address, limit) {
            Ok(stream) => return Ok(stream),
            Err(error) => problem = error,
        }
    }
    Err(problem)
}

fn talk(
    mut connection: Connection<impl Stream>,
    method: &str,
    url: &Url,
    headers: &Headers,
    body: &str,
) -> Result<Response, Problem> {
    let mut request = format!("{method} {} HTTP/1.1\r\n", url.path);
    let mut add = |name: &str, value: &str| {
        request.push_str(&format!("{name}: {value}\r\n"));
    };
    if header(headers, "Host").is_none() {
        add("Host", &url.host_header());
    }
    if header(headers, "User-Agent").is_none() {
        add("User-Agent", "caja");
    }
    for (name, value) in headers {
        let is_ours = ["Content-Length", "Transfer-Encoding", "Connection"];
        if !is_ours.iter().any(|ours| ours.eq_ignore_ascii_case(name)) {
            add(name, value);
        }
    }
    if !body.is_empty() || matches!(method, "POST" | "PUT" | "PATCH") {
        add("Content-Length", &body.len().to_string());
    }
    add("Connection", "close");
    request.push_str("\r\n");
    request.push_str(body);
    // A server may answer, and close, before it has read everything.
    let sent = connection.write(request.as_bytes());

    loop {
        let head = match (connection.head(), &sent) {
            (Err(_), Err(_)) => return Err(Problem::Closed),
            (head, _) => head?,
        };
        let status = head
            .start
            .strip_prefix("HTTP/1.")
            .and_then(|rest| rest.get(2..5));
        let status = status.filter(|digits| digits.bytes().all(|b| b.is_ascii_digit()));
        let status: u16 = status
            .and_then(|digits| digits.parse().ok())
            .ok_or(Problem::Closed)?;
        if matches!(status, 100..=199) {
            // The actual answer is still to come.
            continue;
        }
        let body = if matches!(status, 204 | 304) {
            Vec::new()
        } else {
            let framing = framing(&head.headers)?.unwrap_or(Framing::UntilClosed);
            connection.body(&framing)?
        };
        return Ok(Response {
            status,
            headers: head.headers,
            body: String::from_utf8(body)
                .unwrap_or_else(|e| String::from_utf8_lossy(e.as_bytes()).into()),
        });
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn text(url: &Url) -> String {
        let scheme = if url.is_secure { "https" } else { "http" };
        format!("{scheme}://{}|{}|{}", url.host_header(), url.port, url.path)
    }

    #[test]
    fn reads_urls() {
        for (url, want) in [
            ("http://a.com", "http://a.com|80|/"),
            ("HTTPS://a.com/b c?d#e", "https://a.com|443|/b%20c?d"),
            ("http://a.com:8080?x=1", "http://a.com:8080|8080|/?x=1"),
            ("http://[::1]:90/", "http://[::1]:90|90|/"),
        ] {
            assert_eq!(text(&Url::parse(url).unwrap()), want);
        }
        for url in [
            "a.com",
            "ftp://a.com",
            "http://",
            "http://a b",
            "http://a:b@c.com",
            "http://a:x",
            "http://a:99999",
            "http://a:",
            "http://[::1",
            "http://[x]",
            "http://a\r\nb",
        ] {
            assert!(Url::parse(url).is_err(), "{url}");
        }
    }

    #[test]
    fn follows_locations() {
        let url = Url::parse("https://a.com:8443/b/c?d=1").unwrap();
        for (location, want) in [
            ("/x?y", "https://a.com:8443|8443|/x?y"),
            ("x", "https://a.com:8443|8443|/b/x"),
            ("../x/#part", "https://a.com:8443|8443|/x/"),
            ("?e", "https://a.com:8443|8443|/b/c?e"),
            (
                "/go?to=http://c.com/",
                "https://a.com:8443|8443|/go?to=http://c.com/",
            ),
            ("//b.com/x", "https://b.com|443|/x"),
            ("http://b.com", "http://b.com|80|/"),
        ] {
            assert_eq!(text(&url.join(location).unwrap()), want, "{location}");
        }
        assert_eq!(url.join("ftp://a.com"), None);
        assert_eq!(url.join("javascript:alert(1)"), None);
    }
}
