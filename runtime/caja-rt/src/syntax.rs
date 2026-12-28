//! Reads the text of a `.cajail` file. This stage knows the shape of a line
//! but not what it means; `verify` checks that.

use std::fmt;
use std::rc::Rc;

use crate::number::Number;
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

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Type {
    Number,
    String,
    Boolean,
    /// Any value; it carries its real type at runtime.
    Any,
    /// No value. Only valid as a return type.
    Nothing,
}

impl fmt::Display for Type {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        fmt::Debug::fmt(self, f)
    }
}

#[derive(Debug, Default)]
pub struct Module {
    pub files: Vec<String>,
    pub needs: Vec<String>,
    /// The entry function's name and the line that names it.
    pub entry: Option<(usize, String)>,
    pub globals: Vec<Variable>,
    pub functions: Vec<Function>,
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
}

#[derive(Clone, Debug, PartialEq)]
enum Token {
    /// A bare word, possibly dotted: `add`, `log.info`, `.func`.
    Word(String),
    Register(String),
    Global(String),
    Text(Rc<str>),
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
            ',' | ':' | '(' | ')' => {
                tokens.push(Token::Symbol(first));
                rest = &rest[1..];
            }
            _ => return error(line, format!("unexpected character {first:?}")),
        }
    }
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

    fn ty(&mut self) -> Result<Type> {
        match self.tokens.next() {
            Some(Token::Word(word)) => match word.as_str() {
                "Number" => Ok(Type::Number),
                "String" => Ok(Type::String),
                "Boolean" => Ok(Type::Boolean),
                "Any" => Ok(Type::Any),
                "Nothing" => Ok(Type::Nothing),
                _ => error(self.line, format!("unknown type '{word}'")),
            },
            found => self.unexpected(found, "a type"),
        }
    }

    /// `%name: Type` or `@name: Type`, after its name.
    fn typed(&mut self, name: String) -> Result<Variable> {
        self.symbol(':')?;
        let line = self.line;
        match self.ty()? {
            Type::Nothing => error(line, "Nothing is only valid as a return type"),
            ty => Ok(Variable { line, name, ty }),
        }
    }

    /// Comma-separated items up to a closing parenthesis.
    fn list<T>(&mut self, mut item: impl FnMut(&mut Cursor) -> Result<T>) -> Result<Vec<T>> {
        self.symbol('(')?;
        let mut items = Vec::new();
        if !self.at(&Token::Symbol(')')) {
            items.push(item(self)?);
            while self.eat(&Token::Symbol(',')) {
                items.push(item(self)?);
            }
        }
        self.symbol(')')?;
        Ok(items)
    }

    fn operand(&mut self) -> Result<Operand> {
        let target = match self.tokens.next() {
            Some(Token::Register(name)) => return Ok(Operand::Register(name)),
            Some(Token::Number(number)) => return Ok(Operand::Literal(Value::Number(number))),
            Some(Token::Text(text)) => return Ok(Operand::Literal(Value::String(text))),
            Some(Token::Global(name)) if !self.at(&Token::Symbol('(')) => {
                return Ok(Operand::Global(name));
            }
            Some(Token::Global(name)) => format!("@{name}"),
            Some(Token::Word(word)) if !self.at(&Token::Symbol('(')) => {
                return Ok(match word.as_str() {
                    "true" => Operand::Literal(Value::Boolean(true)),
                    "false" => Operand::Literal(Value::Boolean(false)),
                    "_" => Operand::Discard,
                    _ => Operand::Name(word),
                });
            }
            Some(Token::Word(word)) => word,
            found => return self.unexpected(found, "an operand"),
        };
        let arguments = self.list(Cursor::register)?;
        Ok(Operand::Call { target, arguments })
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
        ".global" => {
            let name = cursor.global()?;
            module.globals.push(cursor.typed(name)?);
        }
        ".func" => {
            let name = cursor.global()?;
            let parameters = cursor.list(|cursor| {
                let name = cursor.register()?;
                cursor.typed(name)
            })?;
            if !cursor.eat(&Token::Arrow) {
                let found = cursor.tokens.next();
                return cursor.unexpected(found, "'->'");
            }
            return Ok(Some(Function {
                line,
                name,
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
        let name = cursor.register()?;
        function.registers.push(cursor.typed(name)?);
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
            operands.push(cursor.operand()?);
            while cursor.eat(&Token::Symbol(',')) {
                operands.push(cursor.operand()?);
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
