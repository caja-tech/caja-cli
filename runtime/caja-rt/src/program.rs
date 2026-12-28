//! A verified program, in the compact form the interpreter runs.

use crate::value::Value;

/// A register's position in its function's frame.
pub type Register = u32;

#[derive(Debug)]
pub struct Program {
    pub files: Vec<String>,
    pub functions: Vec<Function>,
    pub globals: Vec<String>,
    pub entry: usize,
}

#[derive(Debug)]
pub struct Function {
    pub name: String,
    /// Parameters come first, in order.
    pub register_count: usize,
    pub code: Vec<Op>,
    /// Where each run of instructions comes from, by increasing start.
    pub locations: Vec<Location>,
}

#[derive(Clone, Copy, Debug)]
pub struct Location {
    pub start: usize,
    pub file: usize,
    pub line: u32,
}

impl Function {
    pub fn location(&self, position: usize) -> Option<Location> {
        let after = self.locations.partition_point(|l| l.start <= position);
        self.locations[..after].last().copied()
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Arithmetic {
    Add,
    Sub,
    Mul,
    Div,
    Mod,
    Pow,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Comparison {
    Lt,
    Le,
    Gt,
    Ge,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum SystemCall {
    LogInfo,
    LogWarn,
    LogError,
}

/// The destination comes first. Jump targets are positions in `code`.
#[derive(Debug)]
pub enum Op {
    Const(Register, Value),
    Copy(Register, Register),
    LoadGlobal(Register, usize),
    StoreGlobal(usize, Register),
    Arithmetic(Arithmetic, Register, Register, Register),
    Compare(Comparison, Register, Register, Register),
    Negate(Register, Register),
    Equal(Register, Register, Register),
    NotEqual(Register, Register, Register),
    Not(Register, Register),
    Xor(Register, Register, Register),
    Text(Register, Register),
    Concat(Register, Box<[Register]>),
    Jump(usize),
    /// Jumps when the register holds the given Boolean.
    JumpIf(bool, Register, usize),
    Return(Option<Register>),
    Trap(Box<str>),
    Call(Option<Register>, usize, Box<[Register]>),
    TailCall(usize, Box<[Register]>),
    System(SystemCall, Box<[Register]>),
}
