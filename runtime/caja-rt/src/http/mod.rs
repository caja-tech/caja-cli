//! HTTP/1.1, as section 9 of `docs/runtime/IL.md` describes it.
//!
//! The threads in here only move bytes. They never see a Caja value: requests
//! and answers reach an interpreter as an `Event`, and only those run Caja code.

pub mod client;
mod files;
pub mod guard;
pub mod limits;
mod redis;
pub mod routes;
pub mod server;
pub mod stop;
mod wire;

use std::collections::VecDeque;
use std::sync::mpsc::{self, Receiver, Sender};
use std::time::Duration;

use limits::Decision;

use crate::mcp;
use crate::memory::Update;

/// Names and values, in the order they were sent.
pub type Headers = Vec<(String, String)>;

#[derive(Debug)]
pub struct Request {
    pub method: String,
    pub path: String,
    pub path_parameters: Vec<(String, String)>,
    pub query: Vec<(String, String)>,
    pub headers: Headers,
    pub body: String,
    pub ip: String,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Response {
    pub status: u16,
    pub headers: Headers,
    pub body: String,
}

/// What a thread has for the interpreter.
pub enum Event {
    /// A request for a route of a server. Both count from 0.
    Request {
        server: usize,
        route: usize,
        request: Request,
        reply: Sender<Response>,
    },
    /// The call of a tool, as `Request` for a server that agents use.
    Call {
        server: usize,
        tool: usize,
        call: mcp::Call,
        limit: Duration,
        pending: server::Pending,
    },
    /// The answer to the client's request with this number, or `None` if there
    /// was a problem on the way.
    Answer {
        number: u64,
        response: Option<Response>,
    },
    /// What a limiter that asked Redis says about the request with this number.
    Decision { number: u64, decision: Decision },
    /// The task with this number may change a shared value now.
    Turn { number: u64, update: Update },
    /// The program was asked to stop, so this server takes no more requests.
    /// It gave up waiting for the answers to the unfinished ones.
    Stopped { server: usize, unfinished: usize },
    /// The program ends, and with it the thread that gets this.
    Ended,
}

/// The interpreter's end of what the threads do.
pub struct Network {
    sender: Sender<Event>,
    receiver: Receiver<Event>,
    received: VecDeque<Event>,
}

impl Default for Network {
    fn default() -> Network {
        let (sender, receiver) = mpsc::channel();
        Network {
            sender,
            receiver,
            received: VecDeque::new(),
        }
    }
}

impl Network {
    pub fn sender(&self) -> Sender<Event> {
        self.sender.clone()
    }

    /// Whether there is an event to take.
    pub fn has_event(&mut self) -> bool {
        self.received.extend(self.receiver.try_iter());
        !self.received.is_empty()
    }

    pub fn take(&mut self) -> Option<Event> {
        self.has_event();
        self.received.pop_front()
    }

    /// Waits for an event, but no longer than the limit.
    pub fn wait(&mut self, limit: Option<Duration>) {
        // It can't fail for another reason than time: `self` has a sender.
        let event = match limit {
            Some(limit) => self.receiver.recv_timeout(limit).ok(),
            None => self.receiver.recv().ok(),
        };
        self.received.extend(event);
    }
}

pub fn header<'a>(headers: &'a Headers, name: &str) -> Option<&'a str> {
    let mut found = headers.iter().filter(|(n, _)| n.eq_ignore_ascii_case(name));
    found.next().map(|(_, value)| value.as_str())
}

/// Whether text can be the name of a method or a header.
fn is_token(text: &str) -> bool {
    let is_allowed = |b: u8| b.is_ascii_alphanumeric() || b"!#$%&'*+-.^_`|~".contains(&b);
    !text.is_empty() && text.bytes().all(is_allowed)
}

/// Whether text can be the value of a header. A line break would start another
/// header.
fn is_header_value(text: &str) -> bool {
    !text.bytes().any(|b| b < b' ' && b != b'\t' || b == 0x7f)
}

/// Says what is wrong with a header that a program wants to send.
pub fn check_header(name: &str, value: &str) -> Result<(), String> {
    if !is_token(name) {
        return Err(format!("invalid header name '{name}'"));
    }
    if !is_header_value(value) {
        return Err(format!("the header '{name}' has a line break in its value"));
    }
    Ok(())
}

/// Writes a header's name as usual, like `X-Request-Id`.
fn usual_case(name: &str) -> String {
    let mut starts = true;
    let change = |c: char| {
        let changed = if starts {
            c.to_ascii_uppercase()
        } else {
            c.to_ascii_lowercase()
        };
        starts = c == '-';
        changed
    };
    name.chars().map(change).collect()
}

/// Replaces each `%41` by the byte it stands for. `None` if one is incomplete.
fn decode(text: &str, plus_is_space: bool) -> Option<String> {
    let mut bytes = Vec::with_capacity(text.len());
    let mut rest = text.as_bytes();
    while let Some((&first, after)) = rest.split_first() {
        rest = after;
        bytes.push(match first {
            b'%' => {
                let digit = |i: usize| char::from(*after.get(i)?).to_digit(16);
                let byte = digit(0)? * 16 + digit(1)?;
                rest = &after[2..];
                byte as u8
            }
            b'+' if plus_is_space => b' ',
            byte => byte,
        });
    }
    Some(String::from_utf8(bytes).unwrap_or_else(|e| String::from_utf8_lossy(e.as_bytes()).into()))
}

/// Reads `a=1&b=2`. A part that isn't encoded right is left out.
fn parse_query(text: &str) -> Vec<(String, String)> {
    let read = |part: &str| {
        let (name, value) = part.split_once('=').unwrap_or((part, ""));
        Some((decode(name, true)?, decode(value, true)?))
    };
    let parts = text.split('&').filter(|part| !part.is_empty());
    parts.filter_map(read).collect()
}

/// Encodes what a URL can't have as it is, such as spaces and line breaks.
fn encode_url(text: &str) -> String {
    let mut encoded = String::with_capacity(text.len());
    for byte in text.bytes() {
        if byte <= b' ' || byte >= 0x7f || b"\"<>\\^`{|}".contains(&byte) {
            encoded.push_str(&format!("%{byte:02X}"));
        } else {
            encoded.push(byte.into());
        }
    }
    encoded
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn decodes_and_encodes() {
        assert_eq!(decode("a%20b+c%C3%A9", false).unwrap(), "a b+cé");
        assert_eq!(decode("a+b%2B", true).unwrap(), "a b+");
        assert_eq!(decode("%FF", false).unwrap(), "\u{fffd}");
        for text in ["%", "%4", "%zz", "a%+1"] {
            assert_eq!(decode(text, false), None, "{text}");
        }
        assert_eq!(encode_url("/a b?c=é%20\r\n"), "/a%20b?c=%C3%A9%20%0D%0A");
        let query = parse_query("a=1&b&a=2+3&%=x&&=y&c=d=e");
        let query: Vec<_> = query.iter().map(|(n, v)| format!("{n}:{v}")).collect();
        assert_eq!(query, ["a:1", "b:", "a:2 3", ":y", "c:d=e"]);
    }

    #[test]
    fn checks_headers() {
        assert_eq!(usual_case("x-REQUEST-id"), "X-Request-Id");
        assert!(check_header("X-A", "é b\tc").is_ok());
        assert!(check_header("X A", "b").is_err());
        assert!(check_header("", "b").is_err());
        assert!(check_header("X-A", "b\r\nX-B: c").is_err());
    }
}
