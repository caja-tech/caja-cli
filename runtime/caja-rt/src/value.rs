//! Values a program works with while it runs.
//!
//! Arrays, maps and structs are shared and reference-counted. A write goes
//! through `Rc::make_mut`, which copies that level first if anything else
//! still uses it. Values can nest as deep as a program likes, so nothing here
//! may recurse on them: dropping, comparing and printing keep their own lists
//! of what is left to do.

use std::collections::BTreeMap;
use std::fmt;
use std::rc::Rc;

use crate::number::Number;

/// Equality compares content.
#[derive(Clone, Debug)]
pub enum Value {
    /// An unassigned register. The verifier makes sure no program reads one.
    Unset,
    Nil,
    Number(Number),
    Boolean(bool),
    String(Rc<str>),
    Array(Rc<Array>),
    Map(Rc<Map>),
    Struct(Rc<Struct>),
}

/// Ordered as maps are read and printed: numbers by value, then strings by
/// code point.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub enum Key {
    Number(Number),
    String(Rc<str>),
}

#[derive(Clone, Debug)]
pub struct Array {
    pub items: Vec<Value>,
    _live: Live,
}

#[derive(Clone, Debug)]
pub struct Map {
    pub entries: BTreeMap<Key, Value>,
    _live: Live,
}

#[derive(Clone, Debug)]
pub struct Struct {
    pub ty: Rc<StructType>,
    /// In declared order.
    pub fields: Box<[Value]>,
    _live: Live,
}

#[derive(Debug)]
pub struct StructType {
    /// Without the module.
    pub name: String,
    pub fields: Vec<String>,
}

impl Value {
    pub fn array(items: Vec<Value>) -> Value {
        Value::Array(Rc::new(Array {
            items,
            _live: Live::new(),
        }))
    }

    pub fn map(entries: BTreeMap<Key, Value>) -> Value {
        Value::Map(Rc::new(Map {
            entries,
            _live: Live::new(),
        }))
    }

    pub fn structure(ty: Rc<StructType>, fields: Box<[Value]>) -> Value {
        Value::Struct(Rc::new(Struct {
            ty,
            fields,
            _live: Live::new(),
        }))
    }

    /// What an error message calls this value.
    pub fn kind(&self) -> &str {
        match self {
            Value::Unset => "nothing",
            Value::Nil => "nil",
            Value::Number(_) => "a Number",
            Value::Boolean(_) => "a Boolean",
            Value::String(_) => "a String",
            Value::Array(_) => "an array",
            Value::Map(_) => "a map",
            Value::Struct(value) => &value.ty.name,
        }
    }

    fn is_container(&self) -> bool {
        matches!(self, Value::Array(_) | Value::Map(_) | Value::Struct(_))
    }
}

impl Key {
    pub fn new(value: &Value) -> Option<Key> {
        match value {
            Value::Number(number) => Some(Key::Number(*number)),
            Value::String(string) => Some(Key::String(string.clone())),
            _ => None,
        }
    }

    pub fn value(&self) -> Value {
        match self {
            Key::Number(number) => Value::Number(*number),
            Key::String(string) => Value::String(string.clone()),
        }
    }
}

impl Drop for Array {
    fn drop(&mut self) {
        release(self.items.drain(..));
    }
}

impl Drop for Map {
    fn drop(&mut self) {
        release(std::mem::take(&mut self.entries).into_values());
    }
}

impl Drop for Struct {
    fn drop(&mut self) {
        release(std::mem::take(&mut self.fields).into_iter());
    }
}

/// Drops values without recursing: whatever a container that is about to go
/// holds is moved out of it first.
fn release(values: impl Iterator<Item = Value>) {
    let mut pending = Vec::new();
    values.for_each(|value| empty(value, &mut pending));
    while let Some(value) = pending.pop() {
        empty(value, &mut pending);
    }
}

fn empty(mut value: Value, pending: &mut Vec<Value>) {
    let mut keep = |inner: &mut dyn Iterator<Item = Value>| {
        pending.extend(inner.filter(Value::is_container));
    };
    match &mut value {
        Value::Array(array) => {
            if let Some(array) = Rc::get_mut(array) {
                keep(&mut array.items.drain(..));
            }
        }
        Value::Map(map) => {
            if let Some(map) = Rc::get_mut(map) {
                keep(&mut std::mem::take(&mut map.entries).into_values());
            }
        }
        Value::Struct(value) => {
            if let Some(value) = Rc::get_mut(value) {
                keep(&mut std::mem::take(&mut value.fields).into_iter());
            }
        }
        _ => {}
    }
}

impl PartialEq for Value {
    fn eq(&self, other: &Value) -> bool {
        let mut pending = Vec::new();
        if !same_level(self, other, &mut pending) {
            return false;
        }
        while let Some((a, b)) = pending.pop() {
            if !same_level(a, b, &mut pending) {
                return false;
            }
        }
        true
    }
}

impl Eq for Value {}

/// Compares two values, leaving the containers inside them in `pending`.
fn same_level<'a>(a: &'a Value, b: &'a Value, pending: &mut Vec<(&'a Value, &'a Value)>) -> bool {
    let mut same_items = |mut pairs: &mut dyn Iterator<Item = (&'a Value, &'a Value)>| {
        Iterator::all(&mut pairs, |(a, b)| {
            if a.is_container() && b.is_container() {
                pending.push((a, b));
                return true;
            }
            same_level(a, b, &mut Vec::new())
        })
    };
    match (a, b) {
        (Value::Unset, Value::Unset) | (Value::Nil, Value::Nil) => true,
        (Value::Number(a), Value::Number(b)) => a == b,
        (Value::Boolean(a), Value::Boolean(b)) => a == b,
        (Value::String(a), Value::String(b)) => a == b,
        (Value::Array(a), Value::Array(b)) => {
            Rc::ptr_eq(a, b)
                || a.items.len() == b.items.len() && same_items(&mut a.items.iter().zip(&b.items))
        }
        (Value::Map(a), Value::Map(b)) => {
            Rc::ptr_eq(a, b)
                || a.entries.len() == b.entries.len()
                    && a.entries.keys().eq(b.entries.keys())
                    && same_items(&mut a.entries.values().zip(b.entries.values()))
        }
        (Value::Struct(a), Value::Struct(b)) => {
            Rc::ptr_eq(a, b)
                || Rc::ptr_eq(&a.ty, &b.ty) && same_items(&mut a.fields.iter().zip(&b.fields))
        }
        _ => false,
    }
}

/// The text form in section 12 of `docs/runtime/IL.md`.
impl fmt::Display for Value {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        enum Part<'a> {
            Text(&'a str),
            Key(&'a Key),
            Value(&'a Value),
        }
        // What is left to write, last part first.
        let mut rest = vec![Part::Value(self)];
        while let Some(part) = rest.pop() {
            let value = match part {
                Part::Text(text) => {
                    f.write_str(text)?;
                    continue;
                }
                Part::Key(Key::Number(number)) => {
                    number.fmt(f)?;
                    continue;
                }
                Part::Key(Key::String(string)) => {
                    f.write_str(string)?;
                    continue;
                }
                Part::Value(value) => value,
            };
            let start = rest.len();
            match value {
                Value::Unset => f.write_str("<unset>")?,
                Value::Nil => f.write_str("nil")?,
                Value::Number(number) => number.fmt(f)?,
                Value::Boolean(boolean) => boolean.fmt(f)?,
                Value::String(string) => f.write_str(string)?,
                Value::Array(array) => {
                    f.write_str("[")?;
                    for (index, item) in array.items.iter().enumerate() {
                        if index > 0 {
                            rest.push(Part::Text(", "));
                        }
                        rest.push(Part::Value(item));
                    }
                    rest.push(Part::Text("]"));
                }
                Value::Map(map) => {
                    f.write_str("{")?;
                    for (index, (key, item)) in map.entries.iter().enumerate() {
                        if index > 0 {
                            rest.push(Part::Text(", "));
                        }
                        rest.extend([Part::Key(key), Part::Text(": "), Part::Value(item)]);
                    }
                    rest.push(Part::Text("}"));
                }
                Value::Struct(value) if value.fields.is_empty() => {
                    write!(f, "{} {{}}", value.ty.name)?;
                }
                Value::Struct(value) => {
                    write!(f, "{} {{ ", value.ty.name)?;
                    for (index, (name, item)) in
                        value.ty.fields.iter().zip(&value.fields).enumerate()
                    {
                        if index > 0 {
                            rest.push(Part::Text(", "));
                        }
                        rest.extend([Part::Text(name), Part::Text(": "), Part::Value(item)]);
                    }
                    rest.push(Part::Text(" }"));
                }
            }
            rest[start..].reverse();
        }
        Ok(())
    }
}

/// Counts the containers in use, in debug builds, so that tests can tell
/// whether a program left any behind.
#[derive(Debug)]
struct Live;

#[cfg(debug_assertions)]
thread_local! {
    static LIVE: std::cell::Cell<usize> = const { std::cell::Cell::new(0) };
}

/// The number of arrays, maps and structs this thread is using.
#[cfg(debug_assertions)]
pub fn live_containers() -> usize {
    LIVE.get()
}

impl Live {
    fn new() -> Live {
        #[cfg(debug_assertions)]
        LIVE.set(LIVE.get() + 1);
        Live
    }
}

impl Clone for Live {
    fn clone(&self) -> Live {
        Live::new()
    }
}

#[cfg(debug_assertions)]
impl Drop for Live {
    fn drop(&mut self) {
        LIVE.set(LIVE.get() - 1);
    }
}
