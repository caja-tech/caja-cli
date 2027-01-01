//! Decides by its headers who may send a request, before anything else happens.

use std::net::{IpAddr, SocketAddr};

use super::server::Answer;
use super::{Headers, Response, header};
use crate::mcp::quote;

/// So that nobody finds a token by trying.
const SHORTEST_TOKEN: usize = 16;

/// What a server wants from a request.
#[derive(Default)]
pub struct Guard {
    token: Option<String>,
    /// Whether to refuse what other websites send through the browser of
    /// somebody who can reach the server.
    only_own_site: bool,
    /// Whether to refuse other names than those of this machine.
    only_local_names: bool,
}

impl Guard {
    /// The variable has the token, if it has a name. Without a token, only this
    /// machine may reach the server, unless it's public.
    pub fn new(
        host: IpAddr,
        variable: &str,
        is_public: bool,
        only_own_site: bool,
    ) -> Result<Guard, String> {
        let token = match variable {
            "" => None,
            name => std::env::var(name).ok().filter(|token| !token.is_empty()),
        };
        if let Some(token) = &token {
            let is_visible = token.bytes().all(|b| b.is_ascii_graphic());
            if token.len() < SHORTEST_TOKEN || !is_visible {
                return Err(format!(
                    "{variable} needs at least {SHORTEST_TOKEN} characters: letters, digits or signs, without spaces"
                ));
            }
        } else if !variable.is_empty() && !is_public && !host.is_loopback() {
            return Err(format!(
                "others can reach {host}, so {variable} has to hold a token for them. Suggestion: use isPublic: true if everybody may ask"
            ));
        }
        Ok(Guard {
            only_local_names: only_own_site && token.is_none() && host.is_loopback(),
            only_own_site,
            token,
        })
    }

    pub fn has_token(&self) -> bool {
        self.token.is_some()
    }

    /// The answer to a request that isn't allowed.
    pub fn refuse(&self, headers: &Headers) -> Option<Answer> {
        let refuse = |status, problem: &str| Answer::from(error_response(status, problem));
        let host = header(headers, "Host").unwrap_or("");
        // Browsers say which website sends a request. It may only be this one.
        if self.only_own_site
            && let Some(origin) = header(headers, "Origin")
        {
            let origin = origin.split_once("://").map(|(_, origin)| origin);
            if !origin.is_some_and(|origin| origin.eq_ignore_ascii_case(host)) {
                return Some(refuse(403, "other websites can't ask"));
            }
        }
        if let Some(token) = &self.token {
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
        } else if self.only_local_names && !is_this_machine(host) {
            // A website can have a name that leads to this machine. For the
            // browser, it then asks its own server.
            return Some(refuse(403, "ask for localhost or 127.0.0.1"));
        }
        None
    }
}

pub fn error_response(status: u16, problem: &str) -> Response {
    json_response(status, format!(r#"{{"error":{}}}"#, quote(problem)))
}

pub fn json_response(status: u16, body: String) -> Response {
    Response {
        status,
        headers: vec![("Content-Type".to_string(), "application/json".to_string())],
        body,
    }
}

/// Reads the address that a server should listen on.
pub fn read_host(text: &str) -> Result<IpAddr, String> {
    let address = if text == "localhost" {
        "127.0.0.1"
    } else {
        text
    };
    address.parse().map_err(|_| {
        format!("the host is an IP address of this machine, such as 0.0.0.0 for all of them, and not '{text}'")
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
