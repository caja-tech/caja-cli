//! Runs a verified program.

use std::collections::BTreeMap;
use std::fmt;
use std::io::Write;
use std::rc::Rc;

use crate::number::Number;
use crate::program::{
    Arithmetic, Comparison, Function, Native, Op, Program, Register, Source, Step, SystemCall,
};
use crate::value::{Key, Value};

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
    /// The caller's register for the result.
    destination: Option<Register>,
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
            destination: None,
        },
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
                    if let (Some(register), Some(value)) = (finished.destination, result) {
                        self.set(register, value);
                    }
                }
                Op::Trap(message) => return Err(message.to_string()),
                Op::Call(destination, function, arguments) => {
                    self.count_transfer()?;
                    self.call(*destination, &self.program.functions[*function], arguments)?;
                }
                Op::TailCall(function, arguments) => {
                    self.count_transfer()?;
                    self.tail_call(&self.program.functions[*function], arguments);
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
                    let mut value = self.get(*root);
                    for step in steps {
                        value = self.read_step(value, *step)?;
                    }
                    let value = value.clone();
                    self.set(*d, value);
                }
                Op::Set(root, steps, a) => {
                    let value = self.take(*a);
                    // Out of its register, so that the steps can read others.
                    let position = self.frame.base + *root as usize;
                    let mut root = std::mem::replace(&mut self.registers[position], Value::Unset);
                    self.write_path(&mut root, steps, value)?;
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

    fn call(
        &mut self,
        destination: Option<Register>,
        function: &'a Function,
        arguments: &[Source],
    ) -> Result<(), String> {
        let base = self.registers.len();
        // The running call counts too, besides its callers.
        if self.callers.len() + 1 >= self.limits.frames
            || base + function.register_count > self.limits.registers
        {
            return Err("too many nested calls".to_string());
        }
        for argument in arguments {
            let value = self.take(*argument);
            self.registers.push(value);
        }
        self.registers
            .resize(base + function.register_count, Value::Unset);
        let callee = Frame {
            function,
            position: 0,
            base,
            destination,
        };
        self.callers
            .push(std::mem::replace(&mut self.frame, callee));
        Ok(())
    }

    /// Reuses the running call's frame, so it needs no limit.
    fn tail_call(&mut self, function: &'a Function, arguments: &[Source]) {
        // Copy every argument before replacing any: one may be another's source.
        let copies = self.registers.len();
        for argument in arguments {
            let value = self.take(*argument);
            self.registers.push(value);
        }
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
        let total = self.callers.len() + 1;
        let frames = || std::iter::once(&self.frame).chain(self.callers.iter().rev());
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

const NIL: &str = "value is nil";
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
