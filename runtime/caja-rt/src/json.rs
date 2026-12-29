//! JSON, described in section 9 of `docs/runtime/IL.md`. Values can nest as
//! deep as a program likes, so nothing here recurses on them.

use std::collections::BTreeMap;
use std::fmt::Write;
use std::rc::Rc;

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
    Object(BTreeMap<Key, Value>, Rc<str>),
}

/// Reads an object.
pub fn parse(text: &str) -> Result<Value, String> {
    let mut reader = Reader { text, position: 0 };
    reader.skip_space();
    if reader.peek() != Some('{') {
        return reader.fail("expected an object");
    }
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
                        open.push(Open::Object(entries, reader.key()?));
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

struct Reader<'a> {
    text: &'a str,
    /// In bytes.
    position: usize,
}

impl Reader<'_> {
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
    fn key(&mut self) -> Result<Rc<str>, String> {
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
        match Number::from_text(text) {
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
