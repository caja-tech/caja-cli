//! Runs a verified program.

use std::fmt;
use std::io::Write;

use crate::number::Number;
use crate::program::{Arithmetic, Comparison, Function, Op, Program, Register, SystemCall};
use crate::value::Value;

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
                Op::Copy(d, a) => self.set(*d, self.get(*a).clone()),
                Op::LoadGlobal(d, global) => match &self.globals[*global] {
                    Value::Unset => {
                        let name = &self.program.globals[*global];
                        return Err(format!("'{name}' is read before it has a value"));
                    }
                    value => self.set(*d, value.clone()),
                },
                Op::StoreGlobal(global, a) => self.globals[*global] = self.get(*a).clone(),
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
                Op::Return(result) => {
                    let result = result.map(|register| self.get(register).clone());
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
        arguments: &[Register],
    ) -> Result<(), String> {
        let base = self.registers.len();
        // The running call counts too, besides its callers.
        if self.callers.len() + 1 >= self.limits.frames
            || base + function.register_count > self.limits.registers
        {
            return Err("too many nested calls".to_string());
        }
        for argument in arguments {
            self.registers.push(self.get(*argument).clone());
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
    fn tail_call(&mut self, function: &'a Function, arguments: &[Register]) {
        // Copy every argument before replacing any: one may be another's source.
        let copies = self.registers.len();
        for argument in arguments {
            self.registers.push(self.get(*argument).clone());
        }
        let base = self.frame.base;
        self.registers.drain(base..copies);
        self.registers
            .resize(base + function.register_count, Value::Unset);
        self.frame.function = function;
        self.frame.position = 0;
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
