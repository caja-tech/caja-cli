//! A verified program, in the compact form the interpreter runs.

use std::rc::Rc;

use crate::value::{Key, Origin, StructType, Value};

/// A register's position in its function's frame.
pub type Register = u32;

#[derive(Debug)]
pub struct Program {
    pub files: Vec<String>,
    pub functions: Vec<Function>,
    pub globals: Vec<String>,
    pub entry: usize,
    /// The structs of the `http` module, if the program needs it.
    pub http: Option<HttpTypes>,
}

#[derive(Clone, Debug)]
pub struct HttpTypes {
    pub request: Rc<StructType>,
    pub response: Rc<StructType>,
}

#[derive(Debug)]
pub struct Function {
    pub name: Rc<str>,
    /// The results of earlier calls are kept and reused.
    pub is_memo: bool,
    /// Parameters come first, then captures, both in order.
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
pub type NativeFunction = fn(Vec<Value>) -> Result<Value, String>;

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
    Pass,
    Struct(Box<[Rc<StructType>]>),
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
            | (Check::Pass, Value::Pass(_)) => true,
            (Check::Struct(types), Value::Struct(value)) => {
                types.iter().any(|ty| Rc::ptr_eq(ty, &value.ty))
            }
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
    Struct(Register, Rc<StructType>, Box<[Source]>),
    Get(Register, Register, Box<[Step]>),
    Set(Register, Box<[Step]>, Source),
    Is(Register, Register, Check),
    /// The text names the type, for the error.
    Check(Register, Source, Box<(Check, String)>),
}
