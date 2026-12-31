//! Reads the text of a `.cajail` file. This stage knows the shape of a line
//! but not what it means; `verify` checks that.

use std::fmt;
use std::sync::Arc;

use crate::number::Number;
use crate::time::Date;
use crate::value::Value;

/// The IL version this runtime reads.
pub const IL_VERSION: u32 = 1;

/// A problem in an IL file, at a line of that file.
#[derive(Debug, PartialEq, Eq)]
pub struct IlError {
    pub line: usize,
    pub message: String,
}

impl fmt::Display for IlError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "invalid IL at line {}: {}", self.line, self.message)
    }
}

pub type Result<T> = std::result::Result<T, IlError>;

pub fn error<T>(line: usize, message: impl Into<String>) -> Result<T> {
    Err(IlError {
        line,
        message: message.into(),
    })
}

/// How deep a type may nest. Reading and comparing types is recursive.
const MAX_TYPE_DEPTH: usize = 50;

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Type {
    Number,
    String,
    Boolean,
    Date,
    Instant,
    Duration,
    /// Any value; it carries its real type at runtime.
    Any,
    /// No value. Only valid as a return type.
    Nothing,
    Array(Arc<Type>),
    /// Keys and values.
    Map(Arc<Type>, Arc<Type>),
    /// Never holds another `Nullable`, or `Any`.
    Nullable(Arc<Type>),
    /// A struct or a union.
    Named(Arc<str>),
    /// Parameters and result.
    Function(Arc<[Type]>, Arc<Type>),
    /// A variable shared with closures. Only a register can have this type or
    /// the next, never a part of another type.
    Cell(Arc<Type>),
    /// A reactive variable.
    Active(Arc<Type>),
    /// Something that finishes later. It can hold `Nothing`.
    Task(Arc<Type>),
    /// Shared memory. As with a variable, no other type can have it.
    Shared(Arc<Type>),
    Router,
    Client,
    Limiter,
    Tools,
    Pass,
}

impl Type {
    /// Whether this is the type of a Caja value, and not of a variable.
    pub fn is_value(&self) -> bool {
        !matches!(
            self,
            Type::Nothing | Type::Cell(_) | Type::Active(_) | Type::Shared(_)
        )
    }
}

impl fmt::Display for Type {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Type::Number => f.write_str("Number"),
            Type::String => f.write_str("String"),
            Type::Boolean => f.write_str("Boolean"),
            Type::Date => f.write_str("Date"),
            Type::Instant => f.write_str("Instant"),
            Type::Duration => f.write_str("Duration"),
            Type::Any => f.write_str("Any"),
            Type::Nothing => f.write_str("Nothing"),
            Type::Array(item) => write!(f, "[{item}]"),
            Type::Map(key, value) => write!(f, "map[{key}]{value}"),
            Type::Nullable(inner) if matches!(**inner, Type::Map(..) | Type::Function(..)) => {
                write!(f, "({inner})?")
            }
            Type::Nullable(inner) => write!(f, "{inner}?"),
            Type::Named(name) => f.write_str(name),
            Type::Function(parameters, result) => {
                f.write_str("fn(")?;
                for (index, parameter) in parameters.iter().enumerate() {
                    let separator = if index > 0 { ", " } else { "" };
                    write!(f, "{separator}{parameter}")?;
                }
                write!(f, ") -> {result}")
            }
            Type::Cell(inner) => write!(f, "Cell<{inner}>"),
            Type::Active(inner) => write!(f, "Active<{inner}>"),
            Type::Task(inner) => write!(f, "Task<{inner}>"),
            Type::Shared(inner) => write!(f, "Shared<{inner}>"),
            Type::Router => f.write_str("Router"),
            Type::Client => f.write_str("Client"),
            Type::Limiter => f.write_str("Limiter"),
            Type::Tools => f.write_str("Tools"),
            Type::Pass => f.write_str("Pass"),
        }
    }
}

#[derive(Debug, Default)]
pub struct Module {
    pub files: Vec<String>,
    pub needs: Vec<String>,
    /// The entry function's name and the line that names it.
    pub entry: Option<(usize, String)>,
    /// The function that answers questions, with its line.
    pub oracle: Option<(usize, String)>,
    /// Why the program can't be asked: what it does, and where.
    pub refusals: Vec<Refusal>,
    /// The files that whoever starts the program can name.
    pub options: Vec<String>,
    pub types: Vec<TypeDeclaration>,
    pub globals: Vec<Variable>,
    pub functions: Vec<Function>,
}

/// An effect that a program can't have while it answers questions.
#[derive(Debug)]
pub struct Refusal {
    pub effect: String,
    pub file: usize,
    pub line: u32,
}

#[derive(Debug)]
pub struct TypeDeclaration {
    pub line: usize,
    pub name: String,
    pub definition: Definition,
}

#[derive(Debug)]
pub enum Definition {
    /// Only the first ones are shown: the others are hidden.
    Struct(Vec<Variable>, usize),
    /// The names of its structs.
    Union(Vec<String>),
}

#[derive(Debug)]
pub struct Variable {
    pub line: usize,
    pub name: String,
    pub ty: Type,
}

#[derive(Debug)]
pub struct Function {
    pub line: usize,
    pub name: String,
    pub is_memo: bool,
    /// What a closure of this function holds.
    pub captures: Vec<Variable>,
    pub parameters: Vec<Variable>,
    pub result: Type,
    pub registers: Vec<Variable>,
    pub body: Vec<Line>,
    /// The line of `.end`.
    pub end: usize,
}

#[derive(Debug)]
pub struct Line {
    pub line: usize,
    pub item: Item,
}

#[derive(Debug)]
pub enum Item {
    Label(String),
    Location {
        file: usize,
        line: u32,
    },
    Instruction {
        name: String,
        operands: Vec<Operand>,
    },
}

#[derive(Debug)]
pub enum Operand {
    Register(String),
    Global(String),
    Literal(Value),
    /// `_`: the callee returns nothing.
    Discard,
    /// A label.
    Name(String),
    /// `@f(%a, %b)`; the target keeps its `@`.
    Call {
        target: String,
        arguments: Vec<String>,
    },
    /// `%f(%a, %b)`
    CallValue {
        target: String,
        arguments: Vec<String>,
    },
    /// `%f [%x, %y]`
    Reaction {
        function: String,
        sources: Vec<String>,
    },
    /// `@f [%a, self]`; `self` is `None`.
    Closure {
        function: String,
        captures: Vec<Option<String>>,
    },
    /// `%a.items[%i]`
    Path {
        root: String,
        steps: Vec<Step>,
    },
    Type(Type),
    /// `[%a, %b]`
    Registers(Vec<String>),
    /// `[%f, safe %g]`: the functions, and whether each is safe.
    Stages(Vec<(String, bool)>),
    /// `{ %k: %v }`
    Pairs(Vec<(String, String)>),
    /// `T { name: %a }`
    Fields {
        ty: String,
        values: Vec<(String, String)>,
    },
}

#[derive(Debug)]
pub enum Step {
    Field(String),
    /// The register that holds an index or a key.
    Item(String),
}

#[derive(Clone, Debug, PartialEq)]
enum Token {
    /// A bare word, possibly dotted: `add`, `log.info`, `.func`.
    Word(String),
    Register(String),
    Global(String),
    Text(Arc<str>),
    Number(Number),
    Symbol(char),
    Arrow,
}

impl fmt::Display for Token {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Token::Word(word) => write!(f, "'{word}'"),
            Token::Register(name) => write!(f, "'%{name}'"),
            Token::Global(name) => write!(f, "'@{name}'"),
            Token::Text(_) => f.write_str("a string"),
            Token::Number(number) => write!(f, "'{number}'"),
            Token::Symbol(symbol) => write!(f, "'{symbol}'"),
            Token::Arrow => f.write_str("'->'"),
        }
    }
}

fn is_name_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || c == '_' || c == '.'
}

fn tokenize(line: usize, text: &str) -> Result<Vec<Token>> {
    let mut tokens = Vec::new();
    let mut rest = text;
    loop {
        rest = rest.trim_start();
        let Some(first) = rest.chars().next() else {
            return Ok(tokens);
        };
        let word_length = |s: &str| s.find(|c| !is_name_char(c)).unwrap_or(s.len());
        match first {
            ';' => return Ok(tokens),
            '"' => {
                let (value, length) = read_string(line, rest)?;
                tokens.push(Token::Text(value.into()));
                rest = &rest[length..];
            }
            '%' | '@' => {
                let length = word_length(&rest[1..]);
                if length == 0 {
                    return error(line, format!("expected a name after '{first}'"));
                }
                let name = rest[1..=length].to_string();
                tokens.push(if first == '%' {
                    Token::Register(name)
                } else {
                    Token::Global(name)
                });
                rest = &rest[length + 1..];
            }
            '-' if rest.starts_with("->") => {
                tokens.push(Token::Arrow);
                rest = &rest[2..];
            }
            '-' | '0'..='9' => {
                let digits = &rest[1..];
                let length = 1 + word_length(digits);
                let Some(number) = Number::parse(&rest[..length]) else {
                    return error(line, format!("invalid number '{}'", &rest[..length]));
                };
                tokens.push(Token::Number(number));
                rest = &rest[length..];
            }
            c if is_name_char(c) => {
                let length = word_length(rest);
                tokens.push(Token::Word(rest[..length].to_string()));
                rest = &rest[length..];
            }
            ',' | ':' | '(' | ')' | '[' | ']' | '{' | '}' | '?' | '|' | '=' | '<' | '>' => {
                tokens.push(Token::Symbol(first));
                rest = &rest[1..];
            }
            _ => return error(line, format!("unexpected character {first:?}")),
        }
    }
}

/// Splits `total.2.name` into the register `total.2` and the fields `.name`.
/// A register's own suffixes are numbers, which no field name starts with.
fn split_register(name: &str) -> (&str, &str) {
    let mut end = name.find('.').unwrap_or(name.len());
    while name[end..].starts_with('.') && name[end + 1..].starts_with(|c: char| c.is_ascii_digit())
    {
        end += 1 + name[end + 1..].find('.').unwrap_or(name.len() - end - 1);
    }
    name.split_at(end)
}

/// Reads the quoted string at the start of `text`. Returns its value and its
/// length in bytes, including both quotes.
fn read_string(line: usize, text: &str) -> Result<(String, usize)> {
    let mut value = String::new();
    let mut chars = text.char_indices().skip(1);
    while let Some((index, c)) = chars.next() {
        match c {
            '"' => return Ok((value, index + 1)),
            '\\' => match chars.next().map(|(_, c)| c) {
                Some('n') => value.push('\n'),
                Some('r') => value.push('\r'),
                Some('t') => value.push('\t'),
                Some(c @ ('"' | '\\')) => value.push(c),
                Some('u') => {
                    let digits: Option<String> = match chars.next() {
                        Some((_, '{')) => {
                            let mut digits = String::new();
                            loop {
                                match chars.next() {
                                    Some((_, '}')) => break Some(digits),
                                    Some((_, c)) if digits.len() < 6 => digits.push(c),
                                    _ => break None,
                                }
                            }
                        }
                        _ => None,
                    };
                    let decoded = digits
                        .filter(|d| d.bytes().all(|b| b.is_ascii_hexdigit()))
                        .and_then(|d| u32::from_str_radix(&d, 16).ok())
                        .and_then(char::from_u32);
                    match decoded {
                        Some(c) => value.push(c),
                        None => return error(line, "invalid \\u escape in string"),
                    }
                }
                _ => return error(line, "invalid escape in string"),
            },
            c => value.push(c),
        }
    }
    error(line, "string has no closing quote")
}

/// The tokens of one line, read from left to right.
struct Cursor {
    line: usize,
    tokens: std::iter::Peekable<std::vec::IntoIter<Token>>,
}

impl Cursor {
    fn unexpected<T>(&self, found: Option<Token>, wanted: &str) -> Result<T> {
        match found {
            Some(token) => error(self.line, format!("expected {wanted}, found {token}")),
            None => error(
                self.line,
                format!("expected {wanted} at the end of the line"),
            ),
        }
    }

    fn at(&mut self, token: &Token) -> bool {
        self.tokens.peek() == Some(token)
    }

    /// Consumes the next token if it is `token`.
    fn eat(&mut self, token: &Token) -> bool {
        self.tokens.next_if_eq(token).is_some()
    }

    fn symbol(&mut self, symbol: char) -> Result<()> {
        match self.tokens.next() {
            Some(Token::Symbol(found)) if found == symbol => Ok(()),
            found => self.unexpected(found, &format!("'{symbol}'")),
        }
    }

    fn register(&mut self) -> Result<String> {
        match self.tokens.next() {
            Some(Token::Register(name)) => Ok(name),
            found => self.unexpected(found, "a register"),
        }
    }

    fn global(&mut self) -> Result<String> {
        match self.tokens.next() {
            Some(Token::Global(name)) => Ok(name),
            found => self.unexpected(found, "a name starting with '@'"),
        }
    }

    fn index(&mut self) -> Result<u32> {
        match self.tokens.next() {
            Some(Token::Number(number)) => match number.to_string().parse() {
                Ok(index) => Ok(index),
                Err(_) => error(self.line, format!("'{number}' is not a valid index")),
            },
            found => self.unexpected(found, "a whole number"),
        }
    }

    fn word(&mut self, wanted: &str) -> Result<String> {
        match self.tokens.next() {
            Some(Token::Word(word)) => Ok(word),
            found => self.unexpected(found, wanted),
        }
    }

    fn ty(&mut self) -> Result<Type> {
        self.nested_type(0)
    }

    fn nested_type(&mut self, depth: usize) -> Result<Type> {
        if depth > MAX_TYPE_DEPTH {
            return error(self.line, "the type is nested too deeply");
        }
        let inner = |cursor: &mut Cursor| match cursor.nested_type(depth + 1)? {
            Type::Nothing => error(cursor.line, "Nothing is only valid as a return type"),
            ty @ (Type::Cell(_) | Type::Active(_) | Type::Shared(_)) => {
                error(cursor.line, format!("{ty} can't be part of another type"))
            }
            ty => Ok(Arc::new(ty)),
        };
        let mut ty = match self.tokens.next() {
            Some(Token::Word(word)) => match word.as_str() {
                "Number" => Type::Number,
                "String" => Type::String,
                "Boolean" => Type::Boolean,
                "Date" => Type::Date,
                "Instant" => Type::Instant,
                "Duration" => Type::Duration,
                "Any" => Type::Any,
                "Router" => Type::Router,
                "Client" => Type::Client,
                "Limiter" => Type::Limiter,
                "Tools" => Type::Tools,
                "Pass" => Type::Pass,
                "Nothing" => Type::Nothing,
                "fn" => {
                    let parameters = self.list(['(', ')'], |cursor| inner(cursor))?;
                    if !self.eat(&Token::Arrow) {
                        let found = self.tokens.next();
                        return self.unexpected(found, "'->'");
                    }
                    let result = match self.nested_type(depth + 1)? {
                        ty if ty.is_value() || ty == Type::Nothing => ty,
                        ty => return error(self.line, format!("a function can't return {ty}")),
                    };
                    let parameters = parameters.iter().map(|ty| (**ty).clone()).collect();
                    Type::Function(parameters, Arc::new(result))
                }
                "Cell" | "Active" | "Shared" if self.eat(&Token::Symbol('<')) => {
                    let value = inner(self)?;
                    self.symbol('>')?;
                    match word.as_str() {
                        "Cell" => Type::Cell(value),
                        "Shared" => Type::Shared(value),
                        _ => Type::Active(value),
                    }
                }
                "Task" if self.eat(&Token::Symbol('<')) => {
                    let result = if self.eat(&Token::Word("Nothing".to_string())) {
                        Arc::new(Type::Nothing)
                    } else {
                        inner(self)?
                    };
                    self.symbol('>')?;
                    Type::Task(result)
                }
                "map" => {
                    self.symbol('[')?;
                    let key = inner(self)?;
                    self.symbol(']')?;
                    Type::Map(key, inner(self)?)
                }
                _ => Type::Named(word.into()),
            },
            Some(Token::Symbol('[')) => {
                let item = inner(self)?;
                self.symbol(']')?;
                Type::Array(item)
            }
            Some(Token::Symbol('(')) => {
                let ty = inner(self)?;
                self.symbol(')')?;
                (*ty).clone()
            }
            found => return self.unexpected(found, "a type"),
        };
        while self.eat(&Token::Symbol('?')) {
            ty = match ty {
                Type::Nothing => return error(self.line, "Nothing is only valid as a return type"),
                Type::Any | Type::Nullable(_) => ty,
                Type::Cell(_) | Type::Active(_) | Type::Shared(_) => {
                    return error(self.line, format!("{ty} can't be nullable"));
                }
                ty => Type::Nullable(Arc::new(ty)),
            };
        }
        Ok(ty)
    }

    /// `name: Type`, after its name.
    fn typed(&mut self, name: String) -> Result<Variable> {
        self.symbol(':')?;
        let line = self.line;
        match self.ty()? {
            Type::Nothing => error(line, "Nothing is only valid as a return type"),
            ty => Ok(Variable { line, name, ty }),
        }
    }

    /// `%name: Type`
    fn typed_register(&mut self) -> Result<Variable> {
        let name = self.register()?;
        let (root, fields) = split_register(&name);
        if root.is_empty() || !fields.is_empty() {
            return error(self.line, format!("invalid register name %{name}"));
        }
        self.typed(name)
    }

    /// Comma-separated items between two symbols.
    fn list<T>(
        &mut self,
        [open, close]: [char; 2],
        mut item: impl FnMut(&mut Cursor) -> Result<T>,
    ) -> Result<Vec<T>> {
        self.symbol(open)?;
        let mut items = Vec::new();
        if !self.at(&Token::Symbol(close)) {
            items.push(item(self)?);
            while self.eat(&Token::Symbol(',')) {
                items.push(item(self)?);
            }
        }
        self.symbol(close)?;
        Ok(items)
    }

    fn path(&mut self) -> Result<Operand> {
        let register = self.register()?;
        let (root, fields) = split_register(&register);
        let mut steps = Vec::new();
        let line = self.line;
        let add_fields = |steps: &mut Vec<Step>, fields: &str| {
            for field in fields.split('.').skip(1) {
                if field.is_empty() {
                    return error(line, "expected a field name after '.'");
                }
                steps.push(Step::Field(field.to_string()));
            }
            Ok(())
        };
        add_fields(&mut steps, fields)?;
        loop {
            if self.eat(&Token::Symbol('[')) {
                steps.push(Step::Item(self.register()?));
                self.symbol(']')?;
            } else if let Some(Token::Word(fields)) = self
                .tokens
                .next_if(|t| matches!(t, Token::Word(word) if word.starts_with('.')))
            {
                add_fields(&mut steps, &fields)?;
            } else {
                break;
            }
        }
        if steps.is_empty() {
            return error(line, format!("expected a field or an index after %{root}"));
        }
        Ok(Operand::Path {
            root: root.to_string(),
            steps,
        })
    }

    /// The operand at a position. A few instructions have their own forms.
    fn operand_of(&mut self, instruction: &str, position: usize) -> Result<Operand> {
        match (instruction, position) {
            ("get", 1) | ("set", 0) => self.path(),
            ("is" | "check", 2) => match self.ty()? {
                Type::Nothing => error(self.line, "Nothing is only valid as a return type"),
                ty => Ok(Operand::Type(ty)),
            },
            ("array", 1) => Ok(Operand::Registers(self.list(['[', ']'], Cursor::register)?)),
            ("react", 1) => Ok(Operand::Reaction {
                function: self.register()?,
                sources: self.list(['[', ']'], Cursor::register)?,
            }),
            ("stream", 2) => Ok(Operand::Stages(self.list(['[', ']'], |cursor| {
                let is_safe = cursor.eat(&Token::Word("safe".to_string()));
                Ok((cursor.register()?, is_safe))
            })?)),
            ("map", 1) => Ok(Operand::Pairs(self.list(['{', '}'], |cursor| {
                let key = cursor.register()?;
                cursor.symbol(':')?;
                Ok((key, cursor.register()?))
            })?)),
            ("closure", 1) => Ok(Operand::Closure {
                function: self.global()?,
                captures: self.list(['[', ']'], |cursor| {
                    let is_self = cursor.eat(&Token::Word("self".to_string()));
                    Ok(if is_self {
                        None
                    } else {
                        Some(cursor.register()?)
                    })
                })?,
            }),
            ("struct", 1) => Ok(Operand::Fields {
                ty: self.word("a struct")?,
                values: self.list(['{', '}'], |cursor| {
                    let name = cursor.word("a field name")?;
                    cursor.symbol(':')?;
                    Ok((name, cursor.register()?))
                })?,
            }),
            _ => self.operand(),
        }
    }

    fn operand(&mut self) -> Result<Operand> {
        let target = match self.tokens.next() {
            Some(Token::Register(target)) if self.at(&Token::Symbol('(')) => {
                let arguments = self.list(['(', ')'], Cursor::register)?;
                return Ok(Operand::CallValue { target, arguments });
            }
            Some(Token::Register(name)) => return Ok(Operand::Register(name)),
            Some(Token::Number(number)) => return Ok(Operand::Literal(Value::Number(number))),
            Some(Token::Text(text)) => return Ok(Operand::Literal(Value::String(text))),
            Some(Token::Global(name)) if !self.at(&Token::Symbol('(')) => {
                return Ok(Operand::Global(name));
            }
            Some(Token::Global(name)) => format!("@{name}"),
            Some(Token::Word(word)) if word == "date" => return self.date(),
            Some(Token::Word(word)) if !self.at(&Token::Symbol('(')) => {
                return Ok(match word.as_str() {
                    "true" => Operand::Literal(Value::Boolean(true)),
                    "false" => Operand::Literal(Value::Boolean(false)),
                    "nil" => Operand::Literal(Value::Nil),
                    "_" => Operand::Discard,
                    _ => Operand::Name(word),
                });
            }
            Some(Token::Word(word)) => word,
            found => return self.unexpected(found, "an operand"),
        };
        let arguments = self.list(['(', ')'], Cursor::register)?;
        Ok(Operand::Call { target, arguments })
    }

    /// The text of `date"2026-12-28"`.
    fn date(&mut self) -> Result<Operand> {
        match self.tokens.next() {
            Some(Token::Text(text)) => match Date::parse(&text) {
                Some(date) => Ok(Operand::Literal(Value::Date(date))),
                None => error(self.line, format!("invalid date '{text}'")),
            },
            found => self.unexpected(found, "a date in quotes"),
        }
    }

    fn end(&mut self) -> Result<()> {
        match self.tokens.next() {
            None => Ok(()),
            found => self.unexpected(found, "the end of the line"),
        }
    }
}

pub fn parse(text: &str) -> Result<Module> {
    let mut module = Module::default();
    let mut function: Option<Function> = None;
    let mut has_version = false;
    let mut last_line = 1;
    for (index, text) in text.lines().enumerate() {
        let line = index + 1;
        last_line = line;
        let mut cursor = Cursor {
            line,
            tokens: tokenize(line, text)?.into_iter().peekable(),
        };
        let Some(first) = cursor.tokens.next() else {
            continue;
        };
        let Token::Word(word) = first else {
            return cursor.unexpected(Some(first), "a directive or an instruction");
        };
        if !has_version {
            if word != ".il" {
                return error(line, "the file must start with '.il'");
            }
            let version = cursor.index()?;
            if version != IL_VERSION {
                return error(
                    line,
                    format!(
                        "IL version {version} is not supported; this runtime reads version {IL_VERSION}"
                    ),
                );
            }
            has_version = true;
        } else if let Some(current) = &mut function {
            if word == ".end" {
                current.end = line;
                module.functions.extend(function.take());
            } else {
                read_function_line(current, word, &mut cursor)?;
            }
        } else {
            function = read_directive(&mut module, &word, &mut cursor)?;
        }
        cursor.end()?;
    }
    if !has_version {
        return error(last_line, "the file must start with '.il'");
    }
    if let Some(function) = function {
        return error(function.line, format!("@{} has no '.end'", function.name));
    }
    Ok(module)
}

/// The type of a built-in.
pub struct Signature {
    pub parameters: Vec<Type>,
    pub result: Type,
    /// What a system call needs. Others need nothing.
    pub effects: Vec<String>,
}

/// Reads the list of built-ins: `name(A, B) -> C` or
/// `name(A, B) -> C needs effect, effect` on each line.
pub fn parse_signatures(text: &str) -> Result<Vec<(String, Signature)>> {
    let mut signatures = Vec::new();
    for (index, text) in text.lines().enumerate() {
        let line = index + 1;
        let mut cursor = Cursor {
            line,
            tokens: tokenize(line, text)?.into_iter().peekable(),
        };
        if cursor.tokens.peek().is_none() {
            continue;
        }
        let name = cursor.word("a name")?;
        let parameters = cursor.list(['(', ')'], Cursor::ty)?;
        if !cursor.eat(&Token::Arrow) {
            let found = cursor.tokens.next();
            return cursor.unexpected(found, "'->'");
        }
        let result = cursor.ty()?;
        let mut effects = Vec::new();
        if cursor.eat(&Token::Word("needs".to_string())) {
            effects.push(cursor.word("an effect")?);
            while cursor.eat(&Token::Symbol(',')) {
                effects.push(cursor.word("an effect")?);
            }
        }
        cursor.end()?;
        let signature = Signature {
            parameters,
            result,
            effects,
        };
        signatures.push((name, signature));
    }
    Ok(signatures)
}

/// Reads a line outside any function. A `.func` line opens the one returned.
fn read_directive(
    module: &mut Module,
    word: &str,
    cursor: &mut Cursor,
) -> Result<Option<Function>> {
    let line = cursor.line;
    match word {
        ".file" => {
            if cursor.index()? as usize != module.files.len() {
                return error(line, "files must be numbered 0, 1, 2, ...");
            }
            match cursor.tokens.next() {
                Some(Token::Text(name)) => module.files.push(name.to_string()),
                found => return cursor.unexpected(found, "a file name"),
            }
        }
        ".needs" => loop {
            match cursor.tokens.next() {
                Some(Token::Word(effect)) => module.needs.push(effect),
                found => return cursor.unexpected(found, "an effect"),
            }
            if !cursor.eat(&Token::Symbol(',')) {
                break;
            }
        },
        ".entry" => {
            let name = cursor.global()?;
            if module.entry.replace((line, name)).is_some() {
                return error(line, "the entry function is already set");
            }
        }
        ".oracle" => {
            let name = cursor.global()?;
            if module.oracle.replace((line, name)).is_some() {
                return error(line, "the oracle is already set");
            }
        }
        ".refuse" => {
            let effect = cursor.word("an effect")?;
            let (file, at) = (cursor.index()? as usize, cursor.index()?);
            if file >= module.files.len() {
                return error(line, format!("unknown file {file}"));
            }
            module.refusals.push(Refusal {
                effect,
                file,
                line: at,
            });
        }
        ".option" => match cursor.tokens.next() {
            Some(Token::Text(name)) => module.options.push(name.to_string()),
            found => return cursor.unexpected(found, "the name of an option"),
        },
        ".type" => {
            let kind = cursor.word("'struct' or 'union'")?;
            let name = cursor.word("a type name")?;
            let definition = match kind.as_str() {
                "struct" => {
                    let (mut shown, mut has_hidden) = (0, false);
                    let fields = cursor.list(['{', '}'], |cursor| {
                        let mut name = cursor.word("a field name")?;
                        if name == "hidden" && !cursor.at(&Token::Symbol(':')) {
                            has_hidden = true;
                            name = cursor.word("a field name")?;
                        } else if has_hidden {
                            return error(line, "a hidden field must come after the others");
                        } else {
                            shown += 1;
                        }
                        if name.contains('.') {
                            return error(line, format!("invalid field name '{name}'"));
                        }
                        cursor.typed(name)
                    })?;
                    Definition::Struct(fields, shown)
                }
                "union" => {
                    cursor.symbol('=')?;
                    let mut variants = vec![cursor.word("a struct")?];
                    while cursor.eat(&Token::Symbol('|')) {
                        variants.push(cursor.word("a struct")?);
                    }
                    Definition::Union(variants)
                }
                _ => {
                    return error(
                        line,
                        format!("expected 'struct' or 'union', found '{kind}'"),
                    );
                }
            };
            module.types.push(TypeDeclaration {
                line,
                name,
                definition,
            });
        }
        ".global" => {
            let name = cursor.global()?;
            module.globals.push(cursor.typed(name)?);
        }
        ".func" => {
            let is_memo = cursor.eat(&Token::Word("memo".to_string()));
            let name = cursor.global()?;
            let captures = if cursor.at(&Token::Symbol('[')) {
                cursor.list(['[', ']'], Cursor::typed_register)?
            } else {
                Vec::new()
            };
            let parameters = cursor.list(['(', ')'], Cursor::typed_register)?;
            if !cursor.eat(&Token::Arrow) {
                let found = cursor.tokens.next();
                return cursor.unexpected(found, "'->'");
            }
            return Ok(Some(Function {
                line,
                name,
                is_memo,
                captures,
                parameters,
                result: cursor.ty()?,
                registers: Vec::new(),
                body: Vec::new(),
                end: line,
            }));
        }
        _ => return error(line, format!("unknown directive '{word}'")),
    }
    Ok(None)
}

fn read_function_line(function: &mut Function, word: String, cursor: &mut Cursor) -> Result<()> {
    let line = cursor.line;
    let item = if word == ".reg" {
        function.registers.push(cursor.typed_register()?);
        return Ok(());
    } else if word == ".loc" {
        Item::Location {
            file: cursor.index()? as usize,
            line: cursor.index()?,
        }
    } else if word.starts_with('.') {
        return error(line, format!("unknown directive '{word}' in a function"));
    } else if cursor.eat(&Token::Symbol(':')) {
        Item::Label(word)
    } else {
        let mut operands = Vec::new();
        if cursor.tokens.peek().is_some() {
            operands.push(cursor.operand_of(&word, 0)?);
            while cursor.eat(&Token::Symbol(',')) {
                operands.push(cursor.operand_of(&word, operands.len())?);
            }
        }
        Item::Instruction {
            name: word,
            operands,
        }
    };
    function.body.push(Line { line, item });
    Ok(())
}
