//! Copies of values for another thread. Two threads could use the same ones, but
//! then each would have to wait whenever the other counts who uses them. So
//! another thread gets the content, and builds its own. Only shared memory stays
//! the same.

use std::marker::PhantomData;
use std::sync::Arc;

use crate::hash::FastMap;
use crate::http::client::Client;
use crate::http::limits::Limiter;
use crate::mcp::Tools;
use crate::memory::Memory;
use crate::number::Number;
use crate::program::Program;
use crate::time::{Date, Duration, Instant};
use crate::value::{Key, Value};

/// Values in an order where each comes after those it holds. What is shared
/// between them is there once, so it is shared again afterwards.
pub struct Parcel {
    nodes: Vec<Node>,
}

/// A value's place in its parcel.
pub type Place = usize;

enum Node {
    Unset,
    Nil,
    Number(Number),
    Boolean(bool),
    String(Box<str>),
    Date(Date),
    Instant(Instant),
    Duration(Duration),
    Array(Vec<Place>),
    /// The places of the keys and of what they stand for.
    Map(Vec<(Place, Place)>),
    /// The struct's place in the program.
    Struct(usize, Vec<Place>),
    Closure(usize, Vec<Place>),
    // These are the same ones on all threads.
    Client(Arc<Client>),
    Limiter(Arc<Limiter>),
    Tools(Arc<Tools>),
    Shared(Arc<Memory>),
}

pub struct Packer<'p> {
    nodes: Vec<Node>,
    /// The places of the values that can be shared, by address.
    known: FastMap<*const (), Place>,
    /// Those values are borrowed all the time, so no address can come to mean
    /// another one.
    borrowed: PhantomData<&'p Value>,
    /// The functions of the closures in it, each once.
    functions: Vec<usize>,
    has_function: Vec<bool>,
    has_captures: bool,
    /// How many values it may have.
    limit: usize,
}

enum Visit<'p> {
    Enter(&'p Value),
    Leave(&'p Value),
}

impl<'p> Packer<'p> {
    pub fn new(program: &'p Program) -> Packer<'p> {
        Packer {
            nodes: Vec::new(),
            known: FastMap::default(),
            borrowed: PhantomData,
            functions: Vec::new(),
            has_function: vec![false; program.functions.len()],
            has_captures: false,
            limit: usize::MAX,
        }
    }

    /// Gives up when there are more values than this.
    pub fn with_limit(self, limit: usize) -> Packer<'p> {
        Packer { limit, ..self }
    }

    /// Whether there is a closure that holds something.
    pub fn has_captures(&self) -> bool {
        self.has_captures
    }

    /// The functions noted so far. More can only come at the end.
    pub fn functions(&self) -> &[usize] {
        &self.functions
    }

    pub fn note_function(&mut self, function: usize) {
        if !std::mem::replace(&mut self.has_function[function], true) {
            self.functions.push(function);
        }
    }

    pub fn finish(self) -> Parcel {
        Parcel { nodes: self.nodes }
    }

    /// Adds a copy of a value. `None` if there are too many, or if it is or
    /// holds something that can change, which two threads can't have together.
    pub fn add(&mut self, value: &'p Value) -> Option<Place> {
        let mut visits = vec![Visit::Enter(value)];
        // The places of what was added and isn't held by anything yet.
        let mut places = Vec::new();
        while let Some(visit) = visits.pop() {
            // What is on the list was looked at too.
            if self.nodes.len() + visits.len() > self.limit {
                return None;
            }
            let (value, node) = match visit {
                Visit::Enter(value) => {
                    if let Some(place) = address(value).and_then(|a| self.known.get(&a)) {
                        places.push(*place);
                        continue;
                    }
                    match self.single(value)? {
                        Some(node) => (value, node),
                        None => {
                            visits.push(Visit::Leave(value));
                            visits.extend(inner(value).rev().map(Visit::Enter));
                            continue;
                        }
                    }
                }
                Visit::Leave(value) => {
                    let held = places.split_off(places.len() - inner(value).len());
                    (value, self.container(value, held))
                }
            };
            let place = self.push(node);
            if let Some(address) = address(value) {
                self.known.insert(address, place);
            }
            places.push(place);
        }
        places.pop()
    }

    fn push(&mut self, node: Node) -> Place {
        self.nodes.push(node);
        self.nodes.len() - 1
    }

    /// The node of a value that holds no others. The inner `None` is for those
    /// that do.
    fn single(&self, value: &Value) -> Option<Option<Node>> {
        Some(Some(match value {
            Value::Unset => Node::Unset,
            Value::Nil => Node::Nil,
            Value::Number(number) => Node::Number(*number),
            Value::Boolean(boolean) => Node::Boolean(*boolean),
            Value::String(string) => Node::String((&**string).into()),
            Value::Date(date) => Node::Date(*date),
            Value::Instant(instant) => Node::Instant(*instant),
            Value::Duration(duration) => Node::Duration(*duration),
            Value::Client(client) => Node::Client(client.clone()),
            Value::Limiter(limiter) => Node::Limiter(limiter.clone()),
            Value::Tools(tools) => Node::Tools(tools.clone()),
            Value::Shared(memory) => Node::Shared(memory.clone()),
            Value::Array(_) | Value::Map(_) | Value::Struct(_) | Value::Closure(_) => {
                return Some(None);
            }
            Value::Cell(_)
            | Value::Active(_)
            | Value::Task(_)
            | Value::Router(_)
            | Value::Pass(_) => return None,
        }))
    }

    fn container(&mut self, value: &Value, held: Vec<Place>) -> Node {
        match value {
            Value::Array(_) => Node::Array(held),
            Value::Map(map) => {
                let keys: Vec<_> = map
                    .entries
                    .keys()
                    .map(|key| self.push(key.into()))
                    .collect();
                Node::Map(keys.into_iter().zip(held).collect())
            }
            Value::Struct(value) => Node::Struct(value.ty.index, held),
            Value::Closure(closure) => {
                self.note_function(closure.function);
                self.has_captures |= !held.is_empty();
                Node::Closure(closure.function, held)
            }
            other => unreachable!("{other:?} holds no values"),
        }
    }
}

impl From<&Key> for Node {
    fn from(key: &Key) -> Node {
        match key {
            Key::Number(number) => Node::Number(*number),
            Key::String(string) => Node::String((&**string).into()),
        }
    }
}

/// Where the content of a value is, if copies of the value share it.
fn address(value: &Value) -> Option<*const ()> {
    Some(match value {
        Value::String(string) => Arc::as_ptr(string).cast(),
        Value::Array(array) => Arc::as_ptr(array).cast(),
        Value::Map(map) => Arc::as_ptr(map).cast(),
        Value::Struct(value) => Arc::as_ptr(value).cast(),
        Value::Closure(closure) => Arc::as_ptr(closure).cast(),
        _ => return None,
    })
}

/// The values that one holds, in order.
fn inner(value: &Value) -> std::vec::IntoIter<&Value> {
    let values: Vec<&Value> = match value {
        Value::Array(array) => array.items.iter().collect(),
        Value::Map(map) => map.entries.values().collect(),
        Value::Struct(value) => value.fields.iter().collect(),
        Value::Closure(closure) => closure.captures.iter().collect(),
        _ => Vec::new(),
    };
    values.into_iter()
}

impl Parcel {
    /// Builds all of its values for this thread, by place. The program must be
    /// loaded from the same text as the one they come from.
    pub fn open(&self, program: &Program) -> Vec<Value> {
        let mut values: Vec<Value> = Vec::with_capacity(self.nodes.len());
        for node in &self.nodes {
            let take = |places: &[Place]| -> Vec<Value> {
                places.iter().map(|place| values[*place].clone()).collect()
            };
            let value = match node {
                Node::Unset => Value::Unset,
                Node::Nil => Value::Nil,
                Node::Number(number) => Value::Number(*number),
                Node::Boolean(boolean) => Value::Boolean(*boolean),
                Node::String(string) => Value::String((&**string).into()),
                Node::Date(date) => Value::Date(*date),
                Node::Instant(instant) => Value::Instant(*instant),
                Node::Duration(duration) => Value::Duration(*duration),
                Node::Array(items) => Value::array(take(items)),
                Node::Map(entries) => {
                    let entry = |&(key, value): &(Place, Place)| {
                        let key = Key::new(&values[key]).expect("it comes from a key");
                        (key, values[value].clone())
                    };
                    Value::map(entries.iter().map(entry).collect())
                }
                Node::Struct(ty, fields) => {
                    Value::structure(program.structs[*ty].clone(), take(fields).into())
                }
                Node::Closure(function, captures) => {
                    let name = program.functions[*function].name.clone();
                    Value::closure(*function, name, take(captures).into())
                }
                Node::Client(client) => Value::Client(client.clone()),
                Node::Limiter(limiter) => Value::Limiter(limiter.clone()),
                Node::Tools(tools) => Value::Tools(tools.clone()),
                Node::Shared(memory) => Value::Shared(memory.clone()),
            };
            values.push(value);
        }
        values
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::verify::load;

    const PROGRAM: &str = ".il 1\n.file 0 \"t.caja\"\n.entry @main\n\
        .type struct a.P { x: Number }\n.type struct b.P { x: Number }\n\
        .func @f [%n: Number] () -> Number\n  .loc 0 1\n  ret %n\n.end\n\
        .func @main() -> Nothing\n  .loc 0 2\n  ret\n.end\n";

    /// Sends values to a program on another thread, and says what is there.
    fn send(values: &[Value], from: &Program, look: fn(&[Value], &Program) -> String) -> String {
        let mut packer = Packer::new(from);
        let places: Vec<_> = values.iter().map(|v| packer.add(v).unwrap()).collect();
        let parcel = packer.finish();
        let arrived = std::thread::spawn(move || {
            let program = load(PROGRAM).unwrap();
            let all = parcel.open(&program);
            let values: Vec<_> = places.iter().map(|place| all[*place].clone()).collect();
            drop(all);
            look(&values, &program)
        });
        arrived.join().unwrap()
    }

    #[test]
    fn values_arrive_as_they_were() {
        let program = load(PROGRAM).unwrap();
        let number = |n: i128| Value::Number(Number::from(n));
        let text = Value::String("é".into());
        let shared = Value::array(vec![number(1), Value::Nil, text.clone()]);
        let entries = [
            (Key::Number(Number::from(2i128)), shared.clone()),
            (Key::String("k".into()), Value::Boolean(true)),
        ];
        let map = Value::map(entries.into_iter().collect());
        let point = Value::structure(program.structs[1].clone(), [number(3)].into());
        let closure = Value::closure(0, "f".into(), [number(4)].into());
        let values = [shared, map, point, closure.clone(), closure, Value::Unset];
        let got = send(&values, &program, |values, program| {
            let texts: Vec<_> = values.iter().map(Value::to_string).collect();
            // The second struct has the same name as the first.
            let Value::Struct(point) = &values[2] else {
                unreachable!()
            };
            assert!(Arc::ptr_eq(&point.ty, &program.structs[1]));
            // With captures, only the same closure is equal.
            assert_eq!(values[3], values[4]);
            let (Value::Array(array), Value::Map(map)) = (&values[0], &values[1]) else {
                unreachable!()
            };
            let Some(Value::Array(inner)) = map.entries.values().next() else {
                unreachable!()
            };
            assert!(Arc::ptr_eq(array, inner));
            texts.join(" ")
        });
        let want = "[1, nil, é] {2: [1, nil, é], k: true} P { x: 3 } fn f fn f <unset>";
        assert_eq!(got, want);
    }

    #[test]
    fn deep_values_need_no_stack() {
        let program = load(PROGRAM).unwrap();
        // Each level holds the one below twice, so without sharing this would
        // never end.
        let mut value = Value::Nil;
        for _ in 0..100_000 {
            value = Value::array(vec![value.clone(), value]);
        }
        let got = send(&[value], &program, |values, _| {
            let mut depth = 0;
            let mut value = &values[0];
            while let Value::Array(array) = value {
                (value, depth) = (&array.items[0], depth + 1);
            }
            depth.to_string()
        });
        assert_eq!(got, "100000");
    }

    #[test]
    fn what_can_change_stays() {
        let program = load(PROGRAM).unwrap();
        let cell = Value::cell(Value::Nil);
        let holder = Value::closure(0, "f".into(), [cell].into());
        let list = Value::array(vec![holder]);
        assert!(Packer::new(&program).add(&list).is_none());
        let router = Value::Router(crate::value::Router::new());
        assert!(Packer::new(&program).add(&router).is_none());
    }
}
