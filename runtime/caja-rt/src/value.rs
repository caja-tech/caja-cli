//! Values a program works with while it runs.
//!
//! Arrays, maps and structs are shared and reference-counted. A write goes
//! through `Rc::make_mut`, which copies that level first if anything else
//! still uses it. Values can nest as deep as a program likes, so nothing here
//! may recurse on them: dropping, comparing and printing keep their own lists
//! of what is left to do.

use std::cell::RefCell;
use std::collections::BTreeMap;
use std::fmt;
use std::hash::{Hash, Hasher};
use std::rc::Rc;
use std::sync::Arc;

use crate::http::client::Client;
use crate::http::limits::{Limiter, Pass};
use crate::items::Items;
use crate::mcp::Tools;
use crate::number::Number;
use crate::time::{Date, Duration, Instant};
use crate::trap::Failure;

/// Equality compares content.
#[derive(Clone, Debug)]
pub enum Value {
    /// An unassigned register. The verifier makes sure no program reads one.
    Unset,
    Nil,
    Number(Number),
    Boolean(bool),
    String(Rc<str>),
    Date(Date),
    Instant(Instant),
    Duration(Duration),
    Array(Rc<Array>),
    Map(Rc<Map>),
    Struct(Rc<Struct>),
    Closure(Rc<Closure>),
    /// This and the next are variables. Only a register or a closure can hold
    /// one.
    Cell(Rc<Cell>),
    Active(Rc<Active>),
    Task(Rc<Task>),
    Router(Rc<Router>),
    // Threads can have these together.
    Client(Arc<Client>),
    Limiter(Arc<Limiter>),
    Tools(Arc<Tools>),
    Pass(Rc<Pass>),
}

/// Ordered as maps are read and printed: numbers by value, then strings by
/// code point.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum Key {
    Number(Number),
    String(Rc<str>),
}

#[derive(Clone, Debug)]
pub struct Array {
    pub items: Items,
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

/// A function together with the variables it uses from around it.
#[derive(Debug)]
pub struct Closure {
    /// Its position in the program.
    pub function: usize,
    pub name: Rc<str>,
    /// `Unset` stands for the closure itself.
    pub captures: Box<[Value]>,
    _live: Live,
}

/// A variable that a closure shares with the function that declared it.
#[derive(Debug)]
pub struct Cell {
    pub value: RefCell<Value>,
    _live: Live,
}

/// A reactive variable. It knows what depends on it, but not what it depends
/// on, so that these never form a cycle.
#[derive(Debug)]
pub struct Active {
    /// Its place in the order of creation. Everything it depends on is older.
    pub order: u64,
    pub value: RefCell<Value>,
    /// For a derived variable, the function that gives its value and the last
    /// arguments.
    pub derived: Option<(Rc<Closure>, RefCell<Vec<Value>>)>,
    /// The variables to update, and which of their arguments this one is.
    pub dependents: RefCell<Vec<(Rc<Active>, usize)>>,
    _live: Live,
}

/// What `async` gives: something that finishes later.
#[derive(Debug)]
pub struct Task {
    /// Different for each task.
    pub number: u64,
    pub origin: Origin,
    state: RefCell<TaskState>,
    /// Whether a failure has been raised in a task that waited.
    pub is_noticed: std::cell::Cell<bool>,
    _live: Live,
}

/// What an `http.Router` stands for. Everything that has it adds to the same
/// one.
#[derive(Debug)]
pub struct Router {
    pub routes: RefCell<Vec<Route>>,
    /// The path and the folder.
    pub folders: RefCell<Vec<(Rc<str>, Rc<str>)>>,
    pub middleware: RefCell<Vec<Value>>,
    _live: Live,
}

/// Where the result of a task comes from, by the position of a function in
/// the program.
#[derive(Clone, Copy, Debug)]
pub enum Origin {
    Spawned(usize),
    /// It is the array of what the function gave.
    Streamed(usize),
}

#[derive(Clone, Debug)]
pub enum TaskState {
    Running,
    Done(Option<Value>),
    Failed(Rc<Failure>),
}

#[derive(Debug)]
pub struct StructType {
    /// Without the module.
    pub name: String,
    /// The names of the fields that the text form and JSON show. A value can
    /// have hidden ones after them.
    pub fields: Vec<String>,
    /// Whether this is `reflection.JSON`, whose text is JSON itself.
    pub is_json: bool,
}

impl Value {
    /// Whether the value is all there is of it, so that a copy of its bytes is
    /// another one, and dropping it does nothing.
    #[inline]
    fn is_plain(&self) -> bool {
        matches!(
            self,
            Value::Unset | Value::Nil | Value::Number(_) | Value::Boolean(_)
        )
    }

    /// Drops the value. This is faster for plain ones, which are most of those
    /// in registers.
    #[inline]
    pub(crate) fn discard(self) {
        if self.is_plain() {
            std::mem::forget(self);
        }
    }

    /// Clones the value. This is faster for numbers.
    #[inline]
    pub(crate) fn copy(&self) -> Value {
        match self {
            Value::Number(number) => Value::Number(*number),
            value => value.clone(),
        }
    }

    pub fn array(items: Vec<Value>) -> Value {
        Value::from_items(Items::Own(items))
    }

    pub(crate) fn from_items(items: Items) -> Value {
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

    pub fn closure(function: usize, name: Rc<str>, captures: Box<[Value]>) -> Value {
        Value::Closure(Rc::new(Closure {
            function,
            name,
            captures,
            _live: Live::new(),
        }))
    }

    pub fn cell(value: Value) -> Value {
        Value::Cell(Rc::new(Cell {
            value: RefCell::new(value),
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
            Value::Date(_) => "a Date",
            Value::Instant(_) => "an Instant",
            Value::Duration(_) => "a Duration",
            Value::Array(_) => "an array",
            Value::Map(_) => "a map",
            Value::Struct(value) => &value.ty.name,
            Value::Closure(_) => "a function",
            Value::Cell(_) | Value::Active(_) => "a variable",
            Value::Task(_) => "a task",
            Value::Router(_) => "a router",
            Value::Client(_) => "a client",
            Value::Limiter(_) => "a limiter",
            Value::Tools(_) => "a set of tools",
            Value::Pass(_) => "a pass",
        }
    }

    /// Whether dropping it can drop other values.
    fn owns_values(&self) -> bool {
        self.is_container()
            || matches!(
                self,
                Value::Closure(_)
                    | Value::Cell(_)
                    | Value::Active(_)
                    | Value::Task(_)
                    | Value::Router(_)
            )
    }

    fn is_container(&self) -> bool {
        matches!(self, Value::Array(_) | Value::Map(_) | Value::Struct(_))
    }
}

impl Task {
    pub fn new(number: u64, origin: Origin) -> Rc<Task> {
        Rc::new(Task {
            number,
            origin,
            state: RefCell::new(TaskState::Running),
            is_noticed: std::cell::Cell::new(false),
            _live: Live::new(),
        })
    }

    pub fn state(&self) -> TaskState {
        self.state.borrow().clone()
    }

    pub fn is_running(&self) -> bool {
        matches!(*self.state.borrow(), TaskState::Running)
    }

    pub fn settle(&self, state: TaskState) {
        self.state.replace(state);
    }

    /// Takes its result, which leaves it without one.
    fn take(&mut self) -> Option<Value> {
        match self.state.get_mut() {
            TaskState::Done(result) => result.take(),
            _ => None,
        }
    }
}

/// The method, the path and the function.
pub type Route = (Rc<str>, Rc<str>, Value);

impl Router {
    pub fn new() -> Rc<Router> {
        Rc::new(Router {
            routes: RefCell::default(),
            folders: RefCell::default(),
            middleware: RefCell::default(),
            _live: Live::new(),
        })
    }

    /// The function of each route.
    pub fn handlers(&self) -> Vec<Value> {
        let routes = self.routes.borrow();
        routes
            .iter()
            .map(|(_, _, handler)| handler.clone())
            .collect()
    }

    /// Empties it, giving every function it held.
    fn take(&mut self) -> impl Iterator<Item = Value> + use<> {
        let routes = self
            .routes
            .take()
            .into_iter()
            .map(|(_, _, handler)| handler);
        routes.chain(self.middleware.take())
    }
}

impl Active {
    pub fn new(
        order: u64,
        value: Value,
        derived: Option<(Rc<Closure>, RefCell<Vec<Value>>)>,
    ) -> Rc<Active> {
        Rc::new(Active {
            order,
            value: RefCell::new(value),
            derived,
            dependents: RefCell::default(),
            _live: Live::new(),
        })
    }

    /// Empties it, giving everything it held.
    fn take(&mut self) -> impl Iterator<Item = Value> + use<> {
        let value = self.value.replace(Value::Unset);
        let (closure, arguments) = match self.derived.take() {
            Some((closure, arguments)) => (Some(closure), arguments.take()),
            None => (None, Vec::new()),
        };
        let dependents = self.dependents.take();
        std::iter::once(value)
            .chain(closure.map(Value::Closure))
            .chain(arguments)
            .chain(dependents.into_iter().map(|(d, _)| Value::Active(d)))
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
        release(self.items.take());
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

impl Drop for Closure {
    fn drop(&mut self) {
        release(std::mem::take(&mut self.captures).into_iter());
    }
}

impl Drop for Cell {
    fn drop(&mut self) {
        release(std::iter::once(self.value.replace(Value::Unset)));
    }
}

impl Drop for Active {
    fn drop(&mut self) {
        release(self.take());
    }
}

impl Drop for Task {
    fn drop(&mut self) {
        release(self.take().into_iter());
    }
}

impl Drop for Router {
    fn drop(&mut self) {
        release(self.take());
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
        pending.extend(inner.filter(Value::owns_values));
    };
    match &mut value {
        Value::Array(array) => {
            if let Some(array) = Rc::get_mut(array) {
                keep(&mut array.items.take());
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
        Value::Closure(closure) => {
            if let Some(closure) = Rc::get_mut(closure) {
                keep(&mut std::mem::take(&mut closure.captures).into_iter());
            }
        }
        Value::Cell(cell) => {
            if let Some(cell) = Rc::get_mut(cell) {
                keep(&mut std::iter::once(cell.value.replace(Value::Unset)));
            }
        }
        Value::Active(active) => {
            if let Some(active) = Rc::get_mut(active) {
                keep(&mut active.take());
            }
        }
        Value::Task(task) => {
            if let Some(task) = Rc::get_mut(task) {
                keep(&mut task.take().into_iter());
            }
        }
        Value::Router(router) => {
            if let Some(router) = Rc::get_mut(router) {
                keep(&mut router.take());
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

/// Equal values have equal hashes. Like the rest, it doesn't recurse.
impl Hash for Value {
    fn hash<H: Hasher>(&self, state: &mut H) {
        let mut pending = vec![self];
        while let Some(value) = pending.pop() {
            std::mem::discriminant(value).hash(state);
            match value {
                Value::Unset
                | Value::Nil
                | Value::Cell(_)
                | Value::Active(_)
                | Value::Router(_)
                | Value::Client(_)
                | Value::Limiter(_)
                | Value::Tools(_)
                | Value::Pass(_) => {}
                Value::Task(task) => task.number.hash(state),
                Value::Number(number) => number.hash(state),
                Value::Boolean(boolean) => boolean.hash(state),
                Value::String(string) => string.hash(state),
                Value::Date(date) => date.hash(state),
                Value::Instant(instant) => instant.hash(state),
                Value::Duration(duration) => duration.hash(state),
                Value::Array(array) => {
                    array.items.len().hash(state);
                    pending.extend(array.items.iter());
                }
                Value::Map(map) => {
                    map.entries.len().hash(state);
                    map.entries.keys().for_each(|key| key.hash(state));
                    pending.extend(map.entries.values());
                }
                Value::Struct(value) => {
                    value.ty.name.hash(state);
                    pending.extend(&value.fields);
                }
                Value::Closure(closure) => closure.function.hash(state),
            }
        }
    }
}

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
        (Value::Date(a), Value::Date(b)) => a == b,
        (Value::Instant(a), Value::Instant(b)) => a == b,
        (Value::Duration(a), Value::Duration(b)) => a == b,
        (Value::Array(a), Value::Array(b)) => {
            Rc::ptr_eq(a, b)
                || a.items.len() == b.items.len()
                    && same_items(&mut a.items.iter().zip(b.items.iter()))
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
        // Without captures there is nothing to tell two of them apart.
        (Value::Closure(a), Value::Closure(b)) => {
            Rc::ptr_eq(a, b)
                || a.function == b.function && a.captures.is_empty() && b.captures.is_empty()
        }
        (Value::Cell(a), Value::Cell(b)) => Rc::ptr_eq(a, b),
        (Value::Active(a), Value::Active(b)) => Rc::ptr_eq(a, b),
        (Value::Task(a), Value::Task(b)) => Rc::ptr_eq(a, b),
        (Value::Router(a), Value::Router(b)) => Rc::ptr_eq(a, b),
        (Value::Client(a), Value::Client(b)) => Arc::ptr_eq(a, b),
        (Value::Limiter(a), Value::Limiter(b)) => Arc::ptr_eq(a, b),
        (Value::Tools(a), Value::Tools(b)) => Arc::ptr_eq(a, b),
        (Value::Pass(a), Value::Pass(b)) => Rc::ptr_eq(a, b),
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
                Value::Date(date) => date.fmt(f)?,
                Value::Instant(instant) => instant.fmt(f)?,
                Value::Duration(duration) => duration.fmt(f)?,
                Value::Closure(closure) => write!(f, "fn {}", closure.name)?,
                Value::Cell(_) | Value::Active(_) => f.write_str("<variable>")?,
                Value::Task(_) => f.write_str("task")?,
                Value::Router(_) => f.write_str("router")?,
                Value::Client(_) => f.write_str("client")?,
                Value::Limiter(_) => f.write_str("limiter")?,
                Value::Tools(_) => f.write_str("tools")?,
                Value::Pass(_) => f.write_str("pass")?,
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

/// The number of values with content of their own this thread is using.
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
