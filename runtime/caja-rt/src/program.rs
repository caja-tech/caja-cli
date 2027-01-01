//! A verified program, in the compact form the interpreter runs.

use std::collections::HashMap;
use std::sync::Arc;

use crate::number::Number;
use crate::syntax::Refusal;
use crate::value::{Key, Origin, StructType, Value};

/// A register's position in its function's frame.
pub type Register = u32;

#[derive(Debug)]
pub struct Program {
    pub files: Vec<String>,
    pub functions: Vec<Function>,
    pub globals: Vec<String>,
    pub entry: usize,
    /// The function that answers questions, after the entry has run.
    pub oracle: Option<usize>,
    /// Why nobody can ask the program: what it does, and where.
    pub refusals: Vec<Refusal>,
    /// The files that whoever starts the program can name.
    pub options: Vec<String>,
    /// In the order of the file.
    pub structs: Vec<Arc<StructType>>,
    /// The structs of the `http` module, if the program needs it.
    pub http: Option<HttpTypes>,
    /// Whether it may offer tools to agents. Standard output is theirs then.
    pub offers_tools: bool,
}

#[derive(Clone, Debug)]
pub struct HttpTypes {
    pub request: Arc<StructType>,
    pub response: Arc<StructType>,
}

#[derive(Debug)]
pub struct Function {
    pub name: Arc<str>,
    /// The results of earlier calls are kept and reused.
    pub is_memo: bool,
    /// Parameters come first, then captures, both in order.
    pub register_count: usize,
    pub parameters: usize,
    /// Empty, unless the program was loaded for a trace.
    pub details: Details,
    pub code: Vec<Op>,
    /// Where each run of instructions comes from, by increasing start.
    pub locations: Vec<Location>,
}

/// What only a trace needs to know about a function.
#[derive(Debug, Default)]
pub struct Details {
    /// The names of the registers.
    pub registers: Vec<Arc<str>>,
    /// The built-ins that are called and the types that are tested, by the
    /// position of the instruction.
    pub names: HashMap<usize, Arc<str>>,
    /// The names of the fields that are read, by the position of the
    /// instruction and in its path.
    pub fields: HashMap<(usize, usize), Arc<str>>,
    /// The registers that each instruction reads, all in one row, and where
    /// those of each instruction end.
    pub reads: Vec<Register>,
    pub read_ends: Vec<usize>,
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
    /// Only `fuse` uses it.
    Eq,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum SystemCall {
    LogInfo,
    LogWarn,
    LogError,
    LogExport,
    Now,
    Since,
    Sleep,
    Today,
    Random,
    WriteFile,
    NewRouter,
    AddRoute,
    AddFolder,
    AddMiddleware,
    Handlers,
    Middleware,
    Serve,
    NewClient,
    Send,
    LimitRate,
    LimitConcurrency,
    LimitSharedRate,
    Admit,
    Refusal,
    Finish,
    Offer,
    Prepare,
    Respond,
    Attempt,
    OptionFile,
    RefuseOption,
    Fail,
    Kept,
    Keep,
    ReplaceKept,
    Tell,
    NewShared,
    ReadShared,
    StartUpdate,
    EndUpdate,
}

impl SystemCall {
    /// Whether a program may do it while it answers a question from the command
    /// line: if it only reads the clock, waits, or gets a random number, or
    /// prepares a server. The server itself doesn't start then.
    pub fn is_harmless(self) -> bool {
        use SystemCall::{
            AddMiddleware, AddRoute, EndUpdate, Handlers, Keep, Kept, LimitConcurrency, LimitRate,
            Middleware, NewRouter, NewShared, Now, OptionFile, Prepare, Random, ReadShared,
            ReplaceKept, Since, Sleep, StartUpdate, Tell, Today,
        };
        matches!(
            self,
            Now | Today
                | Since
                | Sleep
                | Random
                | NewRouter
                | AddRoute
                | AddMiddleware
                | Handlers
                | Middleware
                | LimitRate
                | LimitConcurrency
                | Prepare
                | OptionFile
                | Kept
                | Keep
                | ReplaceKept
                | Tell
                | NewShared
                | ReadShared
                | StartUpdate
                | EndUpdate
        )
    }

    /// Whether a function that computes a shared value can do this. It must not
    /// wait, and what it notes for the next program only counts at its end.
    pub fn fits_in_update(self) -> bool {
        use SystemCall::{EndUpdate, Keep, Now, Random, ReplaceKept, Since, Tell, Today};
        matches!(
            self,
            EndUpdate | Now | Today | Since | Random | Keep | ReplaceKept | Tell
        )
    }

    /// Whether the task may have to wait for it.
    pub fn may_wait(self) -> bool {
        use SystemCall::{Admit, Attempt, Offer, Respond, Send, Serve, Sleep, StartUpdate};
        matches!(
            self,
            Sleep | Serve | Offer | Send | Admit | Respond | Attempt | StartUpdate
        )
    }
}

/// An operand whose value ends up somewhere else.
#[derive(Clone, Copy, Debug)]
pub struct Source {
    pub register: Register,
    /// Nothing reads the register after this, so its value can be moved out
    /// instead of shared. A value with one owner is written to in place.
    pub last: bool,
}

/// One level of the path `get` and `set` follow.
#[derive(Clone, Copy, Debug)]
pub enum Step {
    /// A struct field, by its position.
    Field(usize),
    /// An array index or a map key.
    Item(Register),
}

/// A pure built-in. The verifier makes sure it gets the arguments it expects.
/// It can take them, or change one in place if nothing else uses it.
pub type NativeFunction = fn(&mut [Value]) -> Result<Value, String>;

/// Tells whether a value has a type. It only looks at what the static type
/// leaves open, and never deeper than the type is.
#[derive(Debug)]
pub enum Check {
    Always,
    OrNil(Box<Check>),
    NotNil(Box<Check>),
    Number,
    String,
    Boolean,
    Date,
    Instant,
    Duration,
    Router,
    Client,
    Limiter,
    Tools,
    Pass,
    Struct(Box<[Arc<StructType>]>),
    Array(Box<Check>),
    /// For the keys and the values.
    Map(Box<Check>, Box<Check>),
    /// Which of the program's functions are accepted.
    Function(Box<[bool]>),
    /// Which functions may give the result of a task: one that calls the
    /// function, and a stream that ends with it.
    Task {
        spawned: Box<[bool]>,
        streamed: Box<[bool]>,
    },
}

impl Check {
    pub fn accepts(&self, value: &Value) -> bool {
        match (self, value) {
            (Check::Always, _) | (Check::OrNil(_), Value::Nil) => true,
            (Check::OrNil(inner), _) => inner.accepts(value),
            (Check::NotNil(inner), _) => *value != Value::Nil && inner.accepts(value),
            (Check::Number, Value::Number(_))
            | (Check::String, Value::String(_))
            | (Check::Boolean, Value::Boolean(_))
            | (Check::Date, Value::Date(_))
            | (Check::Instant, Value::Instant(_))
            | (Check::Duration, Value::Duration(_))
            | (Check::Router, Value::Router(_))
            | (Check::Client, Value::Client(_))
            | (Check::Limiter, Value::Limiter(_))
            | (Check::Tools, Value::Tools(_))
            | (Check::Pass, Value::Pass(_)) => true,
            (Check::Struct(types), Value::Struct(value)) => types.iter().any(|ty| ty.is(&value.ty)),
            (Check::Array(items), Value::Array(array)) => {
                matches!(**items, Check::Always) || array.items.iter().all(|v| items.accepts(v))
            }
            (Check::Map(keys, values), Value::Map(map)) => map
                .entries
                .iter()
                .all(|(key, value)| keys.accepts_key(key) && values.accepts(value)),
            (Check::Function(accepted), Value::Closure(closure)) => accepted[closure.function],
            (Check::Task { spawned, streamed }, Value::Task(task)) => match task.origin {
                Origin::Spawned(function) => spawned[function],
                Origin::Streamed(function) => streamed[function],
            },
            _ => false,
        }
    }

    fn accepts_key(&self, key: &Key) -> bool {
        matches!(
            (self, key),
            (Check::Always, _) | (Check::Number, Key::Number(_)) | (Check::String, Key::String(_))
        )
    }
}

/// The destination comes first. Jump targets are positions in `code`.
#[derive(Debug)]
pub enum Op {
    Const(Register, Value),
    Copy(Register, Source),
    LoadGlobal(Register, usize),
    StoreGlobal(usize, Source),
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
    JumpIfNil(Register, usize),
    Return(Option<Source>),
    Trap(Box<str>),
    Call(Option<Register>, usize, Box<[Source]>),
    /// Calls the function in a register.
    CallValue(Option<Register>, Register, Box<[Source]>),
    TailCall(usize, Box<[Source]>),
    /// Calls a function in a task of its own.
    Spawn(Register, usize, Box<[Source]>),
    SpawnValue(Register, Register, Box<[Source]>),
    /// Waits for a task, and then reads its result if there is a destination.
    Wait(Option<Register>, Register),
    /// The array, and the function of each stage with whether it is safe.
    Stream(Register, Source, Box<[(Register, bool)]>),
    /// `None` captures the closure itself.
    Closure(Register, usize, Box<[Option<Source>]>),
    /// Without a source, the cell has no value yet.
    Cell(Register, Option<Source>),
    CellGet(Register, Register),
    CellSet(Register, Source),
    Active(Register, Source),
    /// The function to apply, and the variables it is applied to.
    React(Register, Register, Box<[Register]>),
    ActiveGet(Register, Register),
    ActiveSet(Register, Source),
    System(Option<Register>, SystemCall, Box<[Register]>),
    Native(Register, NativeFunction, Box<[Source]>),
    Array(Register, Box<[Source]>),
    Map(Register, Box<[(Source, Source)]>),
    /// The fields are in declared order.
    Struct(Register, Arc<StructType>, Box<[Source]>),
    Get(Register, Register, Box<[Step]>),
    Set(Register, Box<[Step]>, Source),
    Is(Register, Register, Check),
    /// The text names the type, for the error.
    Check(Register, Source, Box<(Check, String)>),

    // `fuse` makes these out of the others.
    /// The second operand is a constant.
    ArithmeticWith(Arithmetic, Register, Register, Number),
    CompareWith(Comparison, Register, Register, Value),
    /// Jumps when the comparison gives this Boolean.
    JumpIfCompared(Comparison, bool, Register, Register, usize),
    JumpIfComparedWith(Comparison, bool, Register, Value, usize),
}

impl Details {
    /// The registers that the instruction at this position reads.
    pub fn reads(&self, position: usize) -> &[Register] {
        let start = position.checked_sub(1).map_or(0, |p| self.read_ends[p]);
        &self.reads[start..self.read_ends[position]]
    }
}

impl Op {
    /// Whether it depends on nothing but registers, and changes nothing else.
    pub fn only_computes(&self) -> bool {
        !matches!(
            self,
            Op::LoadGlobal(..)
                | Op::StoreGlobal(..)
                | Op::Spawn(..)
                | Op::SpawnValue(..)
                | Op::Wait(..)
                | Op::Stream(..)
                | Op::System(..)
                | Op::Active(..)
                | Op::React(..)
                | Op::ActiveGet(..)
                | Op::ActiveSet(..)
        )
    }

    /// The function that it names, to call it now or later.
    pub fn function(&self) -> Option<usize> {
        match self {
            Op::Call(_, function, _)
            | Op::TailCall(function, _)
            | Op::Spawn(_, function, _)
            | Op::Closure(_, function, _) => Some(*function),
            _ => None,
        }
    }

    /// The register that gets a new value.
    pub fn destination(&self) -> Option<Register> {
        match self {
            Op::Const(d, _)
            | Op::Copy(d, _)
            | Op::LoadGlobal(d, _)
            | Op::Arithmetic(_, d, ..)
            | Op::Compare(_, d, ..)
            | Op::Negate(d, _)
            | Op::Equal(d, ..)
            | Op::NotEqual(d, ..)
            | Op::Not(d, _)
            | Op::Xor(d, ..)
            | Op::Text(d, _)
            | Op::Concat(d, _)
            | Op::Spawn(d, ..)
            | Op::SpawnValue(d, ..)
            | Op::Stream(d, ..)
            | Op::Closure(d, ..)
            | Op::Cell(d, _)
            | Op::CellGet(d, _)
            | Op::Active(d, _)
            | Op::React(d, ..)
            | Op::ActiveGet(d, _)
            | Op::Native(d, ..)
            | Op::Array(d, _)
            | Op::Map(d, _)
            | Op::Struct(d, ..)
            | Op::Get(d, ..)
            | Op::Is(d, ..)
            | Op::ArithmeticWith(_, d, ..)
            | Op::CompareWith(_, d, ..)
            | Op::Check(d, ..) => Some(*d),
            Op::Call(d, ..) | Op::CallValue(d, ..) | Op::Wait(d, _) | Op::System(d, ..) => *d,
            // The last three change a variable, not the register that holds it.
            Op::StoreGlobal(..)
            | Op::Jump(_)
            | Op::JumpIf(..)
            | Op::JumpIfNil(..)
            | Op::JumpIfCompared(..)
            | Op::JumpIfComparedWith(..)
            | Op::Return(_)
            | Op::Trap(_)
            | Op::TailCall(..)
            | Op::CellSet(..)
            | Op::ActiveSet(..)
            | Op::Set(..) => None,
        }
    }

    pub fn jump_target(&self) -> Option<usize> {
        match self {
            Op::Jump(target)
            | Op::JumpIf(_, _, target)
            | Op::JumpIfNil(_, target)
            | Op::JumpIfCompared(.., target)
            | Op::JumpIfComparedWith(.., target) => Some(*target),
            _ => None,
        }
    }

    pub fn jump_target_mut(&mut self) -> Option<&mut usize> {
        match self {
            Op::Jump(target)
            | Op::JumpIf(_, _, target)
            | Op::JumpIfNil(_, target)
            | Op::JumpIfCompared(.., target)
            | Op::JumpIfComparedWith(.., target) => Some(target),
            _ => None,
        }
    }
}
