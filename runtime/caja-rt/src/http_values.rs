//! Turns HTTP messages into the structs a program works with, and back.

use std::collections::BTreeMap;
use std::sync::Arc;

use crate::http::limits::Decision;
use crate::http::{Headers, Request, Response, check_header};
use crate::number::Number;
use crate::value::{Key, StructType, Value};

/// The first value for each name.
fn first_values(pairs: &[(String, String)]) -> Value {
    let mut entries = BTreeMap::new();
    for (name, value) in pairs {
        let name = Key::String(name.as_str().into());
        entries.entry(name).or_insert_with(|| text(value));
    }
    Value::map(entries)
}

/// All values for each name.
fn all_values(pairs: &[(String, String)]) -> Value {
    let mut entries: BTreeMap<Key, Vec<Value>> = BTreeMap::new();
    for (name, value) in pairs {
        let name = Key::String(name.as_str().into());
        entries.entry(name).or_default().push(text(value));
    }
    let entries = entries
        .into_iter()
        .map(|(name, all)| (name, Value::array(all)));
    Value::map(entries.collect())
}

fn text(text: &str) -> Value {
    Value::String(text.into())
}

/// The fields are in the order that the verifier wants.
pub fn request(ty: &Arc<StructType>, request: Request) -> Value {
    let fields = [
        text(&request.method),
        text(&request.path),
        first_values(&request.path_parameters),
        first_values(&request.query),
        all_values(&request.query),
        first_values(&request.headers),
        all_values(&request.headers),
        text(&request.body),
        text(&request.ip),
    ];
    Value::structure(ty.clone(), fields.into())
}

pub fn response(ty: &Arc<StructType>, response: Response) -> Value {
    let fields = [
        Value::Number(Number::from(i128::from(response.status))),
        first_values(&response.headers),
        text(&response.body),
    ];
    Value::structure(ty.clone(), fields.into())
}

/// The response to a request that a limiter refuses, or nil.
pub fn refusal(ty: &Arc<StructType>, decision: &Decision) -> Value {
    let Some(body) = &decision.refusal else {
        return Value::Nil;
    };
    let refused = Response {
        status: 429,
        headers: Vec::new(),
        body: body.to_string(),
    };
    with_headers(response(ty, refused), decision)
}

/// Adds what a limiter has to say to a response. It replaces headers with the
/// same names.
pub fn with_headers(mut response: Value, decision: &Decision) -> Value {
    if decision.headers.is_empty() {
        return response;
    }
    let Value::Struct(fields) = &mut response else {
        unreachable!("the verifier checks the type of every operand");
    };
    let Value::Map(headers) = &mut Arc::make_mut(fields).fields[1] else {
        unreachable!("the verifier checks the type of every field");
    };
    let entries = &mut Arc::make_mut(headers).entries;
    for (name, value) in &decision.headers {
        let is_same = |key: &Key| matches!(key, Key::String(k) if k.eq_ignore_ascii_case(name));
        entries.retain(|key, _| !is_same(key));
        entries.insert(Key::String(name.as_ref().into()), text(value));
    }
    response
}

/// Reads the response that a program made.
pub fn read_response(value: &Value) -> Result<Response, String> {
    let Value::Struct(response) = value else {
        unreachable!("the verifier checks the result of every function");
    };
    let [Value::Number(status), headers, Value::String(body)] = &*response.fields else {
        unreachable!("the verifier checks the type of every field");
    };
    let code = status.to_index().filter(|code| (200..=599).contains(code));
    let Some(code) = code else {
        return Err(format!("a response can't have the status {status}"));
    };
    let headers = read_headers(headers);
    for (name, value) in &headers {
        check_header(name, value)?;
    }
    Ok(Response {
        status: code as u16,
        headers,
        body: body.to_string(),
    })
}

/// What a message in a request needs.
pub fn headers_and_body(request: &Value) -> (Headers, &str) {
    let Value::Struct(request) = request else {
        unreachable!("the verifier checks the type of every operand");
    };
    let [_, _, _, _, _, headers, _, Value::String(body), _] = &*request.fields else {
        unreachable!("the verifier checks the type of every field");
    };
    (read_headers(headers), body)
}

pub fn read_headers(value: &Value) -> Headers {
    let Value::Map(headers) = value else {
        unreachable!("the verifier checks the type of every operand");
    };
    let headers = headers.entries.iter();
    headers
        .map(|(name, value)| (name.value().to_string(), value.to_string()))
        .collect()
}
