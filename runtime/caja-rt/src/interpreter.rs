//! Runs a verified program.

use std::cell::RefCell;
use std::collections::{BTreeMap, HashMap};
use std::fmt;
use std::io::Write;
use std::rc::Rc;

use crate::number::Number;
use crate::program::{
    Arithmetic, Comparison, Function, Native, Op, Program, Register, Source, Step, SystemCall,
};
use crate::value::{Active, Closure, Key, Value};

/// How much a program may use before it traps.
#[derive(Clone, Copy, Debug)]
pub struct Limits {
    /// Nested calls.
    pub frames: usize,
    /// Registers in all active calls together, at 32 bytes each.
    pub registers: usize,
    /// Jumps and calls in the whole run. Every loop contains one.
    pub transfers: u64,
}

impl Default for Limits {
    fn default() -> Limits {
        Limits {
            frames: 1_000_000,
            registers: 16_000_000,
            transfers: u64::MAX,
        }
    }
}

/// A runtime error, with the calls that led to it, innermost first.
#[derive(Debug, PartialEq, Eq)]
pub struct Trap {
    pub message: String,
    pub calls: Vec<String>,
}

impl fmt::Display for Trap {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "error: {}", self.message)?;
        self.calls
            .iter()
            .try_for_each(|call| write!(f, "\n    {call}"))
    }
}

struct Frame<'a> {
    function: &'a Function,
    /// The next instruction.
    position: usize,
    /// Where this call's registers start.
    base: usize,
    destination: Destination,
    /// For a memo function, what to keep its result under.
    memo: Option<Box<MemoKey>>,
}

/// What happens to the result of a call.
enum Destination {
    Nowhere,
    /// A register of the caller.
    Register(Register),
    /// It becomes a new derived variable.
    React(Box<Reaction>),
    Update(Box<Update>),
}

struct Reaction {
    register: Register,
    function: Rc<Closure>,
    sources: Vec<Rc<Active>>,
}

/// The variables that still have to be updated after a write, oldest first.
/// That way each is computed once, after everything it depends on.
struct Update {
    current: Rc<Active>,
    waiting: BTreeMap<u64, Rc<Active>>,
}

/// A memo function and its arguments, compared by content.
#[derive(PartialEq, Eq, Hash)]
struct MemoKey {
    function: usize,
    arguments: Vec<Value>,
}

/// Runs the program and returns the value of its entry function, if any.
pub fn run(
    program: &Program,
    output: &mut dyn Write,
    limits: Limits,
) -> Result<Option<Value>, Trap> {
    let entry = &program.functions[program.entry];
    let mut machine = Machine {
        program,
        output,
        limits,
        globals: vec![Value::Unset; program.globals.len()],
        registers: vec![Value::Unset; entry.register_count],
        callers: Vec::new(),
        frame: Frame {
            function: entry,
            position: 0,
            base: 0,
            destination: Destination::Nowhere,
            memo: None,
        },
        results: HashMap::new(),
        actives: 0,
    };
    machine.run().map_err(|message| Trap {
        calls: machine.describe_calls(),
        message,
    })
}

struct Machine<'a> {
    program: &'a Program,
    output: &'a mut dyn Write,
    limits: Limits,
    globals: Vec<Value>,
    registers: Vec<Value>,
    callers: Vec<Frame<'a>>,
    frame: Frame<'a>,
    /// What memo functions returned.
    results: HashMap<MemoKey, Value>,
    /// How many reactive variables were created.
    actives: u64,
}

impl<'a> Machine<'a> {
    fn get(&self, register: Register) -> &Value {
        &self.registers[self.frame.base + register as usize]
    }

    fn set(&mut self, register: Register, value: Value) {
        self.registers[self.frame.base + register as usize] = value;
    }

    /// The value of an operand that is stored or passed on.
    fn take(&mut self, source: Source) -> Value {
        let value = &mut self.registers[self.frame.base + source.register as usize];
        if source.last {
            std::mem::replace(value, Value::Unset)
        } else {
            value.clone()
        }
    }

    fn take_all(&mut self, sources: &[Source]) -> Vec<Value> {
        sources.iter().map(|&source| self.take(source)).collect()
    }

    /// The verifier has already checked the type of every operand, so the
    /// other cases of these three can't happen.
    fn number(&self, register: Register) -> Number {
        match self.get(register) {
            Value::Number(number) => *number,
            other => unreachable!("expected a Number, found {other:?}"),
        }
    }

    fn boolean(&self, register: Register) -> bool {
        match self.get(register) {
            Value::Boolean(boolean) => *boolean,
            other => unreachable!("expected a Boolean, found {other:?}"),
        }
    }

    fn string(&self, register: Register) -> &str {
        match self.get(register) {
            Value::String(string) => string,
            other => unreachable!("expected a String, found {other:?}"),
        }
    }

    fn closure(&self, register: Register) -> Rc<Closure> {
        match self.get(register) {
            Value::Closure(closure) => closure.clone(),
            other => unreachable!("expected a function, found {other:?}"),
        }
    }

    fn active(&self, register: Register) -> &Rc<Active> {
        match self.get(register) {
            Value::Active(active) => active,
            other => unreachable!("expected a reactive variable, found {other:?}"),
        }
    }

    fn run(&mut self) -> Result<Option<Value>, String> {
        loop {
            let function = self.frame.function;
            let op = &function.code[self.frame.position];
            self.frame.position += 1;
            match op {
                Op::Const(d, value) => self.set(*d, value.clone()),
                Op::Copy(d, a) => {
                    let value = self.take(*a);
                    self.set(*d, value);
                }
                Op::LoadGlobal(d, global) => match &self.globals[*global] {
                    Value::Unset => {
                        let name = &self.program.globals[*global];
                        return Err(format!("'{name}' is read before it has a value"));
                    }
                    value => self.set(*d, value.clone()),
                },
                Op::StoreGlobal(global, a) => self.globals[*global] = self.take(*a),
                Op::Arithmetic(operation, d, a, b) => {
                    let (a, b) = (self.number(*a), self.number(*b));
                    let result = match operation {
                        Arithmetic::Add => a.checked_add(b),
                        Arithmetic::Sub => a.checked_sub(b),
                        Arithmetic::Mul => a.checked_mul(b),
                        Arithmetic::Div => a.checked_div(b),
                        Arithmetic::Mod => a.checked_rem(b),
                        Arithmetic::Pow => a.checked_pow(b),
                    };
                    self.set(*d, Value::Number(result.map_err(|e| e.to_string())?));
                }
                Op::Compare(comparison, d, a, b) => {
                    let (a, b) = (self.number(*a), self.number(*b));
                    let result = match comparison {
                        Comparison::Lt => a < b,
                        Comparison::Le => a <= b,
                        Comparison::Gt => a > b,
                        Comparison::Ge => a >= b,
                    };
                    self.set(*d, Value::Boolean(result));
                }
                Op::Negate(d, a) => self.set(*d, Value::Number(-self.number(*a))),
                Op::Equal(d, a, b) => {
                    let equal = self.get(*a) == self.get(*b);
                    self.set(*d, Value::Boolean(equal));
                }
                Op::NotEqual(d, a, b) => {
                    let different = self.get(*a) != self.get(*b);
                    self.set(*d, Value::Boolean(different));
                }
                Op::Not(d, a) => self.set(*d, Value::Boolean(!self.boolean(*a))),
                Op::Xor(d, a, b) => {
                    let different = self.boolean(*a) != self.boolean(*b);
                    self.set(*d, Value::Boolean(different));
                }
                Op::Text(d, a) => {
                    let text = match self.get(*a) {
                        string @ Value::String(_) => string.clone(),
                        value => Value::String(value.to_string().into()),
                    };
                    self.set(*d, text);
                }
                Op::Concat(d, parts) => {
                    let mut text = String::new();
                    for part in parts {
                        text.push_str(self.string(*part));
                    }
                    self.set(*d, Value::String(text.into()));
                }
                Op::Jump(target) => {
                    self.count_transfer()?;
                    self.frame.position = *target;
                }
                Op::JumpIf(wanted, condition, target) => {
                    if self.boolean(*condition) == *wanted {
                        self.count_transfer()?;
                        self.frame.position = *target;
                    }
                }
                Op::JumpIfNil(a, target) => {
                    if matches!(self.get(*a), Value::Nil) {
                        self.count_transfer()?;
                        self.frame.position = *target;
                    }
                }
                Op::Return(result) => {
                    let result = result.map(|source| self.take(source));
                    self.registers.truncate(self.frame.base);
                    let Some(caller) = self.callers.pop() else {
                        return Ok(result);
                    };
                    let finished = std::mem::replace(&mut self.frame, caller);
                    if let (Some(key), Some(value)) = (finished.memo, &result) {
                        self.results.insert(*key, value.clone());
                    }
                    self.deliver(finished.destination, result)?;
                }
                Op::Trap(message) => return Err(message.to_string()),
                Op::Call(destination, function, arguments) => {
                    let base = self.registers.len();
                    self.push_all(arguments);
                    let destination =
                        destination.map_or(Destination::Nowhere, Destination::Register);
                    self.call(destination, *function, base)?;
                }
                Op::CallValue(destination, function, arguments) => {
                    let closure = self.closure(*function);
                    let base = self.registers.len();
                    self.push_all(arguments);
                    self.push_captures(&closure);
                    let destination =
                        destination.map_or(Destination::Nowhere, Destination::Register);
                    self.call(destination, closure.function, base)?;
                }
                Op::TailCall(function, arguments) => {
                    self.count_transfer()?;
                    self.tail_call(&self.program.functions[*function], arguments);
                }
                Op::Closure(d, function, captures) => {
                    let captures = captures
                        .iter()
                        .map(|capture| capture.map_or(Value::Unset, |source| self.take(source)))
                        .collect();
                    let name = self.program.functions[*function].name.clone();
                    self.set(*d, Value::closure(*function, name, captures));
                }
                Op::Cell(d, a) => {
                    let value = a.map_or(Value::Unset, |source| self.take(source));
                    self.set(*d, Value::cell(value));
                }
                Op::CellGet(d, cell) => {
                    let Value::Cell(cell) = self.get(*cell) else {
                        unreachable!("the verifier checks the type of every operand");
                    };
                    let value = cell.value.borrow().clone();
                    if matches!(value, Value::Unset) {
                        return Err(NO_VALUE_YET.to_string());
                    }
                    self.set(*d, value);
                }
                Op::CellSet(cell, a) => {
                    let value = self.take(*a);
                    let Value::Cell(cell) = self.get(*cell) else {
                        unreachable!("the verifier checks the type of every operand");
                    };
                    // The old value may own much, so drop it after the borrow.
                    drop(cell.value.replace(value));
                }
                Op::Active(d, a) => {
                    let value = self.take(*a);
                    let active = self.new_active(value, None);
                    self.set(*d, Value::Active(active));
                }
                Op::React(d, function, sources) => {
                    let function = self.closure(*function);
                    let sources: Vec<_> = sources.iter().map(|s| self.active(*s).clone()).collect();
                    let arguments: Vec<_> =
                        sources.iter().map(|s| s.value.borrow().clone()).collect();
                    let reaction = Destination::React(Box::new(Reaction {
                        register: *d,
                        function: function.clone(),
                        sources,
                    }));
                    let base = self.push_reaction(&function, arguments);
                    self.call(reaction, function.function, base)?;
                }
                Op::ActiveGet(d, active) => {
                    let value = self.active(*active).value.borrow().clone();
                    self.set(*d, value);
                }
                Op::ActiveSet(active, a) => {
                    let value = self.take(*a);
                    let current = self.active(*active).clone();
                    let update = Update {
                        current,
                        waiting: BTreeMap::new(),
                    };
                    self.deliver(Destination::Update(Box::new(update)), Some(value))?;
                }
                Op::System(call, arguments) => self.system(*call, arguments)?,
                Op::Native(d, native, arguments) => {
                    let arguments = self.take_all(arguments);
                    self.set(*d, run_native(*native, arguments)?);
                }
                Op::Array(d, items) => {
                    let items = self.take_all(items);
                    self.set(*d, Value::array(items));
                }
                Op::Map(d, pairs) => {
                    let mut entries = BTreeMap::new();
                    for (key, value) in pairs {
                        let key = map_key(&self.take(*key))?;
                        entries.insert(key, self.take(*value));
                    }
                    self.set(*d, Value::map(entries));
                }
                Op::Struct(d, ty, fields) => {
                    let fields = self.take_all(fields).into();
                    self.set(*d, Value::structure(ty.clone(), fields));
                }
                Op::Get(d, root, steps) => {
                    let root = self.get(*root);
                    let cell = match root {
                        Value::Cell(cell) => Some(cell.value.borrow()),
                        _ => None,
                    };
                    let mut value = cell.as_deref().unwrap_or(root);
                    for step in steps {
                        value = self.read_step(value, *step)?;
                    }
                    let value = value.clone();
                    drop(cell);
                    self.set(*d, value);
                }
                Op::Set(root, steps, a) => {
                    let value = self.take(*a);
                    // Out of its register, so that the steps can read others.
                    let position = self.frame.base + *root as usize;
                    let mut root = std::mem::replace(&mut self.registers[position], Value::Unset);
                    match &root {
                        Value::Cell(cell) => {
                            let mut inner = cell.value.replace(Value::Unset);
                            self.write_path(&mut inner, steps, value)?;
                            cell.value.replace(inner);
                        }
                        _ => self.write_path(&mut root, steps, value)?,
                    }
                    self.registers[position] = root;
                }
                Op::Is(d, a, check) => {
                    let result = check.accepts(self.get(*a));
                    self.set(*d, Value::Boolean(result));
                }
                Op::Check(d, a, check) => {
                    let (check, wanted) = &**check;
                    let value = self.take(*a);
                    if !check.accepts(&value) {
                        return Err(match value {
                            Value::Nil => NIL.to_string(),
                            _ => format!("expected {wanted}, found {}", value.kind()),
                        });
                    }
                    self.set(*d, value);
                }
            }
        }
    }

    fn count_transfer(&mut self) -> Result<(), String> {
        if self.limits.transfers == 0 {
            return Err("the program ran for too long".to_string());
        }
        self.limits.transfers -= 1;
        Ok(())
    }

    fn push_all(&mut self, sources: &[Source]) {
        for source in sources {
            let value = self.take(*source);
            self.registers.push(value);
        }
    }

    /// Puts what a closure holds after the arguments of its call.
    fn push_captures(&mut self, closure: &Rc<Closure>) {
        self.registers
            .extend(closure.captures.iter().map(|value| match value {
                Value::Unset => Value::Closure(closure.clone()),
                value => value.clone(),
            }));
    }

    /// Prepares the call that computes a derived variable, and returns where
    /// its registers start.
    fn push_reaction(&mut self, function: &Rc<Closure>, arguments: Vec<Value>) -> usize {
        let base = self.registers.len();
        self.registers.extend(arguments);
        self.push_captures(function);
        base
    }

    /// Calls a function whose arguments and captures are the registers from
    /// `base` on.
    fn call(
        &mut self,
        destination: Destination,
        function: usize,
        base: usize,
    ) -> Result<(), String> {
        match self.enter(destination, function, base)? {
            Some((destination, result)) => self.deliver(destination, Some(result)),
            None => Ok(()),
        }
    }

    /// Starts a call. If its result is already known, nothing runs, and this
    /// returns the result and where it goes.
    fn enter(
        &mut self,
        destination: Destination,
        index: usize,
        base: usize,
    ) -> Result<Option<(Destination, Value)>, String> {
        self.count_transfer()?;
        let function = &self.program.functions[index];
        let mut memo = None;
        if function.is_memo {
            let key = MemoKey {
                function: index,
                arguments: self.registers[base..].iter().map(current_value).collect(),
            };
            if let Some(result) = self.results.get(&key) {
                let result = result.clone();
                self.registers.truncate(base);
                return Ok(Some((destination, result)));
            }
            memo = Some(Box::new(key));
        }
        // The running call counts too, besides its callers.
        if self.callers.len() + 1 >= self.limits.frames
            || base + function.register_count > self.limits.registers
        {
            return Err("too many nested calls".to_string());
        }
        self.registers
            .resize(base + function.register_count, Value::Unset);
        let callee = Frame {
            function,
            position: 0,
            base,
            destination,
            memo,
        };
        self.callers
            .push(std::mem::replace(&mut self.frame, callee));
        Ok(None)
    }

    /// Puts the result of a call where it belongs. An update may need another
    /// call for that, which this starts.
    fn deliver(
        &mut self,
        mut destination: Destination,
        mut result: Option<Value>,
    ) -> Result<(), String> {
        loop {
            let Some(value) = result else { return Ok(()) };
            let mut update = match destination {
                Destination::Nowhere => return Ok(()),
                Destination::Register(register) => {
                    self.set(register, value);
                    return Ok(());
                }
                Destination::React(reaction) => {
                    self.finish_reaction(*reaction, value);
                    return Ok(());
                }
                Destination::Update(update) => update,
            };
            for (dependent, argument) in update.current.dependents.borrow().iter() {
                if let Some((_, arguments)) = &dependent.derived {
                    arguments.borrow_mut()[*argument] = value.clone();
                }
                update.waiting.insert(dependent.order, dependent.clone());
            }
            drop(update.current.value.replace(value));
            let Some((_, next)) = update.waiting.pop_first() else {
                return Ok(());
            };
            let Some((function, arguments)) = &next.derived else {
                unreachable!("only a derived variable depends on others");
            };
            let function = function.clone();
            let arguments = arguments.borrow().clone();
            update.current = next;
            let base = self.push_reaction(&function, arguments);
            match self.enter(Destination::Update(update), function.function, base)? {
                Some((again, known)) => (destination, result) = (again, Some(known)),
                None => return Ok(()),
            }
        }
    }

    fn new_active(
        &mut self,
        value: Value,
        derived: Option<(Rc<Closure>, RefCell<Vec<Value>>)>,
    ) -> Rc<Active> {
        self.actives += 1;
        Active::new(self.actives, value, derived)
    }

    fn finish_reaction(&mut self, reaction: Reaction, value: Value) {
        let Reaction {
            register,
            function,
            sources,
        } = reaction;
        let arguments = sources.iter().map(|s| s.value.borrow().clone()).collect();
        let active = self.new_active(value, Some((function, RefCell::new(arguments))));
        for (argument, source) in sources.iter().enumerate() {
            let mut dependents = source.dependents.borrow_mut();
            dependents.push((active.clone(), argument));
        }
        self.set(register, Value::Active(active));
    }

    /// Reuses the running call's frame, so it needs no limit.
    fn tail_call(&mut self, function: &'a Function, arguments: &[Source]) {
        // Copy every argument before replacing any: one may be another's source.
        let copies = self.registers.len();
        self.push_all(arguments);
        let base = self.frame.base;
        self.registers.drain(base..copies);
        self.registers
            .resize(base + function.register_count, Value::Unset);
        self.frame.function = function;
        self.frame.position = 0;
    }

    fn read_step<'v>(&self, value: &'v Value, step: Step) -> Result<&'v Value, String> {
        match (value, step) {
            (Value::Struct(value), Step::Field(index)) => Ok(&value.fields[index]),
            (Value::Array(array), Step::Item(index)) => {
                let index = array_index(self.number(index), array.items.len())?;
                Ok(&array.items[index])
            }
            (Value::Map(map), Step::Item(key)) => {
                let key = map_key(self.get(key))?;
                map.entries.get(&key).ok_or_else(|| MISSING_KEY.to_string())
            }
            (Value::Nil, _) => Err(NIL.to_string()),
            _ => unreachable!("the verifier checks the type of every level"),
        }
    }

    /// Replaces the value at the end of a path. `make_mut` copies each level
    /// that is shared, and only that level.
    fn write_path(&self, root: &mut Value, steps: &[Step], value: Value) -> Result<(), String> {
        let mut target = root;
        for (position, step) in steps.iter().enumerate() {
            target = match (target, *step) {
                (Value::Struct(value), Step::Field(index)) => {
                    &mut Rc::make_mut(value).fields[index]
                }
                (Value::Array(array), Step::Item(index)) => {
                    let index = array_index(self.number(index), array.items.len())?;
                    &mut Rc::make_mut(array).items[index]
                }
                (Value::Map(map), Step::Item(key)) => {
                    let key = map_key(self.get(key))?;
                    if position + 1 == steps.len() {
                        Rc::make_mut(map).entries.insert(key, value);
                        return Ok(());
                    }
                    let entry = Rc::make_mut(map).entries.get_mut(&key);
                    entry.ok_or_else(|| MISSING_KEY.to_string())?
                }
                (Value::Nil, _) => return Err(NIL.to_string()),
                _ => unreachable!("the verifier checks the type of every level"),
            };
        }
        *target = value;
        Ok(())
    }

    fn system(&mut self, call: SystemCall, arguments: &[Register]) -> Result<(), String> {
        let level = match call {
            SystemCall::LogInfo => "INFO",
            SystemCall::LogWarn => "WARN",
            SystemCall::LogError => "ERROR",
        };
        let base = self.frame.base;
        let [message, value] = arguments else {
            unreachable!("the verifier checks the number of arguments");
        };
        let message = &self.registers[base + *message as usize];
        let value = &self.registers[base + *value as usize];
        writeln!(self.output, "[{level}] {message} {value}")
            .map_err(|e| format!("cannot write output: {e}"))
    }

    /// The active calls, innermost first. Very deep stacks lose their middle.
    fn describe_calls(&self) -> Vec<String> {
        const SHOWN_AT_EACH_END: usize = 10;
        let describe = |frame: &Frame| {
            let function = frame.function;
            // The position has moved past the instruction that is running.
            match function.location(frame.position.saturating_sub(1)) {
                Some(location) => format!(
                    "at {} ({}:{})",
                    function.name, self.program.files[location.file], location.line
                ),
                None => format!("at {}", function.name),
            }
        };
        // A function that says nothing about where it comes from was made by
        // the compiler, and would mean nothing to the reader.
        let frames = || {
            std::iter::once(&self.frame).chain(
                (self.callers.iter().rev()).filter(|frame| !frame.function.locations.is_empty()),
            )
        };
        let total = frames().count();
        if total <= 2 * SHOWN_AT_EACH_END + 1 {
            return frames().map(describe).collect();
        }
        let hidden = total - 2 * SHOWN_AT_EACH_END;
        frames()
            .take(SHOWN_AT_EACH_END)
            .map(describe)
            .chain([format!("... {hidden} more calls")])
            .chain(frames().skip(total - SHOWN_AT_EACH_END).map(describe))
            .collect()
    }
}

/// What a memo function's result depends on: for a shared variable, what it
/// holds now.
fn current_value(value: &Value) -> Value {
    match value {
        Value::Cell(cell) => cell.value.borrow().clone(),
        Value::Active(active) => active.value.borrow().clone(),
        value => value.clone(),
    }
}

const NIL: &str = "value is nil";
const NO_VALUE_YET: &str = "a variable is read before it has a value";
const MISSING_KEY: &str = "key not found";

fn array_index(index: Number, length: usize) -> Result<usize, String> {
    match index.to_index() {
        None => Err("index must be a whole number".to_string()),
        Some(index) if index >= length => Err("index out of range".to_string()),
        Some(index) => Ok(index),
    }
}

fn map_key(value: &Value) -> Result<Key, String> {
    Key::new(value).ok_or_else(|| {
        let kind = value.kind();
        format!("a map key must be a Number or a String, found {kind}")
    })
}

fn run_native(native: Native, arguments: Vec<Value>) -> Result<Value, String> {
    let mut arguments = arguments.into_iter();
    let first = arguments.next();
    let second = arguments.next();
    Ok(match (native, first, second) {
        (Native::ArrayLen, Some(Value::Array(array)), None) => {
            Value::Number(Number::from(array.items.len()))
        }
        (Native::ArrayPush, Some(Value::Array(mut array)), Some(item)) => {
            Rc::make_mut(&mut array).items.push(item);
            Value::Array(array)
        }
        (Native::MapContainsKey, Some(Value::Map(map)), Some(key)) => {
            Value::Boolean(map.entries.contains_key(&map_key(&key)?))
        }
        (Native::MapDelete, Some(Value::Map(mut map)), Some(key)) => {
            let key = map_key(&key)?;
            if map.entries.contains_key(&key) {
                Rc::make_mut(&mut map).entries.remove(&key);
            }
            Value::Map(map)
        }
        (Native::MapKeys, Some(Value::Map(map)), None) => {
            Value::array(map.entries.keys().map(Key::value).collect())
        }
        (Native::MapValues, Some(Value::Map(map)), None) => {
            Value::array(map.entries.values().cloned().collect())
        }
        _ => unreachable!("the verifier checks the arguments of every built-in"),
    })
}
