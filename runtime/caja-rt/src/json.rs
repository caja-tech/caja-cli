//! JSON, described in section 9 of `docs/runtime/IL.md`. Values can nest as
//! deep as a program likes, so nothing here recurses on them.

use std::collections::BTreeMap;
use std::fmt::Write;
use std::sync::Arc;

use crate::number::Number;
use crate::value::{Key, Value};

pub fn write(value: &Value) -> Result<String, String> {
    enum Part<'a> {
        Text(&'static str),
        Key(&'a Key),
        Field(&'a str),
        Value(&'a Value),
    }
    let mut json = String::new();
    // What is left to write, last part first.
    let mut rest = vec![Part::Value(value)];
    while let Some(part) = rest.pop() {
        let value = match part {
            Part::Text(text) => {
                json.push_str(text);
                continue;
            }
            Part::Key(Key::Number(number)) => {
                write_string(&mut json, &number.to_string());
                continue;
            }
            Part::Key(Key::String(name)) => {
                write_string(&mut json, name);
                continue;
            }
            Part::Field(name) => {
                write_string(&mut json, name);
                continue;
            }
            Part::Value(value) => value,
        };
        let start = rest.len();
        match value {
            Value::Nil => json.push_str("null"),
            Value::Number(number) => {
                let _ = write!(json, "{number}");
            }
            Value::Boolean(boolean) => {
                let _ = write!(json, "{boolean}");
            }
            Value::String(text) => write_string(&mut json, text),
            Value::Date(date) => {
                let _ = write!(json, "\"{date}\"");
            }
            Value::Instant(instant) => {
                let _ = write!(json, "\"{}\"", instant.to_rfc3339());
            }
            Value::Duration(duration) => {
                let _ = write!(json, "{}", duration.nanoseconds());
            }
            Value::Array(array) => {
                json.push('[');
                for (index, item) in array.items.iter().enumerate() {
                    if index > 0 {
                        rest.push(Part::Text(","));
                    }
                    rest.push(Part::Value(item));
                }
                rest.push(Part::Text("]"));
            }
            Value::Map(map) => {
                json.push('{');
                for (index, (key, item)) in map.entries.iter().enumerate() {
                    if index > 0 {
                        rest.push(Part::Text(","));
                    }
                    rest.extend([Part::Key(key), Part::Text(":"), Part::Value(item)]);
                }
                rest.push(Part::Text("}"));
            }
            Value::Struct(value) if value.ty.is_json => {
                let text = value.fields[0].to_string();
                // A program can make one by itself.
                parse_any(&text)
                    .map_err(|problem| format!("this reflection.JSON holds {problem}"))?;
                json.push_str(&text);
            }
            Value::Struct(value) => {
                json.push('{');
                let mut fields: Vec<_> = value.ty.fields.iter().zip(&value.fields).collect();
                fields.sort_by_key(|(name, _)| *name);
                for (index, (name, item)) in fields.into_iter().enumerate() {
                    if index > 0 {
                        rest.push(Part::Text(","));
                    }
                    rest.extend([Part::Field(name), Part::Text(":"), Part::Value(item)]);
                }
                rest.push(Part::Text("}"));
            }
            Value::Closure(_) => return Err("a function has no JSON form".to_string()),
            Value::Task(_)
            | Value::Router(_)
            | Value::Client(_)
            | Value::Limiter(_)
            | Value::Shared(_)
            | Value::Tools(_)
            | Value::Pass(_) => {
                return Err(format!("{} has no JSON form", value.kind()));
            }
            Value::Unset | Value::Cell(_) | Value::Active(_) => {
                unreachable!("a variable is never a part of a value")
            }
        }
        rest[start..].reverse();
    }
    Ok(json)
}

pub(crate) fn write_string(json: &mut String, text: &str) {
    json.push('"');
    for c in text.chars() {
        match c {
            '"' | '\\' => json.extend(['\\', c]),
            '\n' => json.push_str("\\n"),
            '\r' => json.push_str("\\r"),
            '\t' => json.push_str("\\t"),
            '\u{8}' => json.push_str("\\b"),
            '\u{c}' => json.push_str("\\f"),
            '\0'..' ' | '<' | '>' | '&' | '\u{2028}' | '\u{2029}' => {
                let _ = write!(json, "\\u{:04x}", u32::from(c));
            }
            c => json.push(c),
        }
    }
    json.push('"');
}

/// An array or an object that isn't closed yet.
enum Open {
    Array(Vec<Value>),
    /// With the key of the next value.
    Object(BTreeMap<Key, Value>, Arc<str>),
}

/// Reads an object. A key that is repeated has its last value.
pub fn parse(text: &str) -> Result<Value, String> {
    let mut reader = Reader::new(text, false);
    reader.skip_space();
    if reader.peek() != Some('{') {
        return reader.fail("expected an object");
    }
    reader.read()
}

/// Reads any value, and refuses what would lose something: a repeated key, or
/// a number with too many digits.
pub fn parse_strictly(text: &str) -> Result<Value, String> {
    Reader::new(text, true).read()
}

/// What a value is in JSON.
fn kind(value: &Value) -> &str {
    match value {
        Value::Nil => "null",
        Value::Map(_) => "an object",
        value => value.kind(),
    }
}

pub fn expected(wanted: &str, given: &Value) -> String {
    format!("expected {wanted}, got {}", kind(given))
}

/// A value as a message shows it.
pub fn show(value: &Value) -> String {
    match value {
        Value::Number(number) => number.to_string(),
        Value::Boolean(boolean) => boolean.to_string(),
        Value::String(text) => format!("\"{text}\""),
        value => kind(value).to_string(),
    }
}

/// Why an object can't have exactly these fields, or `None` if it can.
pub fn check_fields(
    value: &Value,
    owner: &str,
    required: &[Value],
    optional: &[Value],
) -> Option<String> {
    let Value::Map(map) = value else {
        return Some(expected(&format!("an object for {owner}"), value));
    };
    let is_known = |name: &str| {
        let mut names = required.iter().chain(optional);
        names.any(|known| matches!(known, Value::String(known) if **known == *name))
    };
    for key in map.entries.keys() {
        if let Key::String(name) = key
            && !is_known(name)
        {
            return Some(format!("{owner} has no '{name}'"));
        }
    }
    required.iter().find_map(|name| match name {
        Value::String(name) if !map.entries.contains_key(&Key::String(name.clone())) => {
            Some(format!("{name} is missing"))
        }
        _ => None,
    })
}

/// Why a value isn't one of an enum, or `None` if it is.
pub fn check_choice(value: &Value, name: &str, choices: &[Value]) -> Option<String> {
    if choices.contains(value) {
        return None;
    }
    if !matches!(value, Value::String(_)) {
        return Some(expected(&format!("a String for {name}"), value));
    }
    let choices: Vec<_> = choices.iter().map(show).collect();
    Some(format!(
        "{} isn't a {name}. It can be {}",
        show(value),
        choices.join(", ")
    ))
}

/// Reads a key that `write` made out of a number.
pub fn number_key(text: &str) -> Option<Number> {
    let number = Number::from_text(text)?.ok()?;
    (number.to_string() == text).then_some(number)
}

/// Reads any value. A key that is repeated has its last value.
pub fn parse_any(text: &str) -> Result<Value, String> {
    Reader::new(text, false).read()
}

/// The keys of an object, each with its value as it's written, or `None` for
/// anything else. The text has to be valid JSON.
pub fn raw_fields(text: &str) -> Option<Vec<(String, &str)>> {
    let mut reader = Reader::new(text, false);
    let mut fields = Vec::new();
    reader.raw_parts('{', '}', |reader| {
        let key = reader.key().ok()?;
        fields.push((key.to_string(), reader.raw_value()));
        Some(())
    })?;
    Some(fields)
}

/// The items of an array as they're written, or `None` for anything else. The
/// text has to be valid JSON.
pub fn raw_items(text: &str) -> Option<Vec<&str>> {
    let mut reader = Reader::new(text, false);
    let mut items = Vec::new();
    reader.raw_parts('[', ']', |reader| {
        items.push(reader.raw_value());
        Some(())
    })?;
    Some(items)
}

struct Reader<'a> {
    text: &'a str,
    /// In bytes.
    position: usize,
    is_strict: bool,
}

impl<'a> Reader<'a> {
    /// Goes through what is between two brackets.
    fn raw_parts(
        &mut self,
        open: char,
        close: char,
        mut read: impl FnMut(&mut Self) -> Option<()>,
    ) -> Option<()> {
        self.skip_space();
        if !self.eat(open) {
            return None;
        }
        self.skip_space();
        while !self.eat(close) {
            self.peek()?;
            read(self)?;
            self.skip_space();
            self.eat(',');
            self.skip_space();
        }
        Some(())
    }

    /// Passes over a valid value, and returns its text.
    fn raw_value(&mut self) -> &'a str {
        self.skip_space();
        let start = self.position;
        let (mut depth, mut is_text, mut is_escaped) = (0, false, false);
        for c in self.text[start..].bytes() {
            match c {
                _ if is_escaped => is_escaped = false,
                b'\\' if is_text => is_escaped = true,
                b'"' => is_text = !is_text,
                _ if is_text => {}
                b'[' | b'{' => depth += 1,
                b']' | b'}' if depth > 0 => depth -= 1,
                b',' | b']' | b'}' if depth == 0 => break,
                _ => {}
            }
            self.position += 1;
        }
        self.text[start..self.position].trim_end()
    }
}

impl Reader<'_> {
    fn new(text: &str, is_strict: bool) -> Reader<'_> {
        Reader {
            text,
            position: 0,
            is_strict,
        }
    }

    /// Reads the whole text as one value.
    fn read(&mut self) -> Result<Value, String> {
        let reader = self;
        let mut open: Vec<Open> = Vec::new();
        loop {
            // At the start of a value.
            reader.skip_space();
            let mut value = match reader.peek() {
                Some('[') => {
                    reader.position += 1;
                    reader.skip_space();
                    if !reader.eat(']') {
                        open.push(Open::Array(Vec::new()));
                        continue;
                    }
                    Value::array(Vec::new())
                }
                Some('{') => {
                    reader.position += 1;
                    reader.skip_space();
                    if !reader.eat('}') {
                        open.push(Open::Object(BTreeMap::new(), reader.key()?));
                        continue;
                    }
                    Value::map(BTreeMap::new())
                }
                _ => reader.simple()?,
            };
            // After a value: it can be the last one of any number of containers.
            loop {
                reader.skip_space();
                value = match open.pop() {
                    None if reader.peek().is_none() => return Ok(value),
                    None => return reader.fail("expected the end of the text"),
                    Some(Open::Array(mut items)) => {
                        items.push(value);
                        if reader.eat(',') {
                            open.push(Open::Array(items));
                            break;
                        }
                        if !reader.eat(']') {
                            return reader.fail("expected ',' or ']'");
                        }
                        Value::array(items)
                    }
                    Some(Open::Object(mut entries, key)) => {
                        entries.insert(Key::String(key), value);
                        if reader.eat(',') {
                            reader.skip_space();
                            let start = reader.position;
                            let key = reader.key()?;
                            if reader.is_strict && entries.contains_key(&Key::String(key.clone())) {
                                reader.position = start;
                                return reader.fail(&format!("'{key}' appears a second time"));
                            }
                            open.push(Open::Object(entries, key));
                            break;
                        }
                        if !reader.eat('}') {
                            return reader.fail("expected ',' or '}'");
                        }
                        Value::map(entries)
                    }
                };
            }
        }
    }

    fn rest(&self) -> &str {
        &self.text[self.position..]
    }

    fn peek(&self) -> Option<char> {
        self.rest().chars().next()
    }

    fn eat(&mut self, wanted: char) -> bool {
        let found = self.peek() == Some(wanted);
        if found {
            self.position += wanted.len_utf8();
        }
        found
    }

    fn skip_space(&mut self) {
        let space = [' ', '\n', '\r', '\t'];
        self.position = self.text.len() - self.rest().trim_start_matches(space).len();
    }

    fn fail<T>(&self, problem: &str) -> Result<T, String> {
        let before = &self.text[..self.position];
        let line = before.matches('\n').count() + 1;
        let start = before.rfind('\n').map_or(0, |newline| newline + 1);
        let column = before[start..].chars().count() + 1;
        Err(format!(
            "invalid JSON: {problem} at line {line}, column {column}"
        ))
    }

    /// `"name":`
    fn key(&mut self) -> Result<Arc<str>, String> {
        if self.peek() != Some('"') {
            return self.fail("expected a key in quotes");
        }
        let key = self.string()?;
        self.skip_space();
        if !self.eat(':') {
            return self.fail("expected ':'");
        }
        Ok(key.into())
    }

    /// A value that holds no others.
    fn simple(&mut self) -> Result<Value, String> {
        for (word, value) in [
            ("null", Value::Nil),
            ("true", Value::Boolean(true)),
            ("false", Value::Boolean(false)),
        ] {
            if self.rest().starts_with(word) {
                self.position += word.len();
                return Ok(value);
            }
        }
        match self.peek() {
            Some('"') => Ok(Value::String(self.string()?.into())),
            Some('-' | '0'..='9') => self.number(),
            _ => self.fail("expected a value"),
        }
    }

    fn number(&mut self) -> Result<Value, String> {
        let is_part = |c: char| matches!(c, '0'..='9' | '-' | '+' | '.' | 'e' | 'E');
        let rest = self.rest();
        let text = &rest[..rest.find(|c| !is_part(c)).unwrap_or(rest.len())];
        // JSON allows less than Number does.
        let whole = text.strip_prefix('-').unwrap_or(text);
        let whole = &whole[..whole.find(['.', 'e', 'E']).unwrap_or(whole.len())];
        let is_json = !text.starts_with('+')
            && !whole.is_empty()
            && (whole == "0" || !whole.starts_with('0'))
            && !text.contains(".e")
            && !text.contains(".E")
            && !text.ends_with('.');
        let too_long = self.is_strict && significant_digits(text) > 34;
        match Number::from_text(text) {
            Some(_) if is_json && too_long => self.fail("a number with more than 34 digits"),
            Some(number) if is_json => {
                self.position += text.len();
                number.map(Value::Number).map_err(|e| e.to_string())
            }
            _ => self.fail("invalid number"),
        }
    }

    fn string(&mut self) -> Result<String, String> {
        let mut value = String::new();
        self.position += 1;
        loop {
            let Some(c) = self.peek() else {
                return self.fail("a string has no closing quote");
            };
            if c < ' ' {
                return self.fail("a string has a control character");
            }
            self.position += c.len_utf8();
            match c {
                '"' => return Ok(value),
                '\\' => value.push(self.escape()?),
                c => value.push(c),
            }
        }
    }

    /// The rest of an escape, after its backslash.
    fn escape(&mut self) -> Result<char, String> {
        let c = self.peek();
        let escaped = match c {
            Some('"' | '\\' | '/') => c,
            Some('n') => Some('\n'),
            Some('r') => Some('\r'),
            Some('t') => Some('\t'),
            Some('b') => Some('\u{8}'),
            Some('f') => Some('\u{c}'),
            Some('u') => None,
            _ => return self.fail("invalid escape"),
        };
        self.position += 1;
        if let Some(escaped) = escaped {
            return Ok(escaped);
        }
        let Some(first) = self.code_unit() else {
            return self.fail("invalid escape");
        };
        // Characters past U+FFFF are written as two escapes.
        let after_first = self.position;
        if (0xD800..0xDC00).contains(&first)
            && self.eat('\\')
            && self.eat('u')
            && let Some(second @ 0xDC00..0xE000) = self.code_unit()
        {
            let code = 0x10000 + ((first - 0xD800) << 10) + (second - 0xDC00);
            return Ok(char::from_u32(code).unwrap_or(char::REPLACEMENT_CHARACTER));
        }
        self.position = after_first;
        // Half of a pair stands for no character.
        Ok(char::from_u32(first).unwrap_or(char::REPLACEMENT_CHARACTER))
    }

    fn code_unit(&mut self) -> Option<u32> {
        let digits = self.rest().get(..4)?;
        if !digits.bytes().all(|b| b.is_ascii_hexdigit()) {
            return None;
        }
        let unit = u32::from_str_radix(digits, 16).ok()?;
        self.position += 4;
        Some(unit)
    }
}

/// Counts the digits of a number, without zeros at either end.
fn significant_digits(text: &str) -> usize {
    let mantissa = text.split(['e', 'E']).next().unwrap_or(text);
    let digits: String = mantissa.chars().filter(char::is_ascii_digit).collect();
    digits.trim_matches('0').len()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn finds_the_parts_as_they_are_written() {
        let text =
            r#" { "a" : [1, {"b": "]}\\\""}] , "c\u0064":"," ,"e":1.50 , "a":{}, "f": null } "#;
        assert!(parse_any(text).is_ok());
        let fields = raw_fields(text).unwrap();
        let fields: Vec<_> = fields.iter().map(|(k, v)| (k.as_str(), *v)).collect();
        let first = r#"[1, {"b": "]}\\\""}]"#;
        let wanted = [
            ("a", first),
            ("cd", r#"",""#),
            ("e", "1.50"),
            ("a", "{}"),
            ("f", "null"),
        ];
        assert_eq!(fields, wanted);
        assert_eq!(raw_items(first).unwrap(), ["1", r#"{"b": "]}\\\""}"#]);
        assert_eq!(raw_items(" [ ] ").unwrap(), [""; 0]);
        assert_eq!(raw_fields("{}").unwrap(), []);
        assert!(raw_items("{}").is_none() && raw_fields("[]").is_none());
        assert!(raw_fields("5").is_none());
    }
}
