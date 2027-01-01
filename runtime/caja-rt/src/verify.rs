//! Checks a module and turns it into a `Program`. Section 14 of
//! `docs/runtime/IL.md` lists the checks. A program that passes can trap, but
//! it can't make the interpreter panic.

use std::collections::HashMap;
use std::sync::Arc;

use crate::builtins;
use crate::fuse::fuse;
use crate::hash::{FastMap, FastSet};
use crate::program::{
    self, Arithmetic, Check, Comparison, Details, HttpTypes, Location, Op, Program, Register,
    Source, Step,
};
use crate::syntax::{self, Definition, IlError, Item, Module, Operand, Result, Type, error};
use crate::value::{StructType, Value};

/// Reads and checks an IL file.
pub fn load(text: &str) -> Result<Program> {
    verify(syntax::parse(text)?, false)
}

/// Like `load`, and keeps what a trace needs.
pub fn load_for_trace(text: &str) -> Result<Program> {
    verify(syntax::parse(text)?, true)
}

struct Signature {
    captures: Vec<Type>,
    parameters: Vec<Type>,
    result: Type,
}

impl Signature {
    /// The type of a closure of this function.
    fn ty(&self) -> Type {
        let parameters = self.parameters.iter().cloned().collect();
        Type::Function(parameters, Arc::new(self.result.clone()))
    }
}

struct StructInfo<'a> {
    ty: Arc<StructType>,
    fields: &'a [syntax::Variable],
}

const EFFECTS: [&str; 12] = [
    "log", "time", "rand", "fs.read", "fs.write", "http", "redis", "mcp", "shared", "options",
    "restart", "program",
];

/// Everything a function body can refer to.
struct Names<'a> {
    functions: FastMap<&'a str, (usize, Signature)>,
    globals: FastMap<&'a str, (usize, Type)>,
    structs: FastMap<&'a str, StructInfo<'a>>,
    unions: FastMap<&'a str, &'a [String]>,
    builtins: HashMap<String, Vec<syntax::Signature>>,
    entry: usize,
    /// The positions of the memo functions.
    memo: FastSet<usize>,
    needs: FastSet<&'a str>,
    files: usize,
    /// Whether to keep what a trace needs.
    is_traced: bool,
}

impl<'a> Names<'a> {
    /// Finds the function that answers questions. It takes the question as
    /// JSON, and `ask.rs` reads its result.
    fn oracle(&self, line: usize, name: &str, types: &[syntax::TypeDeclaration]) -> Result<usize> {
        let Some((index, signature)) = self.functions.get(name) else {
            return error(line, format!("unknown function @{name}"));
        };
        let has_fields = |result: &str| {
            let declared = types.iter().find(|declared| declared.name == result);
            let Some(Definition::Struct(fields, _)) = declared.map(|d| &d.definition) else {
                return false;
            };
            let wanted = [
                ("code", Type::Number),
                ("text", Type::String),
                ("data", Type::String),
                ("notes", Type::Nullable(Arc::new(Type::String))),
            ];
            let fields = fields
                .iter()
                .map(|field| (field.name.as_ref(), field.ty.clone()));
            fields.eq(wanted)
        };
        let is_right = matches!(signature.parameters.as_slice(), [Type::String])
            && signature.captures.is_empty()
            && matches!(&signature.result, Type::Named(result) if has_fields(result));
        if !is_right {
            let wanted =
                "(String) -> a struct { code: Number, text: String, data: String, notes: String? }";
            return error(line, format!("the oracle @{name} has to be {wanted}"));
        }
        Ok(*index)
    }

    fn add_types(&mut self, module: &'a Module) -> Result<()> {
        for declaration in &module.types {
            let name = declaration.name.as_str();
            if self.structs.contains_key(name) || self.unions.contains_key(name) {
                return error(declaration.line, format!("{name} is declared twice"));
            }
            match &declaration.definition {
                Definition::Union(variants) => {
                    self.unions.insert(name, variants);
                }
                Definition::Struct(fields, shown) => {
                    let mut seen = FastSet::default();
                    if let Some(field) = fields.iter().find(|f| !seen.insert(&f.name)) {
                        let message = format!("field '{}' is declared twice", field.name);
                        return error(declaration.line, message);
                    }
                    let ty = Arc::new(StructType {
                        index: self.structs.len(),
                        name: name.rsplit('.').next().unwrap_or(name).to_string(),
                        fields: fields[..*shown].iter().map(|f| f.name.clone()).collect(),
                        is_json: name == "reflection.JSON" && fields.len() == 1,
                    });
                    self.structs.insert(name, StructInfo { ty, fields });
                }
            }
        }
        for declaration in &module.types {
            match &declaration.definition {
                Definition::Struct(fields, _) => {
                    self.all_known(fields)?;
                    only_values(fields)?;
                }
                Definition::Union(variants) => {
                    let unknown = |v: &&String| !self.structs.contains_key(v.as_str());
                    if let Some(variant) = variants.iter().find(unknown) {
                        return error(declaration.line, format!("unknown struct '{variant}'"));
                    }
                }
            }
        }
        Ok(())
    }

    /// Finds a struct that the runtime makes or reads itself. It must be what it
    /// expects.
    fn find_struct(&self, name: &str, wanted: &[(&str, Type)]) -> Result<Option<Arc<StructType>>> {
        let Some(info) = self.structs.get(name) else {
            return Ok(None);
        };
        let given = info.fields.iter().map(|f| (f.name.as_str(), &f.ty));
        if !given.eq(wanted.iter().map(|(name, ty)| (*name, ty))) {
            return error(1, format!("{name} doesn't have the fields it should"));
        }
        Ok(Some(info.ty.clone()))
    }

    /// Whether the program can use standard output for agents. Also checks the
    /// tools for them, which the runtime reads.
    fn offers_tools(&self) -> Result<bool> {
        let is_needed = self.needs.contains("mcp");
        let maybe_text = Type::Nullable(Arc::new(Type::String));
        let answer = self.find_struct(
            "mcp.Answer",
            &[
                ("text", Type::String),
                ("data", maybe_text),
                ("isError", Type::Boolean),
            ],
        )?;
        let call = Type::Function(
            [Type::String].into(),
            Arc::new(Type::Named("mcp.Answer".into())),
        );
        let tool = self.find_struct(
            "mcp.Tool",
            &[
                ("name", Type::String),
                ("description", Type::String),
                ("schema", Type::String),
                ("isReadOnly", Type::Boolean),
                ("call", call),
            ],
        )?;
        if is_needed && (answer.is_none() || tool.is_none()) {
            let message = "'.needs mcp' needs the types mcp.Tool and mcp.Answer";
            return error(1, message);
        }
        Ok(is_needed)
    }

    /// The structs that the runtime makes and reads itself. They must be what it
    /// expects.
    fn http_types(&self) -> Result<Option<HttpTypes>> {
        let texts = || Type::Map(Arc::new(Type::String), Arc::new(Type::String));
        let lists = || {
            let list = Type::Array(Arc::new(Type::String));
            Type::Map(Arc::new(Type::String), Arc::new(list))
        };
        let request = self.find_struct(
            "http.Request",
            &[
                ("method", Type::String),
                ("path", Type::String),
                ("pathParams", texts()),
                ("query", texts()),
                ("queryAll", lists()),
                ("headers", texts()),
                ("headersAll", lists()),
                ("body", Type::String),
                ("ip", Type::String),
            ],
        )?;
        let response = self.find_struct(
            "http.Response",
            &[
                ("status", Type::Number),
                ("headers", texts()),
                ("body", Type::String),
            ],
        )?;
        match (request, response) {
            (Some(request), Some(response)) => Ok(Some(HttpTypes { request, response })),
            _ if self.needs.contains("http") => error(
                1,
                "'.needs http' needs the types http.Request and http.Response",
            ),
            _ => Ok(None),
        }
    }

    fn all_known(&self, variables: &[syntax::Variable]) -> Result<()> {
        variables.iter().try_for_each(|v| self.known(&v.ty, v.line))
    }

    /// Checks that every name in a type is declared.
    fn known(&self, ty: &Type, line: usize) -> Result<()> {
        match ty {
            Type::Named(name) => {
                if self.structs.contains_key(&**name) || self.unions.contains_key(&**name) {
                    Ok(())
                } else {
                    error(line, format!("unknown type '{name}'"))
                }
            }
            Type::Array(inner)
            | Type::Nullable(inner)
            | Type::Cell(inner)
            | Type::Active(inner)
            | Type::Shared(inner)
            | Type::Task(inner) => self.known(inner, line),
            Type::Function(parameters, result) => {
                parameters.iter().try_for_each(|ty| self.known(ty, line))?;
                self.known(result, line)
            }
            Type::Map(key, value) => match **key {
                Type::String | Type::Number | Type::Any => self.known(value, line),
                _ => error(line, format!("{key} can't be a map key")),
            },
            _ => Ok(()),
        }
    }

    /// Every value of type `given` is also one of type `wanted`. A write
    /// copies what it shares, so an array of cats can stand in for an array of
    /// animals.
    fn assignable(&self, given: &Type, wanted: &Type) -> bool {
        given == wanted
            || match (given, wanted) {
                (given, Type::Any) => given.is_value(),
                (Type::Nothing | Type::Cell(_) | Type::Active(_) | Type::Shared(_), _) => false,
                (Type::Nullable(given), Type::Nullable(wanted)) => self.assignable(given, wanted),
                (_, Type::Nullable(wanted)) => self.assignable(given, wanted),
                (Type::Array(given), Type::Array(wanted)) => self.assignable(given, wanted),
                (Type::Map(given_key, given), Type::Map(wanted_key, wanted)) => {
                    self.assignable(given_key, wanted_key) && self.assignable(given, wanted)
                }
                // It must take every argument the other type promises to take.
                // A result nobody expects is dropped.
                (Type::Function(given, result), Type::Function(wanted, wanted_result)) => {
                    given.len() == wanted.len()
                        && (wanted.iter().zip(&**given)).all(|(w, g)| self.assignable(w, g))
                        && (**wanted_result == Type::Nothing
                            || self.assignable(result, wanted_result))
                }
                (Type::Task(given), Type::Task(wanted)) => self.accepts_result(given, wanted),
                (Type::Named(given), Type::Named(wanted)) => self
                    .unions
                    .get(&**wanted)
                    .is_some_and(|variants| variants.iter().any(|v| **v == **given)),
                _ => false,
            }
    }

    /// Whether a task with this result can stand in for one with another.
    fn accepts_result(&self, given: &Type, wanted: &Type) -> bool {
        *wanted == Type::Nothing || self.assignable(given, wanted)
    }

    /// What to look at to tell whether a `given` is a `wanted`. `None` if it
    /// never is.
    fn check(&self, given: &Type, wanted: &Type) -> Option<Check> {
        let inner = |given, wanted| self.check(given, wanted).map(Box::new);
        if self.assignable(given, wanted) {
            return Some(Check::Always);
        }
        Some(match (given, wanted) {
            (Type::Nullable(given), Type::Nullable(wanted)) => Check::OrNil(inner(given, wanted)?),
            (_, Type::Nullable(wanted)) => Check::OrNil(inner(given, wanted)?),
            (Type::Nullable(given), _) => Check::NotNil(inner(given, wanted)?),
            (Type::Any, Type::Number) => Check::Number,
            (Type::Any, Type::String) => Check::String,
            (Type::Any, Type::Boolean) => Check::Boolean,
            (Type::Any, Type::Date) => Check::Date,
            (Type::Any, Type::Instant) => Check::Instant,
            (Type::Any, Type::Duration) => Check::Duration,
            (Type::Any, Type::Router) => Check::Router,
            (Type::Any, Type::Client) => Check::Client,
            (Type::Any, Type::Limiter) => Check::Limiter,
            (Type::Any, Type::Tools) => Check::Tools,
            (Type::Any, Type::Pass) => Check::Pass,
            (Type::Any, Type::Array(item)) => Check::Array(inner(&Type::Any, item)?),
            (Type::Any, Type::Map(key, value)) => {
                Check::Map(inner(&Type::Any, key)?, inner(&Type::Any, value)?)
            }
            (Type::Array(given), Type::Array(wanted)) => Check::Array(inner(given, wanted)?),
            (Type::Map(given_key, given), Type::Map(wanted_key, wanted)) => {
                Check::Map(inner(given_key, wanted_key)?, inner(given, wanted)?)
            }
            (Type::Any, Type::Named(wanted)) => Check::Struct(self.members(wanted).into()),
            (Type::Named(given), Type::Named(wanted)) => {
                let possible = self.members(given);
                let shared: Box<[_]> = self
                    .members(wanted)
                    .into_iter()
                    .filter(|ty| possible.iter().any(|p| p.is(ty)))
                    .collect();
                if shared.is_empty() {
                    return None;
                }
                Check::Struct(shared)
            }
            (Type::Any | Type::Function(..), Type::Function(..)) => {
                let mut accepted = vec![false; self.functions.len()];
                for (index, signature) in self.functions.values() {
                    accepted[*index] = self.assignable(&signature.ty(), wanted);
                }
                if *given != Type::Any && !accepted.contains(&true) {
                    return None;
                }
                Check::Function(accepted.into())
            }
            (Type::Any | Type::Task(_), Type::Task(wanted)) => {
                let mut spawned = vec![false; self.functions.len()];
                let mut streamed = spawned.clone();
                for (index, signature) in self.functions.values() {
                    let result = &signature.result;
                    spawned[*index] = self.accepts_result(result, wanted);
                    streamed[*index] = result.is_value()
                        && self.accepts_result(&Type::Array(Arc::new(result.clone())), wanted);
                }
                if *given != Type::Any && !spawned.contains(&true) && !streamed.contains(&true) {
                    return None;
                }
                Check::Task {
                    spawned: spawned.into(),
                    streamed: streamed.into(),
                }
            }
            _ => return None,
        })
    }

    /// The result of a built-in for arguments of these types. `None` if it
    /// doesn't take them.
    fn fit(&self, signature: &syntax::Signature, given: &[&Type]) -> Option<Type> {
        let mut variables = FastMap::default();
        let fits = signature.parameters.len() == given.len()
            && (signature.parameters.iter().zip(given))
                .all(|(wanted, given)| self.bind(wanted, given, &mut variables));
        fits.then(|| substitute(&signature.result, &variables))?
    }

    /// Whether a value of type `given` can be a `wanted`, which may contain
    /// type variables. The first type a variable stands for decides it.
    fn bind(&self, wanted: &Type, given: &Type, variables: &mut FastMap<Arc<str>, Type>) -> bool {
        if let Some(wanted) = substitute(wanted, variables) {
            return self.assignable(given, &wanted);
        }
        match (wanted, given) {
            (Type::Named(name), given) if given.is_value() => {
                variables.insert(name.clone(), given.clone());
                true
            }
            (Type::Array(wanted), Type::Array(given)) => self.bind(wanted, given, variables),
            (Type::Shared(wanted), Type::Shared(given)) => {
                self.bind(wanted, given, variables)
                    && substitute(wanted, variables).as_ref() == Some(given)
            }
            (Type::Map(wanted_key, wanted), Type::Map(given_key, given)) => {
                self.bind(wanted_key, given_key, variables) && self.bind(wanted, given, variables)
            }
            _ => false,
        }
    }

    /// The structs a named type stands for.
    fn members(&self, name: &str) -> Vec<Arc<StructType>> {
        match self.unions.get(name) {
            Some(variants) => variants
                .iter()
                .map(|variant| self.structs[variant.as_str()].ty.clone())
                .collect(),
            None => vec![self.structs[name].ty.clone()],
        }
    }
}

/// Puts types in the place of the type variables of a built-in. `None` if it
/// has one that isn't known yet. A name in its type is a variable, except for a
/// struct, whose name has a dot.
fn substitute(ty: &Type, variables: &FastMap<Arc<str>, Type>) -> Option<Type> {
    let inner = |ty| substitute(ty, variables).map(Arc::new);
    Some(match ty {
        Type::Named(name) if !name.contains('.') => variables.get(name)?.clone(),
        Type::Array(item) => Type::Array(inner(item)?),
        Type::Shared(value) => Type::Shared(inner(value)?),
        Type::Map(key, value) => Type::Map(inner(key)?, inner(value)?),
        ty => ty.clone(),
    })
}

/// Checks that none of these is a variable that others share.
fn only_values(variables: &[syntax::Variable]) -> Result<()> {
    match variables.iter().find(|v| !v.ty.is_value()) {
        Some(v) => error(v.line, format!("'{}' can't be of type {}", v.name, v.ty)),
        None => Ok(()),
    }
}

fn verify(module: Module, is_traced: bool) -> Result<Program> {
    for effect in &module.needs {
        if !EFFECTS.contains(&effect.as_str()) {
            return error(1, format!("unknown effect '{effect}'"));
        }
    }
    let mut names = Names {
        functions: FastMap::default(),
        globals: FastMap::default(),
        structs: FastMap::default(),
        unions: FastMap::default(),
        builtins: builtins::signatures(),
        entry: 0,
        memo: (module.functions.iter().enumerate())
            .filter_map(|(index, function)| function.is_memo.then_some(index))
            .collect(),
        needs: module.needs.iter().map(String::as_str).collect(),
        files: module.files.len(),
        is_traced,
    };
    names.add_types(&module)?;
    let http = names.http_types()?;
    let offers_tools = names.offers_tools()?;
    names.all_known(&module.globals)?;
    for (index, global) in module.globals.iter().enumerate() {
        let entry = (index, global.ty.clone());
        if names.globals.insert(&global.name, entry).is_some() {
            return error(global.line, format!("@{} is declared twice", global.name));
        }
    }
    for (index, function) in module.functions.iter().enumerate() {
        names.all_known(&function.captures)?;
        names.all_known(&function.parameters)?;
        only_values(&function.parameters)?;
        names.all_known(&function.registers)?;
        names.known(&function.result, function.line)?;
        if !function.result.is_value() && function.result != Type::Nothing {
            let message = format!("a function can't return {}", function.result);
            return error(function.line, message);
        }
        if function.is_memo && function.result == Type::Nothing {
            return error(function.line, "a memo function must return a value");
        }
        let signature = Signature {
            captures: function.captures.iter().map(|c| c.ty.clone()).collect(),
            parameters: function.parameters.iter().map(|p| p.ty.clone()).collect(),
            result: function.result.clone(),
        };
        let taken = names.globals.contains_key(function.name.as_str());
        if names
            .functions
            .insert(&function.name, (index, signature))
            .is_some()
            || taken
        {
            return error(
                function.line,
                format!("@{} is declared twice", function.name),
            );
        }
    }
    let Some((line, entry)) = &module.entry else {
        return error(1, "the file has no '.entry'");
    };
    names.entry = match names.functions.get(entry.as_str()) {
        Some((index, signature))
            if signature.parameters.is_empty() && signature.captures.is_empty() =>
        {
            *index
        }
        Some(_) => {
            let message = format!("the entry @{entry} can't have parameters or captures");
            return error(*line, message);
        }
        None => return error(*line, format!("unknown function @{entry}")),
    };
    let oracle = match &module.oracle {
        Some((line, name)) => Some(names.oracle(*line, name, &module.types)?),
        None => None,
    };
    let functions = module
        .functions
        .iter()
        .enumerate()
        .map(|(index, function)| Body::new(&names, function, index)?.lower(function))
        .collect::<Result<_>>()?;
    let structs = module.types.iter();
    let structs = structs.filter_map(|t| Some(names.structs.get(t.name.as_str())?.ty.clone()));
    Ok(Program {
        entry: names.entry,
        oracle,
        structs: structs.collect(),
        refusals: module.refusals,
        options: module.options,
        functions,
        globals: module.globals.iter().map(|g| g.name.clone()).collect(),
        files: module.files,
        http,
        offers_tools,
    })
}

/// A call of a built-in.
struct Builtin<'a> {
    arguments: Box<[Source]>,
    result: Type,
    effects: &'a [String],
}

/// Checks one function.
struct Body<'a> {
    names: &'a Names<'a>,
    registers: FastMap<&'a str, (Register, Type)>,
    /// The code position each label stands for.
    labels: FastMap<&'a str, usize>,
    /// The registers that have a value from the start.
    given: usize,
    /// Those of them that are captures, by name.
    captures: Vec<&'a str>,
    /// This function's position.
    index: usize,
    result: Type,
    line: usize,
}

impl<'a> Body<'a> {
    fn new(names: &'a Names<'a>, function: &'a syntax::Function, index: usize) -> Result<Body<'a>> {
        let mut registers = FastMap::default();
        for variable in variables(function) {
            let entry = (registers.len() as Register, variable.ty.clone());
            if registers.insert(variable.name.as_str(), entry).is_some() {
                return error(
                    variable.line,
                    format!("%{} is declared twice", variable.name),
                );
            }
        }
        let mut labels = FastMap::default();
        let mut position = 0;
        for line in &function.body {
            match &line.item {
                Item::Label(name) => {
                    if labels.insert(name.as_str(), position).is_some() {
                        return error(line.line, format!("label '{name}' is declared twice"));
                    }
                }
                Item::Instruction { .. } => position += 1,
                Item::Location { .. } => {}
            }
        }
        Ok(Body {
            names,
            registers,
            labels,
            given: function.parameters.len() + function.captures.len(),
            captures: function.captures.iter().map(|c| c.name.as_str()).collect(),
            index,
            result: function.result.clone(),
            line: function.line,
        })
    }

    fn lower(mut self, function: &syntax::Function) -> Result<program::Function> {
        let mut code = Vec::new();
        let mut lines = Vec::new();
        let mut locations = Vec::new();
        for line in &function.body {
            self.line = line.line;
            match &line.item {
                Item::Label(_) => {}
                Item::Location { file, line } => {
                    if *file >= self.names.files {
                        return self.fail(format!("file {file} is not declared"));
                    }
                    locations.push(Location {
                        start: code.len(),
                        file: *file,
                        line: *line,
                    });
                }
                Item::Instruction { name, operands } => {
                    code.push(self.instruction(name, operands)?);
                    lines.push(line.line);
                }
            }
        }
        // Labels after the last instruction would also point past the end.
        let falls_off = !code.last().is_some_and(is_terminator);
        if falls_off || self.labels.values().any(|&target| target == code.len()) {
            return error(
                function.end,
                format!("@{} can run past its end", function.name),
            );
        }
        self.check_assigned(function, &mut code, &lines)?;
        self.mark_last_reads(&mut code);
        let details = if self.names.is_traced {
            details(function, &mut code)
        } else {
            Details::default()
        };
        let mut function = program::Function {
            name: function.name.as_str().into(),
            is_memo: function.is_memo,
            register_count: self.registers.len(),
            parameters: function.parameters.len(),
            details,
            code,
            locations,
        };
        if !self.names.is_traced {
            fuse(&mut function, self.given);
        }
        Ok(function)
    }

    fn fail<T>(&self, message: impl Into<String>) -> Result<T> {
        error(self.line, message)
    }

    fn register(&self, operand: &Operand) -> Result<(Register, &Type)> {
        match operand {
            Operand::Register(name) => self.named_register(name),
            _ => self.fail("expected a register"),
        }
    }

    fn named_register(&self, name: &str) -> Result<(Register, &Type)> {
        match self.registers.get(name) {
            Some((register, ty)) => Ok((*register, ty)),
            None => self.fail(format!("unknown register %{name}")),
        }
    }

    /// A register that holds a value usable where `wanted` is needed.
    fn read(&self, operand: &Operand, wanted: &Type) -> Result<Register> {
        let (register, ty) = self.register(operand)?;
        self.accept(ty, wanted)?;
        Ok(register)
    }

    /// A register that can take a value of type `given`.
    fn write(&self, operand: &Operand, given: &Type) -> Result<Register> {
        let (register, ty) = self.register(operand)?;
        self.accept(given, ty)?;
        Ok(register)
    }

    /// Like `read`, for a value that is stored or passed on.
    fn source(&self, operand: &Operand, wanted: &Type) -> Result<Source> {
        self.read(operand, wanted).map(source)
    }

    fn named_source(&self, name: &str, wanted: &Type) -> Result<Source> {
        let (register, ty) = self.named_register(name)?;
        self.accept(ty, wanted)?;
        Ok(source(register))
    }

    fn accept(&self, given: &Type, wanted: &Type) -> Result<()> {
        if self.names.assignable(given, wanted) {
            Ok(())
        } else {
            self.fail(format!("expected {wanted}, found {given}"))
        }
    }

    fn global(&self, operand: &Operand) -> Result<(usize, &Type)> {
        let Operand::Global(name) = operand else {
            return self.fail("expected a global");
        };
        match self.names.globals.get(name.as_str()) {
            Some((index, ty)) => Ok((*index, ty)),
            None => self.fail(format!("unknown global @{name}")),
        }
    }

    fn label(&self, operand: &Operand) -> Result<usize> {
        let Operand::Name(name) = operand else {
            return self.fail("expected a label");
        };
        match self.labels.get(name.as_str()) {
            Some(&position) => Ok(position),
            None => self.fail(format!("unknown label '{name}'")),
        }
    }

    fn arguments(&self, names: &[String], wanted: &[Type]) -> Result<Box<[Source]>> {
        if names.len() != wanted.len() {
            return self.fail(format!(
                "expected {} arguments, found {}",
                wanted.len(),
                names.len()
            ));
        }
        names
            .iter()
            .zip(wanted)
            .map(|(name, wanted)| self.named_source(name, wanted))
            .collect()
    }

    fn function_call(&self, target: &Operand) -> Result<(usize, Box<[Source]>, &Type)> {
        let Operand::Call { target, arguments } = target else {
            return self.fail("expected a call");
        };
        let found = target
            .strip_prefix('@')
            .and_then(|name| self.names.functions.get(name));
        let Some((index, signature)) = found else {
            return self.fail(format!("unknown function {target}"));
        };
        if *index == self.names.entry {
            return self.fail("the entry function can't be called");
        }
        let mut arguments = self.arguments(arguments, &signature.parameters)?.into_vec();
        if !signature.captures.is_empty() {
            // Only the function itself has the values it needs: its own.
            if *index != self.index {
                return self.fail(format!("{target} has captures, so it needs a closure"));
            }
            for (name, ty) in self.captures.iter().zip(&signature.captures) {
                arguments.push(self.named_source(name, ty)?);
            }
        }
        Ok((*index, arguments.into(), &signature.result))
    }

    fn closure(&self, d: &Operand, name: &str, captures: &[Option<String>]) -> Result<Op> {
        let Some((index, signature)) = self.names.functions.get(name) else {
            return self.fail(format!("unknown function @{name}"));
        };
        if *index == self.names.entry {
            return self.fail("the entry function can't be called");
        }
        if captures.len() != signature.captures.len() {
            return self.fail(format!(
                "@{name} captures {} values, found {}",
                signature.captures.len(),
                captures.len()
            ));
        }
        let ty = signature.ty();
        let captures = captures
            .iter()
            .zip(&signature.captures)
            .map(|(capture, wanted)| match capture {
                Some(register) => self.named_source(register, wanted).map(Some),
                None => self.accept(&ty, wanted).map(|()| None),
            })
            .collect::<Result<_>>()?;
        Ok(Op::Closure(self.write(d, &ty)?, *index, captures))
    }

    /// A register that holds a shared or a reactive variable, and the type of
    /// what is in it.
    fn variable(&self, operand: &Operand, kind: &str) -> Result<(Register, &Type)> {
        match (self.register(operand)?, kind) {
            ((register, Type::Cell(inner)), "Cell") => Ok((register, inner)),
            ((register, Type::Active(inner)), "Active") => Ok((register, inner)),
            ((_, ty), _) => self.fail(format!("expected {kind}<...>, found {ty}")),
        }
    }

    fn react(&self, d: &Operand, function: &str, sources: &[String]) -> Result<Op> {
        let (function, ty) = self.named_register(function)?;
        let Type::Function(parameters, result) = ty else {
            return self.fail(format!("expected a function, found {ty}"));
        };
        if parameters.len() != sources.len() || sources.is_empty() {
            return self.fail(format!("{ty} doesn't take {} arguments", sources.len()));
        }
        let mut registers = Vec::new();
        for (name, wanted) in sources.iter().zip(&**parameters) {
            let (register, ty) = self.named_register(name)?;
            let Type::Active(ty) = ty else {
                return self.fail(format!("expected Active<...>, found {ty}"));
            };
            self.accept(ty, wanted)?;
            registers.push(register);
        }
        let (destination, wanted) = self.variable(d, "Active")?;
        self.accept(result, wanted)?;
        Ok(Op::React(destination, function, registers.into()))
    }

    /// A call of a function value: its register, the arguments and the type of
    /// the result.
    fn value_call(
        &self,
        target: &str,
        arguments: &[String],
    ) -> Result<(Register, Box<[Source]>, &Type)> {
        let (function, ty) = self.named_register(target)?;
        let Type::Function(parameters, result) = ty else {
            return self.fail(format!("expected a function, found {ty}"));
        };
        Ok((function, self.arguments(arguments, parameters)?, result))
    }

    /// A register that holds a task, and the type of its result.
    fn task(&self, operand: &Operand) -> Result<(Register, &Type)> {
        match self.register(operand)? {
            (register, Type::Task(result)) => Ok((register, result)),
            (_, ty) => self.fail(format!("expected Task<...>, found {ty}")),
        }
    }

    fn stream(&self, d: &Operand, items: &Operand, stages: &[(String, bool)]) -> Result<Op> {
        let (items, ty) = self.register(items)?;
        let Type::Array(item) = ty else {
            return self.fail(format!("expected an array, found {ty}"));
        };
        if stages.is_empty() {
            return self.fail("a stream needs a stage");
        }
        let mut item = &**item;
        let mut functions = Vec::new();
        for (name, is_safe) in stages {
            let (function, ty) = self.named_register(name)?;
            let Type::Function(parameters, result) = ty else {
                return self.fail(format!("expected a function, found {ty}"));
            };
            let [parameter] = &**parameters else {
                return self.fail(format!("a stage takes one argument, unlike {ty}"));
            };
            if let (Type::Nullable(inner), true) = (item, is_safe) {
                item = inner;
            }
            self.accept(item, parameter)?;
            if **result == Type::Nothing {
                return self.fail("a stage must return a value");
            }
            item = result;
            functions.push((function, *is_safe));
        }
        let task = Type::Task(Arc::new(Type::Array(Arc::new(item.clone()))));
        Ok(Op::Stream(
            self.write(d, &task)?,
            source(items),
            functions.into(),
        ))
    }

    /// Where a call puts its result: `_` if and only if there is none.
    fn call_destination(&self, operand: &Operand, result: &Type) -> Result<Option<Register>> {
        match (operand, result) {
            (Operand::Discard, Type::Nothing) => Ok(None),
            (Operand::Discard, _) => self.fail(format!("the {result} result needs a register")),
            (_, Type::Nothing) => self.fail("the callee returns nothing; use '_'"),
            _ => self.write(operand, result).map(Some),
        }
    }

    /// The steps of a path, and the type it leads to.
    fn path(&self, operand: &Operand) -> Result<(Register, Box<[Step]>, Type)> {
        let Operand::Path { root, steps } = operand else {
            return self.fail("expected a field or an element");
        };
        let (root, ty) = self.named_register(root)?;
        let mut ty = match ty {
            Type::Cell(inner) => (**inner).clone(),
            _ => ty.clone(),
        };
        let mut lowered = Vec::new();
        for step in steps {
            // Going through a nil traps.
            if let Type::Nullable(inner) = &ty {
                ty = (**inner).clone();
            }
            let (step, next) = match (step, &ty) {
                (syntax::Step::Field(name), Type::Named(owner)) => {
                    let Some(info) = self.names.structs.get(&**owner) else {
                        return self.fail(format!("the union {owner} has no fields"));
                    };
                    let Some(index) = info.fields.iter().position(|f| f.name == *name) else {
                        return self.fail(format!("{owner} has no field '{name}'"));
                    };
                    (Step::Field(index), info.fields[index].ty.clone())
                }
                (syntax::Step::Item(index), Type::Array(item)) => {
                    let index = self.named_source(index, &Type::Number)?;
                    (Step::Item(index.register), (**item).clone())
                }
                (syntax::Step::Item(key), Type::Map(key_type, value)) => {
                    let key = self.named_source(key, key_type)?;
                    (Step::Item(key.register), (**value).clone())
                }
                (syntax::Step::Field(name), _) => {
                    return self.fail(format!("{ty} has no field '{name}'"));
                }
                (syntax::Step::Item(_), _) => {
                    return self.fail(format!("{ty} has no elements"));
                }
            };
            lowered.push(step);
            ty = next;
        }
        Ok((root, lowered.into(), ty))
    }

    /// The type of a register that receives a new container.
    fn container(&self, operand: &Operand) -> Result<(Register, &Type)> {
        let (register, ty) = self.register(operand)?;
        Ok(match ty {
            Type::Nullable(inner) => (register, inner),
            _ => (register, ty),
        })
    }

    fn structure(&self, d: &Operand, name: &str, values: &[(String, String)]) -> Result<Op> {
        let Some(info) = self.names.structs.get(name) else {
            return self.fail(format!("unknown struct '{name}'"));
        };
        let destination = self.write(d, &Type::Named(name.into()))?;
        let given: FastMap<&str, &str> = values
            .iter()
            .map(|(field, register)| (field.as_str(), register.as_str()))
            .collect();
        if given.len() != values.len() || values.len() != info.fields.len() {
            return self.fail(format!("{name} needs each of its fields once"));
        }
        let fields = info
            .fields
            .iter()
            .map(|field| match given.get(field.name.as_str()) {
                Some(register) => self.named_source(register, &field.ty),
                None => self.fail(format!("{name} needs the field '{}'", field.name)),
            })
            .collect::<Result<_>>()?;
        Ok(Op::Struct(destination, info.ty.clone(), fields))
    }

    /// Finds the built-in with this name that takes these arguments. Gives
    /// their registers, and its result and effect.
    fn builtin(&self, name: &str, names: &[String]) -> Result<Builtin<'_>> {
        let types = names
            .iter()
            .map(|name| self.named_register(name).map(|(_, ty)| ty))
            .collect::<Result<Vec<_>>>()?;
        let Some(signatures) = self.names.builtins.get(name) else {
            return self.fail(format!("unknown built-in '{name}'"));
        };
        for signature in signatures {
            if let Some(result) = self.names.fit(signature, &types) {
                return Ok(Builtin {
                    arguments: (names.iter().zip(&types))
                        .map(|(name, ty)| self.named_source(name, ty))
                        .collect::<Result<_>>()?,
                    result,
                    effects: &signature.effects,
                });
            }
        }
        self.fail(format!("wrong arguments for '{name}'"))
    }

    fn native(&self, d: &Operand, name: &str, names: &[String]) -> Result<Op> {
        let builtin = self.builtin(name, names)?;
        let (true, Some(native)) = (builtin.effects.is_empty(), builtins::native(name)) else {
            return self.fail(format!("'{name}' is a system call; use 'sys'"));
        };
        let destination = self.write(d, &builtin.result)?;
        Ok(Op::Native(destination, native, builtin.arguments))
    }

    fn system(&self, d: &Operand, name: &str, names: &[String]) -> Result<Op> {
        let builtin = self.builtin(name, names)?;
        let (false, Some(call)) = (builtin.effects.is_empty(), builtins::system_call(name)) else {
            return self.fail(format!("'{name}' isn't a system call; use 'native'"));
        };
        let is_missing = |effect: &&String| !self.names.needs.contains(effect.as_str());
        if let Some(effect) = builtin.effects.iter().find(is_missing) {
            return self.fail(format!("'{name}' needs '.needs {effect}'"));
        }
        let destination = self.call_destination(d, &builtin.result)?;
        let arguments = builtin.arguments.iter().map(|a| a.register).collect();
        Ok(Op::System(destination, call, arguments))
    }

    fn instruction(&self, name: &str, operands: &[Operand]) -> Result<Op> {
        use Type::{Any, Boolean, Number, String};

        let arithmetic = |operation, d, a, b| {
            Ok(Op::Arithmetic(
                operation,
                self.write(d, &Number)?,
                self.read(a, &Number)?,
                self.read(b, &Number)?,
            ))
        };
        let compare = |comparison, d, a, b| {
            // Two numbers or two texts.
            let operands = match self.register(a)? {
                (_, String) => String,
                _ => Number,
            };
            Ok(Op::Compare(
                comparison,
                self.write(d, &Boolean)?,
                self.read(a, &operands)?,
                self.read(b, &operands)?,
            ))
        };
        match (name, operands) {
            ("const", [d, Operand::Literal(Value::Nil)]) => {
                let (register, ty) = self.register(d)?;
                match ty {
                    Any | Type::Nullable(_) => Ok(Op::Const(register, Value::Nil)),
                    _ => self.fail(format!("expected {ty}, found nil")),
                }
            }
            ("const", [d, Operand::Literal(value)]) => {
                let ty = match value {
                    Value::Number(_) => Number,
                    Value::Boolean(_) => Boolean,
                    Value::String(_) => String,
                    Value::Date(_) => Type::Date,
                    _ => return self.fail("expected a literal"),
                };
                Ok(Op::Const(self.write(d, &ty)?, value.clone()))
            }
            ("copy", [d, a]) => {
                let (register, ty) = self.register(a)?;
                Ok(Op::Copy(self.write(d, ty)?, source(register)))
            }
            ("gload", [d, g]) => {
                let (global, ty) = self.global(g)?;
                Ok(Op::LoadGlobal(self.write(d, ty)?, global))
            }
            ("gstore", [g, a]) => {
                let (global, ty) = self.global(g)?;
                Ok(Op::StoreGlobal(global, self.source(a, ty)?))
            }
            ("add", [d, a, b]) => arithmetic(Arithmetic::Add, d, a, b),
            ("sub", [d, a, b]) => arithmetic(Arithmetic::Sub, d, a, b),
            ("mul", [d, a, b]) => arithmetic(Arithmetic::Mul, d, a, b),
            ("div", [d, a, b]) => arithmetic(Arithmetic::Div, d, a, b),
            ("mod", [d, a, b]) => arithmetic(Arithmetic::Mod, d, a, b),
            ("pow", [d, a, b]) => arithmetic(Arithmetic::Pow, d, a, b),
            ("lt", [d, a, b]) => compare(Comparison::Lt, d, a, b),
            ("le", [d, a, b]) => compare(Comparison::Le, d, a, b),
            ("gt", [d, a, b]) => compare(Comparison::Gt, d, a, b),
            ("ge", [d, a, b]) => compare(Comparison::Ge, d, a, b),
            ("neg", [d, a]) => Ok(Op::Negate(self.write(d, &Number)?, self.read(a, &Number)?)),
            ("eq", [d, a, b]) => Ok(Op::Equal(
                self.write(d, &Boolean)?,
                self.read(a, &Any)?,
                self.read(b, &Any)?,
            )),
            ("ne", [d, a, b]) => Ok(Op::NotEqual(
                self.write(d, &Boolean)?,
                self.read(a, &Any)?,
                self.read(b, &Any)?,
            )),
            ("not", [d, a]) => Ok(Op::Not(self.write(d, &Boolean)?, self.read(a, &Boolean)?)),
            ("xor", [d, a, b]) => Ok(Op::Xor(
                self.write(d, &Boolean)?,
                self.read(a, &Boolean)?,
                self.read(b, &Boolean)?,
            )),
            ("text", [d, a]) => Ok(Op::Text(self.write(d, &String)?, self.read(a, &Any)?)),
            ("concat", [d, parts @ ..]) if parts.len() >= 2 => Ok(Op::Concat(
                self.write(d, &String)?,
                parts
                    .iter()
                    .map(|part| self.read(part, &String))
                    .collect::<Result<_>>()?,
            )),
            ("jmp", [label]) => Ok(Op::Jump(self.label(label)?)),
            ("brtrue" | "brfalse", [c, label]) => Ok(Op::JumpIf(
                name == "brtrue",
                self.read(c, &Boolean)?,
                self.label(label)?,
            )),
            ("brnil", [a, label]) => Ok(Op::JumpIfNil(self.read(a, &Any)?, self.label(label)?)),
            ("array", [d, Operand::Registers(items)]) => {
                let (destination, ty) = self.container(d)?;
                let wanted = match ty {
                    Type::Array(item) => item,
                    Any => &Any,
                    _ => return self.fail(format!("expected {ty}, found an array")),
                };
                let items = items.iter().map(|item| self.named_source(item, wanted));
                Ok(Op::Array(destination, items.collect::<Result<_>>()?))
            }
            ("map", [d, Operand::Pairs(pairs)]) => {
                let (destination, ty) = self.container(d)?;
                let (key, value) = match ty {
                    Type::Map(key, value) => (&**key, &**value),
                    Any => (&Any, &Any),
                    _ => return self.fail(format!("expected {ty}, found a map")),
                };
                let pairs = pairs
                    .iter()
                    .map(|(k, v)| Ok((self.named_source(k, key)?, self.named_source(v, value)?)));
                Ok(Op::Map(destination, pairs.collect::<Result<_>>()?))
            }
            ("struct", [d, Operand::Fields { ty, values }]) => self.structure(d, ty, values),
            ("get", [d, path]) => {
                let (root, steps, ty) = self.path(path)?;
                Ok(Op::Get(self.write(d, &ty)?, root, steps))
            }
            ("set", [path, a]) => {
                let (root, steps, ty) = self.path(path)?;
                Ok(Op::Set(root, steps, self.source(a, &ty)?))
            }
            ("is" | "check", [d, a, Operand::Type(wanted)]) => {
                self.names.known(wanted, self.line)?;
                let (register, given) = self.register(a)?;
                let Some(check) = self.names.check(given, wanted) else {
                    return self.fail(format!("{given} is never {wanted}"));
                };
                if name == "is" {
                    return Ok(Op::Is(self.write(d, &Boolean)?, register, check));
                }
                let destination = self.write(d, wanted)?;
                let check = Box::new((check, wanted.to_string()));
                Ok(Op::Check(destination, source(register), check))
            }
            ("native", [d, Operand::Call { target, arguments }]) => {
                self.native(d, target, arguments)
            }
            ("ret", []) => {
                // A script may end without a result, whatever other paths give.
                if self.result != Type::Nothing && self.index != self.names.entry {
                    return self.fail(format!("this function must return {}", self.result));
                }
                Ok(Op::Return(None))
            }
            ("ret", [a]) => {
                if self.result == Type::Nothing {
                    return self.fail("this function returns nothing");
                }
                Ok(Op::Return(Some(self.source(a, &self.result)?)))
            }
            ("trap", [Operand::Literal(Value::String(message))]) => {
                Ok(Op::Trap(message.as_ref().into()))
            }
            ("closure", [d, Operand::Closure { function, captures }]) => {
                self.closure(d, function, captures)
            }
            ("callv", [d, Operand::CallValue { target, arguments }]) => {
                let (function, arguments, result) = self.value_call(target, arguments)?;
                let destination = self.call_destination(d, result)?;
                Ok(Op::CallValue(destination, function, arguments))
            }
            ("cell", [d]) => Ok(Op::Cell(self.variable(d, "Cell")?.0, None)),
            ("cell", [d, a]) => {
                let (destination, ty) = self.variable(d, "Cell")?;
                Ok(Op::Cell(destination, Some(self.source(a, ty)?)))
            }
            ("cellget", [d, cell]) => {
                let (cell, ty) = self.variable(cell, "Cell")?;
                Ok(Op::CellGet(self.write(d, ty)?, cell))
            }
            ("cellset", [cell, a]) => {
                let (cell, ty) = self.variable(cell, "Cell")?;
                Ok(Op::CellSet(cell, self.source(a, ty)?))
            }
            ("active", [d, a]) => {
                let (destination, ty) = self.variable(d, "Active")?;
                Ok(Op::Active(destination, self.source(a, ty)?))
            }
            ("react", [d, Operand::Reaction { function, sources }]) => {
                self.react(d, function, sources)
            }
            ("aget", [d, active]) => {
                let (active, ty) = self.variable(active, "Active")?;
                Ok(Op::ActiveGet(self.write(d, ty)?, active))
            }
            ("aset", [active, a]) => {
                let (active, ty) = self.variable(active, "Active")?;
                Ok(Op::ActiveSet(active, self.source(a, ty)?))
            }
            ("call", [d, target]) => {
                let (function, arguments, result) = self.function_call(target)?;
                let destination = self.call_destination(d, result)?;
                Ok(Op::Call(destination, function, arguments))
            }
            ("tailcall", [target]) => {
                let (function, arguments, result) = self.function_call(target)?;
                // The callee's result goes straight to this function's caller.
                if *result != self.result {
                    self.accept(result, &self.result)?;
                }
                Ok(Op::TailCall(function, arguments))
            }
            ("spawn", [d, Operand::CallValue { target, arguments }]) => {
                let (function, arguments, result) = self.value_call(target, arguments)?;
                let task = Type::Task(Arc::new(result.clone()));
                Ok(Op::SpawnValue(self.write(d, &task)?, function, arguments))
            }
            ("spawn", [d, target]) => {
                let (function, arguments, result) = self.function_call(target)?;
                if self.names.memo.contains(&function) {
                    return self.fail("a memo function can't be spawned");
                }
                let task = Type::Task(Arc::new(result.clone()));
                Ok(Op::Spawn(self.write(d, &task)?, function, arguments))
            }
            ("wait", [task]) => Ok(Op::Wait(None, self.task(task)?.0)),
            ("result", [d, task]) => {
                let (task, result) = self.task(task)?;
                if *result == Type::Nothing {
                    return self.fail("the task gives nothing; use 'wait'");
                }
                Ok(Op::Wait(Some(self.write(d, result)?), task))
            }
            ("stream", [d, items, Operand::Stages(stages)]) => self.stream(d, items, stages),
            ("sys", [d, Operand::Call { target, arguments }]) => self.system(d, target, arguments),
            _ => self.fail(format!("unknown instruction '{name}' or wrong operands")),
        }
    }

    /// Every register must be assigned before it is read, on every path.
    ///
    /// Each label remembers which registers are assigned on all the paths that
    /// reached it so far. A path that lowers that set makes the code after the
    /// label be checked again, so this ends when no set changes.
    fn check_assigned(
        &self,
        function: &syntax::Function,
        code: &mut [Op],
        lines: &[usize],
    ) -> Result<()> {
        let is_label: FastSet<usize> = self.labels.values().copied().collect();
        let mut known: FastMap<usize, Registers> = FastMap::default();
        let mut pending = vec![(0, Registers::first(self.registers.len(), self.given))];
        while let Some((start, mut assigned)) = pending.pop() {
            let mut position = start;
            loop {
                if is_label.contains(&position) {
                    match known.get_mut(&position) {
                        None => {
                            known.insert(position, assigned.clone());
                        }
                        Some(before) => {
                            if !before.keep_common(&assigned) {
                                break;
                            }
                            assigned = before.clone();
                        }
                    }
                }
                let op = &mut code[position];
                // The first one, although those that move come in reverse.
                let (mut borrowed, mut moved) = (None, None);
                each_read(op, &mut |read| match read {
                    read if assigned.contains(read.register()) => {}
                    Read::Borrowed(register) => borrowed = borrowed.or(Some(register)),
                    Read::Moved(source) => moved = Some(source.register),
                });
                if let Some(unset) = borrowed.or(moved) {
                    let name = variables(function)
                        .nth(unset as usize)
                        .map_or("", |v| v.name.as_str());
                    return Err(IlError {
                        line: lines[position],
                        message: format!("%{name} may be read before it is assigned"),
                    });
                }
                if let Some(register) = op.destination() {
                    assigned.insert(register);
                }
                if let Some(target) = op.jump_target() {
                    pending.push((target, assigned.clone()));
                }
                if is_terminator(op) {
                    break;
                }
                position += 1;
            }
        }
        Ok(())
    }

    /// Finds the reads after which a register's value is never used again.
    ///
    /// Goes through the code backwards, keeping the registers that are still
    /// read further on. Only a jump backwards needs more than one round.
    fn mark_last_reads(&self, code: &mut [Op]) {
        let none = Registers::first(self.registers.len(), 0);
        let mut at_label: FastMap<usize, Registers> = self
            .labels
            .values()
            .map(|&position| (position, none.clone()))
            .collect();
        let mut changed = true;
        while changed {
            changed = false;
            let mut live = none.clone();
            for (position, op) in code.iter_mut().enumerate().rev() {
                if is_terminator(op) {
                    live.0.fill(0);
                }
                if let Some(target) = op.jump_target() {
                    live.add(&at_label[&target]);
                }
                if let Some(register) = op.destination() {
                    live.remove(register);
                }
                each_read(op, &mut |read| {
                    let register = read.register();
                    if let Read::Moved(source) = read {
                        source.last = !live.contains(register);
                    }
                    live.insert(register);
                });
                if let Some(before) = at_label.get_mut(&position) {
                    changed |= before.add(&live);
                }
            }
        }
    }
}

fn details(function: &syntax::Function, code: &mut [Op]) -> Details {
    let mut details = Details::default();
    let names = variables(function).map(|v| v.name.as_str().into());
    details.registers.extend(names);
    let instructions = function.body.iter().filter_map(|line| match &line.item {
        Item::Instruction { name, operands } => Some((name.as_str(), operands.as_slice())),
        _ => None,
    });
    for (position, instruction) in instructions.enumerate() {
        match instruction {
            ("native" | "sys", [_, Operand::Call { target, .. }]) => {
                details.names.insert(position, target.as_str().into());
            }
            ("is", [.., Operand::Type(ty)]) => {
                details.names.insert(position, ty.to_string().into());
            }
            ("get", [_, Operand::Path { steps, .. }]) => {
                for (index, step) in steps.iter().enumerate() {
                    if let syntax::Step::Field(name) = step {
                        let name = name.as_str().into();
                        details.fields.insert((position, index), name);
                    }
                }
            }
            _ => {}
        }
    }
    for op in code {
        let mut moved = Vec::new();
        each_read(op, &mut |read| match read {
            Read::Borrowed(register) => details.reads.push(register),
            Read::Moved(source) => moved.push(source.register),
        });
        details.reads.extend(moved.into_iter().rev());
        details.read_ends.push(details.reads.len());
    }
    details
}

/// A function's variables, in the order of their registers.
fn variables(function: &syntax::Function) -> impl Iterator<Item = &syntax::Variable> {
    (function.parameters.iter())
        .chain(&function.captures)
        .chain(&function.registers)
}

fn source(register: Register) -> Source {
    Source {
        register,
        last: false,
    }
}

/// Execution never continues to the next instruction.
fn is_terminator(op: &Op) -> bool {
    matches!(
        op,
        Op::Jump(_) | Op::Return(_) | Op::Trap(_) | Op::TailCall(..)
    )
}

/// A register that an instruction reads.
pub(crate) enum Read<'a> {
    /// The value stays where it is.
    Borrowed(Register),
    /// The value is passed on.
    Moved(&'a mut Source),
}

impl Read<'_> {
    pub(crate) fn register(&self) -> Register {
        match self {
            Read::Borrowed(register) => *register,
            Read::Moved(source) => source.register,
        }
    }
}

/// Goes through what an instruction reads: first what stays, and then what it
/// passes on, last one first.
pub(crate) fn each_read(op: &mut Op, visit: &mut dyn FnMut(Read)) {
    let mut borrow = |register: &Register| visit(Read::Borrowed(*register));
    // What the instruction borrows.
    match op {
        Op::Negate(_, a)
        | Op::Not(_, a)
        | Op::Text(_, a)
        | Op::Is(_, a, _)
        | Op::CellGet(_, a)
        | Op::ActiveGet(_, a)
        | Op::Wait(_, a)
        | Op::JumpIf(_, a, _)
        | Op::JumpIfNil(a, _)
        | Op::ArithmeticWith(_, _, a, _)
        | Op::CompareWith(_, _, a, _)
        | Op::JumpIfComparedWith(_, _, a, ..)
        | Op::CallValue(_, a, _)
        | Op::SpawnValue(_, a, _)
        | Op::CellSet(a, _)
        | Op::ActiveSet(a, _) => borrow(a),
        Op::Arithmetic(_, _, a, b)
        | Op::Compare(_, _, a, b)
        | Op::Equal(_, a, b)
        | Op::NotEqual(_, a, b)
        | Op::Xor(_, a, b)
        | Op::JumpIfCompared(_, _, a, b, _) => {
            borrow(a);
            borrow(b);
        }
        Op::Concat(_, registers) | Op::System(_, _, registers) => {
            registers.iter().for_each(borrow);
        }
        Op::React(_, function, sources) => {
            borrow(function);
            sources.iter().for_each(borrow);
        }
        Op::Stream(_, _, stages) => stages.iter().for_each(|(function, _)| borrow(function)),
        Op::Get(_, root, steps) | Op::Set(root, steps, _) => {
            borrow(root);
            for step in steps {
                if let Step::Item(register) = step {
                    borrow(register);
                }
            }
        }
        Op::Copy(..)
        | Op::Check(..)
        | Op::Active(..)
        | Op::StoreGlobal(..)
        | Op::Closure(..)
        | Op::Cell(..)
        | Op::Call(..)
        | Op::Spawn(..)
        | Op::TailCall(..)
        | Op::Native(..)
        | Op::Array(..)
        | Op::Struct(..)
        | Op::Map(..)
        | Op::Const(..)
        | Op::LoadGlobal(..)
        | Op::Jump(_)
        | Op::Return(_)
        | Op::Trap(_) => {}
    }
    let mut pass_on = |source| visit(Read::Moved(source));
    // What it passes on.
    match op {
        Op::Copy(_, a)
        | Op::Check(_, a, _)
        | Op::Active(_, a)
        | Op::StoreGlobal(_, a)
        | Op::Return(Some(a))
        | Op::Cell(_, Some(a))
        | Op::CellSet(_, a)
        | Op::ActiveSet(_, a)
        | Op::Stream(_, a, _)
        | Op::Set(_, _, a) => pass_on(a),
        Op::Closure(_, _, captures) => captures.iter_mut().flatten().rev().for_each(pass_on),
        Op::Call(_, _, arguments)
        | Op::CallValue(_, _, arguments)
        | Op::Spawn(_, _, arguments)
        | Op::SpawnValue(_, _, arguments)
        | Op::TailCall(_, arguments)
        | Op::Native(_, _, arguments)
        | Op::Array(_, arguments)
        | Op::Struct(_, _, arguments) => arguments.iter_mut().rev().for_each(pass_on),
        Op::Map(_, pairs) => {
            for (key, value) in pairs.iter_mut().rev() {
                pass_on(value);
                pass_on(key);
            }
        }
        _ => {}
    }
}

/// A set of registers.
#[derive(Clone)]
struct Registers(Vec<u64>);

impl Registers {
    /// The first `count` of `total` registers.
    fn first(total: usize, count: usize) -> Registers {
        let mut set = Registers(vec![0; total.div_ceil(64)]);
        (0..count).for_each(|register| set.insert(register as Register));
        set
    }

    fn insert(&mut self, register: Register) {
        self.0[register as usize / 64] |= 1 << (register % 64);
    }

    fn remove(&mut self, register: Register) {
        self.0[register as usize / 64] &= !(1 << (register % 64));
    }

    /// Adds the registers in `other`; tells if any was new.
    fn add(&mut self, other: &Registers) -> bool {
        let mut changed = false;
        for (mine, theirs) in self.0.iter_mut().zip(&other.0) {
            changed |= theirs & !*mine != 0;
            *mine |= theirs;
        }
        changed
    }

    fn contains(&self, register: Register) -> bool {
        self.0[register as usize / 64] & (1 << (register % 64)) != 0
    }

    /// Drops the registers missing from `other`; tells if there were any.
    fn keep_common(&mut self, other: &Registers) -> bool {
        let mut changed = false;
        for (mine, theirs) in self.0.iter_mut().zip(&other.0) {
            changed |= *mine & !theirs != 0;
            *mine &= theirs;
        }
        changed
    }
}
