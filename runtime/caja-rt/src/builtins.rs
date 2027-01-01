//! The built-ins, described in section 9 of `docs/runtime/IL.md`. Their names
//! and types come from a file that the compiler reads too.

use std::collections::HashMap;
use std::fmt::Write;
use std::sync::Arc;

use crate::items::{Items, part};
use crate::json;
use crate::number::{Number, NumberError};
use crate::program::{NativeFunction, SystemCall};
use crate::syntax::{self, Signature};
use crate::time::{Date, Duration, Instant, Unit};
use crate::value::{Key, Value};

const TABLE: &str = include_str!("../../../internal/pipeline/il/builtins.txt");

/// The signatures of each built-in, in the order of the file.
pub fn signatures() -> HashMap<String, Vec<Signature>> {
    let mut found: HashMap<String, Vec<Signature>> = HashMap::new();
    let table = syntax::parse_signatures(TABLE).expect("builtins.txt is a part of the runtime");
    for (name, signature) in table {
        found.entry(name).or_default().push(signature);
    }
    found
}

const SYSTEM_CALLS: [(&str, SystemCall); 40] = [
    ("log.info", SystemCall::LogInfo),
    ("log.warn", SystemCall::LogWarn),
    ("log.error", SystemCall::LogError),
    ("log.export", SystemCall::LogExport),
    ("time.now", SystemCall::Now),
    ("time.since", SystemCall::Since),
    ("time.sleep", SystemCall::Sleep),
    ("date.today", SystemCall::Today),
    ("math.rand", SystemCall::Random),
    ("doc.write", SystemCall::WriteFile),
    ("http.newRouter", SystemCall::NewRouter),
    ("http.route", SystemCall::AddRoute),
    ("http.folder", SystemCall::AddFolder),
    ("http.use", SystemCall::AddMiddleware),
    ("http.handlers", SystemCall::Handlers),
    ("http.middleware", SystemCall::Middleware),
    ("http.serve", SystemCall::Serve),
    ("http.newClient", SystemCall::NewClient),
    ("http.send", SystemCall::Send),
    ("http.limitRate", SystemCall::LimitRate),
    ("http.limitConcurrency", SystemCall::LimitConcurrency),
    ("http.limitSharedRate", SystemCall::LimitSharedRate),
    ("http.admit", SystemCall::Admit),
    ("http.refusal", SystemCall::Refusal),
    ("http.finish", SystemCall::Finish),
    ("http.attempt", SystemCall::Attempt),
    ("mcp.listen", SystemCall::Offer),
    ("mcp.prepare", SystemCall::Prepare),
    ("mcp.respond", SystemCall::Respond),
    ("options.file", SystemCall::OptionFile),
    ("options.refuse", SystemCall::RefuseOption),
    ("program.fail", SystemCall::Fail),
    ("restart.kept", SystemCall::Kept),
    ("restart.keep", SystemCall::Keep),
    ("restart.replace", SystemCall::ReplaceKept),
    ("restart.tell", SystemCall::Tell),
    ("shared.new", SystemCall::NewShared),
    ("shared.read", SystemCall::ReadShared),
    ("shared.startUpdate", SystemCall::StartUpdate),
    ("shared.endUpdate", SystemCall::EndUpdate),
];

pub fn system_call(name: &str) -> Option<SystemCall> {
    let mut calls = SYSTEM_CALLS.iter();
    calls.find(|(n, _)| *n == name).map(|(_, call)| *call)
}

pub fn system_name(call: SystemCall) -> &'static str {
    let mut calls = SYSTEM_CALLS.iter();
    let found = calls.find(|(_, c)| *c == call);
    found.expect("the table has all of them").0
}

/// A function that takes these arguments. Nobody needs them after it, so it can change
/// one in place if nothing else uses it.
macro_rules! native {
    (|$($argument:pat_param),+| $result:expr) => {
        |arguments: &mut [Value]| match arguments {
            [$($argument),+] => $result,
            _ => unreachable!("the verifier checks the arguments of every built-in"),
        }
    };
}

pub fn native(name: &str) -> Option<NativeFunction> {
    use Value::{Array, Boolean, Map, String as Text};
    Some(match name {
        "array.copy" => native!(|array| Ok(array.clone())),
        "array.head" => native!(|Array(array)| one_of(array.items.first())),
        "array.last" => native!(|Array(array)| one_of(array.items.last())),
        "array.join" => native!(|Array(array), Array(other)| {
            Arc::make_mut(array)
                .items
                .own()
                .extend_from_slice(&other.items);
            Ok(Array(array.clone()))
        }),
        "array.len" => native!(|Array(array)| count(array.items.len())),
        "array.pop" => native!(|Array(array)| {
            if let Some(crate::value::Array {
                items: Items::Own(items),
                ..
            }) = Arc::get_mut(array)
            {
                items.pop();
                return Ok(Array(array.clone()));
            }
            let end = array.items.len().saturating_sub(1);
            Ok(part(array, 0..end))
        }),
        "array.push" => native!(|Array(array), item| {
            Arc::make_mut(array).items.push(item.clone());
            Ok(Array(array.clone()))
        }),
        "array.slice" => native!(|Array(array), Value::Number(start), Value::Number(end)| {
            let range = position(*start)?..position(*end)?;
            Ok(part(array, range))
        }),
        "array.tail" => native!(|Array(array)| {
            let end = array.items.len();
            Ok(part(array, 1..end))
        }),
        "cast.to" => native!(|value, fallback| {
            Ok(cast(value, fallback).unwrap_or_else(|| fallback.clone()))
        }),
        "date.addDays" => native!(|Value::Date(date), Value::Number(days)| {
            date.add_days(whole(*days)?).map(Value::Date)
        }),
        "date.day" => native!(|Value::Date(date)| number(date.parts().2)),
        "date.diffDays" => {
            native!(|Value::Date(start), Value::Date(end)| { number(start.days_until(*end)) })
        }
        "date.month" => native!(|Value::Date(date)| number(date.parts().1)),
        "date.new" => native!(
            |Value::Number(year), Value::Number(month), Value::Number(day)| {
                Date::new(whole(*year)?, whole(*month)?, whole(*day)?).map(Value::Date)
            }
        ),
        "date.parse" => native!(|Text(text)| {
            Date::parse(text)
                .map(Value::Date)
                .ok_or_else(|| format!("invalid date '{text}': write it like 2026-12-28"))
        }),
        "date.weekday" => native!(|Value::Date(date)| number(date.weekday())),
        "date.year" => native!(|Value::Date(date)| number(date.parts().0)),
        "http.parseJSON" => native!(|Text(body)| json::parse(body)),
        "json.choice" => native!(|value, Text(name), Array(choices)| {
            Ok(or_nil(json::check_choice(value, name, &choices.items)))
        }),
        "json.expected" => native!(|Text(wanted), given| Ok(text(json::expected(wanted, given)))),
        "json.fields" => native!(|value, Text(owner), Array(required), Array(optional)| {
            let problem = json::check_fields(value, owner, &required.items, &optional.items);
            Ok(or_nil(problem))
        }),
        "json.parse" => native!(|Text(source)| json::parse_strictly(source)),
        "json.problem" => native!(|Text(source)| Ok(or_nil(json::parse_strictly(source).err()))),
        "json.show" => native!(|value| Ok(text(json::show(value)))),
        "json.tidy" => native!(|Text(problem)| {
            let tidy = problem.strip_prefix(": ").or(problem.strip_prefix('.'));
            Ok(text(tidy.unwrap_or(problem).to_string()))
        }),
        "json.toDate" => {
            native!(|Text(source)| { Ok(Date::parse(source).map_or(Value::Nil, Value::Date)) })
        }
        "json.toDuration" => native!(|Value::Number(nanoseconds)| {
            let duration = whole(*nanoseconds).ok().and_then(Duration::new);
            Ok(duration.map_or(Value::Nil, Value::Duration))
        }),
        "json.toInstant" => native!(|Text(source)| {
            Ok(Instant::from_rfc3339(source).map_or(Value::Nil, Value::Instant))
        }),
        "json.toNumber" => native!(|Text(source)| {
            Ok(json::number_key(source).map_or(Value::Nil, Value::Number))
        }),
        "http.toJSON" => native!(|value| json::write(value).map(text)),
        "http.tryParseJSON" => native!(|Text(body)| Ok(json::parse(body).unwrap_or(Value::Nil))),
        "map.containsKey" => {
            native!(|Map(map), key| { Ok(Boolean(map.entries.contains_key(&map_key(key)?))) })
        }
        "map.delete" => native!(|Map(map), key| {
            let key = map_key(key)?;
            if map.entries.contains_key(&key) {
                Arc::make_mut(map).entries.remove(&key);
            }
            Ok(Map(map.clone()))
        }),
        "map.keys" => {
            native!(|Map(map)| { Ok(Value::array(map.entries.keys().map(Key::value).collect())) })
        }
        "map.values" => {
            native!(|Map(map)| { Ok(Value::array(map.entries.values().cloned().collect())) })
        }
        "math.abs" => native!(|Value::Number(a)| Ok(Value::Number(a.abs()))),
        "math.ceil" => native!(|Value::Number(a)| Ok(Value::Number(a.ceil()))),
        "math.floor" => native!(|Value::Number(a)| Ok(Value::Number(a.floor()))),
        "math.log" => native!(|Value::Number(a), Value::Number(base)| result(a.log(*base))),
        "math.max" => {
            native!(|Value::Number(a), Value::Number(b)| { Ok(Value::Number(*a.max(b))) })
        }
        "math.min" => {
            native!(|Value::Number(a), Value::Number(b)| { Ok(Value::Number(*a.min(b))) })
        }
        "math.pow" => native!(|Value::Number(a), Value::Number(b)| result(a.checked_pow(*b))),
        "math.round" => native!(|Value::Number(a)| Ok(Value::Number(a.round()))),
        "math.sqrt" => native!(|Value::Number(a)| result(a.sqrt())),
        "string.charAt" => native!(|Text(string), Value::Number(index)| {
            let found = string.chars().nth(position(*index)?);
            found.map(|c| text(c.to_string())).ok_or_else(out_of_range)
        }),
        "string.concat" => native!(|Text(a), Text(b)| Ok(text(format!("{a}{b}")))),
        "string.contains" => native!(|Text(a), Text(b)| Ok(Boolean(a.contains(&**b)))),
        "string.endsWith" => native!(|Text(a), Text(b)| Ok(Boolean(a.ends_with(&**b)))),
        "string.format" => native!(|Text(format), value| format_value(format, value).map(text)),
        "string.join" => native!(|Array(array), Text(separator)| {
            let mut joined = String::new();
            for (index, item) in array.items.iter().enumerate() {
                if index > 0 {
                    joined.push_str(separator);
                }
                let _ = write!(joined, "{item}");
            }
            Ok(text(joined))
        }),
        "string.len" => native!(|Text(string)| count(string.chars().count())),
        "string.replace" => native!(|Text(string), Text(search), Text(replacement)| {
            Ok(text(string.replace(&**search, replacement)))
        }),
        "string.split" => native!(|Text(string), Text(separator)| {
            let part = |part: &str| Text(part.into());
            Ok(Value::array(if separator.is_empty() {
                string.chars().map(|c| text(c.to_string())).collect()
            } else {
                string.split(&**separator).map(part).collect()
            }))
        }),
        "string.startsWith" => native!(|Text(a), Text(b)| Ok(Boolean(a.starts_with(&**b)))),
        "string.substring" => native!(|Text(string), Value::Number(start), Value::Number(end)| {
            let (start, end) = (position(*start)?, position(*end)?);
            let part = (byte_offset(string, start), byte_offset(string, end));
            match part {
                (Some(from), Some(to)) if from <= to => Ok(Text(string[from..to].into())),
                _ => Err(out_of_range()),
            }
        }),
        "string.toLower" => native!(|Text(string)| {
            Ok(text(
                string
                    .chars()
                    .map(|c| single(c, c.to_lowercase()))
                    .collect(),
            ))
        }),
        "string.toUpper" => native!(|Text(string)| {
            Ok(text(
                string
                    .chars()
                    .map(|c| single(c, c.to_uppercase()))
                    .collect(),
            ))
        }),
        "string.trim" => native!(|Text(string)| Ok(Text(string.trim().into()))),
        "time.add" => native!(|Value::Instant(instant), Value::Duration(duration)| {
            instant.plus(*duration).map(Value::Instant)
        }),
        "time.after" => native!(|Value::Instant(a), Value::Instant(b)| Ok(Boolean(a > b))),
        "time.before" => native!(|Value::Instant(a), Value::Instant(b)| Ok(Boolean(a < b))),
        "time.equal" => native!(|Value::Instant(a), Value::Instant(b)| Ok(Boolean(a == b))),
        "time.format" => {
            native!(|Value::Instant(instant), Text(pattern)| { instant.format(pattern).map(text) })
        }
        "time.hour" => native!(|Value::Instant(instant)| number(instant.hour())),
        "time.minute" => native!(|Value::Instant(instant)| number(instant.minute())),
        "time.second" => native!(|Value::Instant(instant)| number(instant.second())),
        "time.nanosecond" => native!(|Value::Instant(instant)| number(instant.nanosecond())),
        "time.hours" => native!(|Value::Number(count)| duration(*count, Unit::Hour)),
        "time.minutes" => native!(|Value::Number(count)| duration(*count, Unit::Minute)),
        "time.seconds" => native!(|Value::Number(count)| duration(*count, Unit::Second)),
        "time.milliseconds" => native!(|Value::Number(count)| duration(*count, Unit::Millisecond)),
        "time.parse" => native!(|Text(pattern), Text(value)| {
            let parsed = Instant::parse(pattern, value)?;
            Ok(parsed.map_or(Value::Nil, Value::Instant))
        }),
        "time.parseDuration" => native!(|Text(value)| {
            Ok(Duration::parse(value).map_or(Value::Nil, Value::Duration))
        }),
        "time.sub" => {
            native!(|Value::Instant(a), Value::Instant(b)| { Ok(Value::Duration(a.since(*b))) })
        }
        "time.toHours" => native!(|Value::Duration(d)| Ok(Value::Number(d.in_units(Unit::Hour)))),
        "time.toMinutes" => {
            native!(|Value::Duration(d)| { Ok(Value::Number(d.in_units(Unit::Minute))) })
        }
        "time.toSeconds" => {
            native!(|Value::Duration(d)| { Ok(Value::Number(d.in_units(Unit::Second))) })
        }
        "time.toMilliseconds" => native!(|Value::Duration(d)| number(d.whole_milliseconds())),
        "time.unix" => native!(|Value::Number(seconds), Value::Number(nanoseconds)| {
            Instant::from_unix(whole(*seconds)?, whole(*nanoseconds)?).map(Value::Instant)
        }),
        "time.unixMilli" => native!(|Value::Instant(instant)| number(instant.unix_milliseconds())),
        "time.unixSeconds" => native!(|Value::Instant(instant)| number(instant.unix_seconds())),
        _ => return None,
    })
}

type Result<T> = std::result::Result<T, String>;

fn or_nil(value: Option<String>) -> Value {
    value.map_or(Value::Nil, text)
}

fn text(value: String) -> Value {
    Value::String(value.into())
}

fn number(value: impl Into<i128>) -> Result<Value> {
    Ok(Value::Number(Number::from(value.into())))
}

fn count(value: usize) -> Result<Value> {
    Ok(Value::Number(Number::from(value)))
}

fn result(value: std::result::Result<Number, NumberError>) -> Result<Value> {
    value.map(Value::Number).map_err(|e| e.to_string())
}

fn duration(count: Number, unit: Unit) -> Result<Value> {
    Duration::from_units(count, unit).map(Value::Duration)
}

fn one_of(item: Option<&Value>) -> Result<Value> {
    item.cloned()
        .ok_or_else(|| "the array is empty".to_string())
}

fn out_of_range() -> String {
    "index out of range".to_string()
}

/// A position in a text or an array, which may be past its end.
pub fn position(index: Number) -> Result<usize> {
    index
        .to_index()
        .ok_or_else(|| "index must be a whole number".to_string())
}

/// A whole number of at most 34 digits.
fn whole(value: Number) -> Result<i128> {
    if !value.is_whole() {
        return Err(format!("expected a whole number, found {value}"));
    }
    value
        .to_integer()
        .ok_or_else(|| NumberError::TooLarge.to_string())
}

pub fn map_key(value: &Value) -> Result<Key> {
    Key::new(value).ok_or_else(|| {
        let kind = value.kind();
        format!("a map key must be a Number or a String, found {kind}")
    })
}

/// Where the character at a position starts. The end of the text counts.
fn byte_offset(text: &str, position: usize) -> Option<usize> {
    let starts = text.char_indices().map(|(start, _)| start);
    starts.chain([text.len()]).nth(position)
}

/// The other case of a character, if that is a single one.
fn single(c: char, mut other: impl ExactSizeIterator<Item = char>) -> char {
    match other.next() {
        Some(changed) if other.len() == 0 => changed,
        _ => c,
    }
}

/// The value as one of the fallback's type, if there is a way.
fn cast(value: &Value, fallback: &Value) -> Option<Value> {
    if *value == Value::Nil {
        return None;
    }
    if std::mem::discriminant(value) == std::mem::discriminant(fallback) {
        return Some(value.clone());
    }
    let written = value.to_string();
    match fallback {
        Value::String(_) => Some(text(written)),
        Value::Number(_) => Number::from_text(&written)?.ok().map(Value::Number),
        Value::Boolean(_) => match written.as_str() {
            "1" | "t" | "T" | "true" | "TRUE" | "True" => Some(Value::Boolean(true)),
            "0" | "f" | "F" | "false" | "FALSE" | "False" => Some(Value::Boolean(false)),
            _ => None,
        },
        Value::Date(_) => Date::parse(&written).map(Value::Date),
        _ => None,
    }
}

/// The part of a format that stands for the value.
struct FormatPart {
    left: bool,
    plus: bool,
    zeros: bool,
    width: usize,
    decimals: Option<usize>,
    letter: char,
}

/// `string.format`.
fn format_value(format: &str, value: &Value) -> Result<String> {
    let invalid =
        || format!("invalid format '{format}': it needs exactly one of %s, %v, %d, %f and %t");
    let mut before = String::new();
    let mut found: Option<(FormatPart, String)> = None;
    let mut rest = format;
    while let Some(start) = rest.find('%') {
        before.push_str(&rest[..start]);
        rest = &rest[start + 1..];
        if let Some(after) = rest.strip_prefix('%') {
            before.push('%');
            rest = after;
            continue;
        }
        let (part, after) = read_format_part(rest).ok_or_else(invalid)?;
        if found.is_some() {
            return Err(invalid());
        }
        found = Some((part, std::mem::take(&mut before)));
        rest = after;
    }
    before.push_str(rest);
    let (part, start) = found.ok_or_else(invalid)?;
    Ok(format!("{start}{}{before}", part.write(value)?))
}

fn read_format_part(text: &str) -> Option<(FormatPart, &str)> {
    let mut rest = text;
    let mut flag = |c: char| {
        let after = rest.strip_prefix(c);
        rest = after.unwrap_or(rest);
        after.is_some()
    };
    let (left, plus, zeros) = (flag('-'), flag('+'), flag('0'));
    let size = |text: &mut &str| {
        let length = text
            .find(|c: char| !c.is_ascii_digit())
            .unwrap_or(text.len());
        let (digits, after) = text.split_at(length);
        *text = after;
        match digits {
            "" => Some(None),
            digits => digits.parse().ok().filter(|n| *n <= 1000).map(Some),
        }
    };
    let width = size(&mut rest)?.unwrap_or(0);
    let mut decimals = None;
    if let Some(after) = rest.strip_prefix('.') {
        rest = after;
        decimals = Some(size(&mut rest)??);
    }
    let letter = rest.chars().next()?;
    let is_number = matches!(letter, 'd' | 'f');
    let valid = matches!(letter, 's' | 'v' | 't') || is_number;
    if !valid || (plus || zeros) && !is_number || decimals.is_some() && letter != 'f' {
        return None;
    }
    let part = FormatPart {
        left,
        plus,
        zeros,
        width,
        decimals,
        letter,
    };
    Some((part, &rest[1..]))
}

impl FormatPart {
    fn write(&self, value: &Value) -> Result<String> {
        let (sign, digits) = match (self.letter, value) {
            ('s' | 'v', value) => ("", value.to_string()),
            ('t', Value::Boolean(boolean)) => ("", boolean.to_string()),
            ('d' | 'f', Value::Number(number)) => {
                if self.letter == 'd' && !number.is_whole() {
                    return Err(format!("expected a whole number, found {number}"));
                }
                let decimals = match self.letter {
                    'd' => 0,
                    _ => self.decimals.unwrap_or(6),
                };
                let (negative, digits) = number.to_fixed(decimals);
                let sign = match (negative, self.plus) {
                    (true, _) => "-",
                    (false, true) => "+",
                    (false, false) => "",
                };
                (sign, digits)
            }
            (letter, value) => {
                let wanted = if letter == 't' { "Boolean" } else { "Number" };
                return Err(format!("expected {wanted}, found {}", value.kind()));
            }
        };
        let missing = (self.width).saturating_sub(sign.len() + digits.chars().count());
        Ok(if self.left {
            format!("{sign}{digits}{}", " ".repeat(missing))
        } else if self.zeros {
            format!("{sign}{}{digits}", "0".repeat(missing))
        } else {
            format!("{}{sign}{digits}", " ".repeat(missing))
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn every_listed_builtin_exists() {
        for (name, signatures) in signatures() {
            for signature in signatures {
                match signature.effects.is_empty() {
                    false => assert!(system_call(&name).is_some(), "{name}"),
                    true => assert!(native(&name).is_some(), "{name}"),
                }
            }
        }
    }
}
