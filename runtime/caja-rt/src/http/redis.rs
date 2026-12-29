//! Counts requests in Redis, or in anything that speaks its protocol.

use std::io::{self, BufRead, BufReader, ErrorKind, Read, Write};
use std::net::{TcpStream, ToSocketAddrs};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Duration;

/// Where Redis is, as `host:port`.
const ADDRESS_VARIABLE: &str = "CAJA_REDIS_ADDR";

/// To connect, and for each step after that. Every request waits for this, so
/// it has to be short.
const TIME: Duration = Duration::from_millis(200);

/// The connections to keep for later requests.
const MOST_IDLE: usize = 8;

/// Counts one more, starts the window with the first, and tells how long it
/// still is. As a script, nothing can come between its steps.
const SCRIPT: &str = r#"local current = redis.call("INCR", KEYS[1])
if current == 1 then
    redis.call("EXPIRE", KEYS[1], ARGV[1])
end
local ttl = redis.call("TTL", KEYS[1])
return {current, ttl}"#;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Count {
    pub count: i64,
    pub seconds_left: i64,
}

#[derive(Debug)]
pub struct Redis {
    address: String,
    idle: Arc<Mutex<Vec<TcpStream>>>,
}

impl Redis {
    pub fn from_environment() -> Redis {
        Redis {
            address: std::env::var(ADDRESS_VARIABLE).unwrap_or_default(),
            idle: Arc::default(),
        }
    }

    /// Adds one to a counter that ends after some seconds, and passes on what
    /// it is then. That is `None` if there was a problem. It doesn't wait.
    pub fn count(
        &self,
        name: String,
        seconds: i64,
        then: impl FnOnce(Option<Count>) + Send + 'static,
    ) {
        if self.address.is_empty() {
            return then(None);
        }
        let (address, idle) = (self.address.clone(), self.idle.clone());
        // The thread takes the function with it, so this goes to one that
        // can't start as well: the caller must always get an answer.
        let then = Arc::new(Mutex::new(Some(then)));
        let finish = {
            let then = then.clone();
            move |count| {
                let then = then.lock().unwrap_or_else(PoisonError::into_inner).take();
                then.into_iter().for_each(|then| then(count));
            }
        };
        let run = {
            let finish = finish.clone();
            move || finish(ask(&address, &idle, &command(&name, seconds)).ok())
        };
        if std::thread::Builder::new().spawn(run).is_err() {
            finish(None);
        }
    }
}

fn ask(address: &str, idle: &Mutex<Vec<TcpStream>>, command: &[u8]) -> io::Result<Count> {
    let connections = || idle.lock().unwrap_or_else(PoisonError::into_inner);
    let kept = connections().pop();
    let answer = kept.map(|stream| exchange(stream, command));
    let (stream, count) = match answer {
        Some(Ok(answer)) => answer,
        // Redis is too slow, or has a problem with the command. It would be the
        // same again, and could count the request twice.
        Some(Err(error)) if !is_closed(&error) => return Err(error),
        // Redis closes connections that weren't used for long.
        _ => exchange(connect(address)?, command)?,
    };
    let mut idle = connections();
    if idle.len() < MOST_IDLE {
        idle.push(stream);
    }
    Ok(count)
}

fn is_closed(error: &io::Error) -> bool {
    !matches!(
        error.kind(),
        ErrorKind::TimedOut | ErrorKind::WouldBlock | ErrorKind::InvalidData
    )
}

fn connect(address: &str) -> io::Result<TcpStream> {
    let mut problem = ErrorKind::NotFound.into();
    for address in address.to_socket_addrs()? {
        match TcpStream::connect_timeout(&address, TIME) {
            Ok(stream) => {
                stream.set_nodelay(true)?;
                stream.set_read_timeout(Some(TIME))?;
                stream.set_write_timeout(Some(TIME))?;
                return Ok(stream);
            }
            Err(error) => problem = error,
        }
    }
    Err(problem)
}

/// The command is a list of texts, each after its length.
fn command(name: &str, seconds: i64) -> Vec<u8> {
    let seconds = seconds.to_string();
    let parts = ["EVAL", SCRIPT, "1", name, &seconds];
    let mut command = format!("*{}\r\n", parts.len());
    for part in parts {
        command.push_str(&format!("${}\r\n{part}\r\n", part.len()));
    }
    command.into_bytes()
}

/// Gives the connection back only if it can be used again.
fn exchange(mut stream: TcpStream, command: &[u8]) -> io::Result<(TcpStream, Count)> {
    stream.write_all(command)?;
    let count = read_count(&mut BufReader::new((&stream).take(256)))?;
    Ok((stream, count))
}

/// Reads a list of two numbers, such as `*2`, `:1` and `:60` on three lines.
fn read_count(reader: &mut impl BufRead) -> io::Result<Count> {
    let mut line = |start: char| {
        let mut line = String::new();
        if reader.read_line(&mut line)? == 0 {
            return Err(ErrorKind::UnexpectedEof.into());
        }
        let text = line
            .strip_suffix("\r\n")
            .and_then(|l| l.strip_prefix(start));
        let number = text.and_then(|text| text.parse::<i64>().ok());
        number.ok_or_else(|| io::Error::from(ErrorKind::InvalidData))
    };
    if line('*')? != 2 {
        return Err(ErrorKind::InvalidData.into());
    }
    Ok(Count {
        count: line(':')?,
        seconds_left: line(':')?,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn writes_and_reads() {
        let command = String::from_utf8(command("é", 60)).unwrap();
        assert!(command.starts_with("*5\r\n$4\r\nEVAL\r\n$"));
        assert!(command.ends_with("\r\n$1\r\n1\r\n$2\r\né\r\n$2\r\n60\r\n"));

        let read = |text: &str| read_count(&mut text.as_bytes()).ok();
        let count = Count {
            count: 4,
            seconds_left: -1,
        };
        assert_eq!(read("*2\r\n:4\r\n:-1\r\n"), Some(count));
        for text in [
            "",
            "-ERR no\r\n",
            "*1\r\n:4\r\n",
            "*2\r\n:4\r\n",
            "*2\r\n:4\r\n:5",
            "*2\r\n$1\r\n4\r\n:5\r\n",
        ] {
            assert_eq!(read(text), None, "{text:?}");
        }
    }
}
