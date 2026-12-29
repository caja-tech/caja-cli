//! What HTTP messages look like on a connection. This is strict where two
//! programs could disagree about where a message ends.

use std::io::{self, ErrorKind, Read, Write};
use std::net::TcpStream;
use std::time::{Duration, Instant};

use super::{Headers, header, is_header_value, is_token, usual_case};

const HEAD_LIMIT: usize = 64 * 1024;
pub const BODY_LIMIT: usize = 64 * 1024 * 1024;

/// Why reading a message ended early.
#[derive(Debug, PartialEq, Eq)]
pub enum Problem {
    /// The other side is gone or too slow.
    Closed,
    /// It isn't valid HTTP. This is the status that says so.
    Invalid(u16),
}

type Result<T> = std::result::Result<T, Problem>;

const INVALID: Problem = Problem::Invalid(400);

impl From<io::Error> for Problem {
    fn from(_: io::Error) -> Problem {
        Problem::Closed
    }
}

/// A connection, or what encrypts one.
pub trait Stream: Read + Write {
    fn socket(&self) -> &TcpStream;
}

impl Stream for TcpStream {
    fn socket(&self) -> &TcpStream {
        self
    }
}

pub struct Connection<S> {
    pub stream: S,
    /// What was read and not used yet.
    buffer: Vec<u8>,
    /// Reading and writing fail after this.
    pub deadline: Instant,
}

/// The first line and the headers.
#[derive(Debug)]
pub struct Head {
    pub start: String,
    pub headers: Headers,
}

/// How to tell where the body ends.
#[derive(Debug, PartialEq, Eq)]
pub enum Framing {
    Length(usize),
    Chunked,
    UntilClosed,
}

impl<S: Stream> Connection<S> {
    pub fn new(stream: S, deadline: Instant) -> Connection<S> {
        Connection {
            stream,
            buffer: Vec::new(),
            deadline,
        }
    }

    /// The time left, which is never zero.
    fn left(&self) -> io::Result<Duration> {
        let left = self.deadline.saturating_duration_since(Instant::now());
        if left.is_zero() {
            return Err(ErrorKind::TimedOut.into());
        }
        Ok(left)
    }

    /// Reads more. Returns how much, and 0 at the end.
    pub fn fill(&mut self) -> io::Result<usize> {
        let mut chunk = [0; 16 * 1024];
        loop {
            let left = self.left()?;
            self.stream.socket().set_read_timeout(Some(left))?;
            match self.stream.read(&mut chunk) {
                Err(error) if error.kind() == ErrorKind::Interrupted => {}
                result => {
                    let count = result?;
                    self.buffer.extend_from_slice(&chunk[..count]);
                    return Ok(count);
                }
            }
        }
    }

    fn fill_more(&mut self) -> Result<()> {
        match self.fill()? {
            0 => Err(Problem::Closed),
            _ => Ok(()),
        }
    }

    /// Forgets what was read and not used.
    pub fn discard(&mut self) {
        self.buffer.clear();
    }

    pub fn has_input(&self) -> bool {
        !self.buffer.is_empty()
    }

    pub fn write(&mut self, mut bytes: &[u8]) -> io::Result<()> {
        while !bytes.is_empty() {
            let left = self.left()?;
            self.stream.socket().set_write_timeout(Some(left))?;
            match self.stream.write(bytes) {
                Ok(0) => return Err(ErrorKind::WriteZero.into()),
                Ok(count) => bytes = &bytes[count..],
                Err(error) if error.kind() == ErrorKind::Interrupted => {}
                Err(error) => return Err(error),
            }
        }
        self.stream.flush()
    }

    /// Takes a line, without its end.
    fn line(&mut self, limit: usize) -> Result<Vec<u8>> {
        let mut searched = 0;
        loop {
            if let Some(end) = self.buffer[searched..].iter().position(|&b| b == b'\n') {
                let end = searched + end;
                let mut line: Vec<u8> = self.buffer.drain(..=end).collect();
                line.pop();
                if line.pop() != Some(b'\r') || line.contains(&b'\r') {
                    return Err(INVALID);
                }
                return Ok(line);
            }
            searched = self.buffer.len();
            if searched > limit {
                return Err(Problem::Invalid(431));
            }
            self.fill_more()?;
        }
    }

    pub fn head(&mut self) -> Result<Head> {
        let mut start = self.line(HEAD_LIMIT)?;
        if start.is_empty() {
            // Some clients send a line break after a body.
            start = self.line(HEAD_LIMIT)?;
        }
        let start = String::from_utf8(start).map_err(|_| INVALID)?;
        let mut size = start.len();
        let mut headers = Vec::new();
        loop {
            let line = self.line(HEAD_LIMIT)?;
            if line.is_empty() {
                return Ok(Head { start, headers });
            }
            size += line.len();
            if size > HEAD_LIMIT {
                return Err(Problem::Invalid(431));
            }
            let line = String::from_utf8_lossy(&line);
            let (name, value) = line.split_once(':').ok_or(INVALID)?;
            let value = value.trim_matches([' ', '\t']);
            if !is_token(name) || !is_header_value(value) {
                return Err(INVALID);
            }
            headers.push((usual_case(name), value.to_string()));
        }
    }

    pub fn body(&mut self, framing: &Framing) -> Result<Vec<u8>> {
        match framing {
            Framing::Length(length) => self.exactly(*length),
            Framing::Chunked => self.chunks(),
            Framing::UntilClosed => {
                while self.fill()? > 0 {
                    if self.buffer.len() > BODY_LIMIT {
                        return Err(Problem::Invalid(413));
                    }
                }
                Ok(std::mem::take(&mut self.buffer))
            }
        }
    }

    fn exactly(&mut self, length: usize) -> Result<Vec<u8>> {
        if length > BODY_LIMIT {
            return Err(Problem::Invalid(413));
        }
        while self.buffer.len() < length {
            self.fill_more()?;
        }
        let rest = self.buffer.split_off(length);
        Ok(std::mem::replace(&mut self.buffer, rest))
    }

    fn chunks(&mut self) -> Result<Vec<u8>> {
        let mut body = Vec::new();
        loop {
            let line = self.line(HEAD_LIMIT)?;
            let line = std::str::from_utf8(&line).map_err(|_| INVALID)?;
            let size = line.split(';').next().unwrap_or("").trim_end();
            // `from_str_radix` would accept a sign.
            if size.is_empty() || !size.bytes().all(|b| b.is_ascii_hexdigit()) {
                return Err(INVALID);
            }
            let size = usize::from_str_radix(size, 16).map_err(|_| Problem::Invalid(413))?;
            if size > BODY_LIMIT - body.len() {
                return Err(Problem::Invalid(413));
            }
            if size == 0 {
                break;
            }
            body.append(&mut self.exactly(size)?);
            if !self.line(HEAD_LIMIT)?.is_empty() {
                return Err(INVALID);
            }
        }
        // Headers that come after the body have no use here.
        let mut size = 0;
        loop {
            let line = self.line(HEAD_LIMIT)?;
            size += line.len();
            if line.is_empty() {
                return Ok(body);
            }
            if size > HEAD_LIMIT {
                return Err(Problem::Invalid(431));
            }
        }
    }
}

/// What the headers say about the body. `None` if they say nothing.
pub fn framing(headers: &Headers) -> Result<Option<Framing>> {
    let all = |name: &str| {
        let values = headers.iter().filter(|(n, _)| n == name);
        let values = values.flat_map(|(_, value)| value.split(',').map(str::trim));
        values.collect::<Vec<_>>()
    };
    let lengths = all("Content-Length");
    let encodings = all("Transfer-Encoding");
    if !encodings.is_empty() {
        // With both, others may believe the length.
        if !lengths.is_empty() {
            return Err(INVALID);
        }
        return match encodings.as_slice() {
            [encoding] if encoding.eq_ignore_ascii_case("chunked") => Ok(Some(Framing::Chunked)),
            _ => Err(Problem::Invalid(501)),
        };
    }
    let Some(first) = lengths.first() else {
        return Ok(None);
    };
    let is_number = !first.is_empty() && first.bytes().all(|b| b.is_ascii_digit());
    if !is_number || lengths.iter().any(|length| length != first) {
        return Err(INVALID);
    }
    let length = first.parse().map_err(|_| Problem::Invalid(413))?;
    Ok(Some(Framing::Length(length)))
}

/// Whether the other side wants to use the connection again.
pub fn keeps_alive(version: &str, headers: &Headers) -> bool {
    let connection = header(headers, "Connection").unwrap_or("");
    let mut options = connection.split(',').map(str::trim);
    if version == "HTTP/1.0" {
        options.any(|option| option.eq_ignore_ascii_case("keep-alive"))
    } else {
        !options.any(|option| option.eq_ignore_ascii_case("close"))
    }
}

#[cfg(test)]
mod tests {
    use std::net::TcpListener;

    use super::*;

    /// A connection on which the other side sent this, and then closed it.
    fn received(bytes: &[u8]) -> Connection<TcpStream> {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let mut other = TcpStream::connect(listener.local_addr().unwrap()).unwrap();
        other.write_all(bytes).unwrap();
        let (stream, _) = listener.accept().unwrap();
        Connection::new(stream, Instant::now() + Duration::from_secs(5))
    }

    #[test]
    fn reads_heads() {
        let mut connection =
            received(b"\r\nGET / HTTP/1.1\r\nhost: a\r\nX-B: \t c d \r\nX-E:\r\n\r\nrest");
        let head = connection.head().unwrap();
        assert_eq!(head.start, "GET / HTTP/1.1");
        let want = [("Host", "a"), ("X-B", "c d"), ("X-E", "")];
        assert_eq!(head.headers, want.map(|(n, v)| (n.into(), v.into())));
        assert_eq!(connection.body(&Framing::Length(4)).unwrap(), b"rest");

        for text in [
            "GET / HTTP/1.1\nHost: a\r\n\r\n",
            "GET / HTTP/1.1\r\nHost : a\r\n\r\n",
            "GET / HTTP/1.1\r\n Host: a\r\n\r\n",
            "GET / HTTP/1.1\r\nHost: a\r\n folded\r\n\r\n",
            "GET / HTTP/1.1\r\nHost\r\n\r\n",
            "GET / HTTP/1.1\r\nHost: a\rb\r\n\r\n",
            "GET / HTTP/1.1\r\nHost: a\0\r\n\r\n",
        ] {
            assert_eq!(
                received(text.as_bytes()).head().unwrap_err(),
                INVALID,
                "{text:?}"
            );
        }
        assert_eq!(received(b"GET / HT").head().unwrap_err(), Problem::Closed);
        let long = format!("GET / HTTP/1.1\r\nX: {}", "a".repeat(HEAD_LIMIT + 100_000));
        let long = received(long.as_bytes()).head().unwrap_err();
        assert_eq!(long, Problem::Invalid(431));
    }

    #[test]
    fn reads_bodies() {
        let chunked = |text: &str| received(text.as_bytes()).body(&Framing::Chunked);
        let body = chunked("3\r\nabc\r\nA;x=y\r\n0123456789\r\n0\r\nX: y\r\n\r\n");
        assert_eq!(body.unwrap(), b"abc0123456789");
        for text in [
            "+3\r\nabc\r\n0\r\n\r\n",
            "3\r\nabcd\r\n0\r\n\r\n",
            "\r\n",
            "x\r\n",
            "-1\r\n",
        ] {
            assert_eq!(chunked(text).unwrap_err(), INVALID, "{text:?}");
        }
        for text in ["ffffffffffffffffffff\r\n", "FFFFFFF\r\n"] {
            assert_eq!(
                chunked(text).unwrap_err(),
                Problem::Invalid(413),
                "{text:?}"
            );
        }
        assert_eq!(chunked("3\r\nab").unwrap_err(), Problem::Closed);
        let all = received(b"all of it").body(&Framing::UntilClosed);
        assert_eq!(all.unwrap(), b"all of it");
    }

    #[test]
    fn tells_where_a_body_ends() {
        let framing = |headers: &[(&str, &str)]| {
            let headers = headers.iter().map(|(n, v)| (n.to_string(), v.to_string()));
            framing(&headers.collect())
        };
        let (length, encoding) = ("Content-Length", "Transfer-Encoding");
        assert_eq!(framing(&[]), Ok(None));
        assert_eq!(framing(&[(length, "12")]), Ok(Some(Framing::Length(12))));
        assert_eq!(
            framing(&[(length, "7"), (length, "7")]),
            Ok(Some(Framing::Length(7)))
        );
        assert_eq!(
            framing(&[(encoding, "Chunked")]),
            Ok(Some(Framing::Chunked))
        );
        for headers in [
            &[(length, "+1")][..],
            &[(length, "")],
            &[(length, "1, 2")],
            &[(length, "1"), (length, "2")],
            &[(length, "1"), (encoding, "chunked")],
        ] {
            assert_eq!(framing(headers), Err(INVALID), "{headers:?}");
        }
        assert_eq!(
            framing(&[(encoding, "gzip, chunked")]),
            Err(Problem::Invalid(501))
        );
        assert_eq!(
            framing(&[(length, "99999999999999999999999")]),
            Err(Problem::Invalid(413))
        );
    }
}
