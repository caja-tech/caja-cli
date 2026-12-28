//! Checks a module and turns it into a `Program`. Section 14 of
//! `docs/runtime/IL.md` lists the checks. A program that passes can trap, but
//! it can't make the interpreter panic.

use std::collections::{HashMap, HashSet};

use crate::program::{self, Arithmetic, Comparison, Location, Op, Program, Register, SystemCall};
use crate::syntax::{self, IlError, Item, Module, Operand, Result, Type, error};
use crate::value::Value;

/// Reads and checks an IL file.
pub fn load(text: &str) -> Result<Program> {
    verify(syntax::parse(text)?)
}

struct Signature {
    parameters: Vec<Type>,
    result: Type,
}

struct SystemSignature {
    call: SystemCall,
    effect: &'static str,
    parameters: &'static [Type],
}

fn system_call(name: &str) -> Option<SystemSignature> {
    let call = match name {
        "log.info" => SystemCall::LogInfo,
        "log.warn" => SystemCall::LogWarn,
        "log.error" => SystemCall::LogError,
        _ => return None,
    };
    Some(SystemSignature {
        call,
        effect: "log",
        parameters: &[Type::String, Type::Any],
    })
}

const EFFECTS: [&str; 5] = ["log", "time", "rand", "fs", "http"];

/// Everything a function body can refer to.
struct Names<'a> {
    functions: HashMap<&'a str, (usize, Signature)>,
    globals: HashMap<&'a str, (usize, Type)>,
    needs: HashSet<&'a str>,
    files: usize,
}

fn verify(module: Module) -> Result<Program> {
    for effect in &module.needs {
        if !EFFECTS.contains(&effect.as_str()) {
            return error(1, format!("unknown effect '{effect}'"));
        }
    }
    let mut names = Names {
        functions: HashMap::new(),
        globals: HashMap::new(),
        needs: module.needs.iter().map(String::as_str).collect(),
        files: module.files.len(),
    };
    for (index, global) in module.globals.iter().enumerate() {
        let entry = (index, global.ty);
        if names.globals.insert(&global.name, entry).is_some() {
            return error(global.line, format!("@{} is declared twice", global.name));
        }
    }
    for (index, function) in module.functions.iter().enumerate() {
        let signature = Signature {
            parameters: function.parameters.iter().map(|p| p.ty).collect(),
            result: function.result,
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
    let entry = match names.functions.get(entry.as_str()) {
        Some((index, signature)) if signature.parameters.is_empty() => *index,
        Some(_) => return error(*line, format!("the entry @{entry} can't have parameters")),
        None => return error(*line, format!("unknown function @{entry}")),
    };
    let functions = module
        .functions
        .iter()
        .map(|function| Body::new(&names, function)?.lower(function))
        .collect::<Result<_>>()?;
    Ok(Program {
        entry,
        functions,
        globals: module.globals.iter().map(|g| g.name.clone()).collect(),
        files: module.files,
    })
}

/// Checks one function.
struct Body<'a> {
    names: &'a Names<'a>,
    registers: HashMap<&'a str, (Register, Type)>,
    /// The code position each label stands for.
    labels: HashMap<&'a str, usize>,
    parameters: Vec<Type>,
    result: Type,
    line: usize,
}

impl<'a> Body<'a> {
    fn new(names: &'a Names<'a>, function: &'a syntax::Function) -> Result<Body<'a>> {
        let mut registers = HashMap::new();
        for variable in function.parameters.iter().chain(&function.registers) {
            let entry = (registers.len() as Register, variable.ty);
            if registers.insert(variable.name.as_str(), entry).is_some() {
                return error(
                    variable.line,
                    format!("%{} is declared twice", variable.name),
                );
            }
        }
        let mut labels = HashMap::new();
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
            parameters: function.parameters.iter().map(|p| p.ty).collect(),
            result: function.result,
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
        self.check_assigned(function, &code, &lines)?;
        Ok(program::Function {
            name: function.name.clone(),
            register_count: self.registers.len(),
            code,
            locations,
        })
    }

    fn fail<T>(&self, message: impl Into<String>) -> Result<T> {
        error(self.line, message)
    }

    fn register(&self, operand: &Operand) -> Result<(Register, Type)> {
        match operand {
            Operand::Register(name) => self.named_register(name),
            _ => self.fail("expected a register"),
        }
    }

    fn named_register(&self, name: &str) -> Result<(Register, Type)> {
        match self.registers.get(name) {
            Some(&found) => Ok(found),
            None => self.fail(format!("unknown register %{name}")),
        }
    }

    /// A register that holds a value usable where `wanted` is needed.
    fn read(&self, operand: &Operand, wanted: Type) -> Result<Register> {
        let (register, ty) = self.register(operand)?;
        self.accept(ty, wanted)?;
        Ok(register)
    }

    /// A register that can take a value of type `given`.
    fn write(&self, operand: &Operand, given: Type) -> Result<Register> {
        let (register, ty) = self.register(operand)?;
        self.accept(given, ty)?;
        Ok(register)
    }

    fn accept(&self, given: Type, wanted: Type) -> Result<()> {
        if given == wanted || (wanted == Type::Any && given != Type::Nothing) {
            Ok(())
        } else {
            self.fail(format!("expected {wanted}, found {given}"))
        }
    }

    fn global(&self, operand: &Operand) -> Result<(usize, Type)> {
        let Operand::Global(name) = operand else {
            return self.fail("expected a global");
        };
        match self.names.globals.get(name.as_str()) {
            Some(&found) => Ok(found),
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

    fn arguments(&self, names: &[String], wanted: &[Type]) -> Result<Box<[Register]>> {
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
            .map(|(name, &wanted)| {
                let (register, ty) = self.named_register(name)?;
                self.accept(ty, wanted)?;
                Ok(register)
            })
            .collect()
    }

    fn function_call(&self, target: &Operand) -> Result<(usize, Box<[Register]>, Type)> {
        let Operand::Call { target, arguments } = target else {
            return self.fail("expected a call");
        };
        let found = target
            .strip_prefix('@')
            .and_then(|name| self.names.functions.get(name));
        let Some((index, signature)) = found else {
            return self.fail(format!("unknown function {target}"));
        };
        let arguments = self.arguments(arguments, &signature.parameters)?;
        Ok((*index, arguments, signature.result))
    }

    /// Where a call puts its result: `_` if and only if there is none.
    fn call_destination(&self, operand: &Operand, result: Type) -> Result<Option<Register>> {
        match (operand, result) {
            (Operand::Discard, Type::Nothing) => Ok(None),
            (Operand::Discard, _) => self.fail(format!("the {result} result needs a register")),
            (_, Type::Nothing) => self.fail("the callee returns nothing; use '_'"),
            _ => self.write(operand, result).map(Some),
        }
    }

    fn instruction(&self, name: &str, operands: &[Operand]) -> Result<Op> {
        use Type::{Any, Boolean, Number, String};

        let arithmetic = |operation, d, a, b| {
            Ok(Op::Arithmetic(
                operation,
                self.write(d, Number)?,
                self.read(a, Number)?,
                self.read(b, Number)?,
            ))
        };
        let compare = |comparison, d, a, b| {
            Ok(Op::Compare(
                comparison,
                self.write(d, Boolean)?,
                self.read(a, Number)?,
                self.read(b, Number)?,
            ))
        };
        match (name, operands) {
            ("const", [d, Operand::Literal(value)]) => {
                let ty = match value {
                    Value::Number(_) => Number,
                    Value::Boolean(_) => Boolean,
                    Value::String(_) => String,
                    Value::Unset => return self.fail("expected a literal"),
                };
                Ok(Op::Const(self.write(d, ty)?, value.clone()))
            }
            ("copy", [d, a]) => {
                let (source, ty) = self.register(a)?;
                Ok(Op::Copy(self.write(d, ty)?, source))
            }
            ("gload", [d, g]) => {
                let (global, ty) = self.global(g)?;
                Ok(Op::LoadGlobal(self.write(d, ty)?, global))
            }
            ("gstore", [g, a]) => {
                let (global, ty) = self.global(g)?;
                Ok(Op::StoreGlobal(global, self.read(a, ty)?))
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
            ("neg", [d, a]) => Ok(Op::Negate(self.write(d, Number)?, self.read(a, Number)?)),
            ("eq", [d, a, b]) => Ok(Op::Equal(
                self.write(d, Boolean)?,
                self.read(a, Any)?,
                self.read(b, Any)?,
            )),
            ("ne", [d, a, b]) => Ok(Op::NotEqual(
                self.write(d, Boolean)?,
                self.read(a, Any)?,
                self.read(b, Any)?,
            )),
            ("not", [d, a]) => Ok(Op::Not(self.write(d, Boolean)?, self.read(a, Boolean)?)),
            ("xor", [d, a, b]) => Ok(Op::Xor(
                self.write(d, Boolean)?,
                self.read(a, Boolean)?,
                self.read(b, Boolean)?,
            )),
            ("text", [d, a]) => Ok(Op::Text(self.write(d, String)?, self.read(a, Any)?)),
            ("concat", [d, parts @ ..]) if parts.len() >= 2 => Ok(Op::Concat(
                self.write(d, String)?,
                parts
                    .iter()
                    .map(|part| self.read(part, String))
                    .collect::<Result<_>>()?,
            )),
            ("jmp", [label]) => Ok(Op::Jump(self.label(label)?)),
            ("brtrue" | "brfalse", [c, label]) => Ok(Op::JumpIf(
                name == "brtrue",
                self.read(c, Boolean)?,
                self.label(label)?,
            )),
            ("ret", []) => {
                if self.result != Type::Nothing {
                    return self.fail(format!("this function must return {}", self.result));
                }
                Ok(Op::Return(None))
            }
            ("ret", [a]) => {
                if self.result == Type::Nothing {
                    return self.fail("this function returns nothing");
                }
                Ok(Op::Return(Some(self.read(a, self.result)?)))
            }
            ("trap", [Operand::Literal(Value::String(message))]) => {
                Ok(Op::Trap(message.as_ref().into()))
            }
            ("call", [d, target]) => {
                let (function, arguments, result) = self.function_call(target)?;
                let destination = self.call_destination(d, result)?;
                Ok(Op::Call(destination, function, arguments))
            }
            ("tailcall", [target]) => {
                let (function, arguments, result) = self.function_call(target)?;
                // The callee's result goes straight to this function's caller.
                if result != self.result {
                    self.accept(result, self.result)?;
                }
                Ok(Op::TailCall(function, arguments))
            }
            ("sys", [d, Operand::Call { target, arguments }]) => {
                let Some(signature) = system_call(target) else {
                    return self.fail(format!("unknown system call '{target}'"));
                };
                if !self.names.needs.contains(signature.effect) {
                    return self.fail(format!("'{target}' needs '.needs {}'", signature.effect));
                }
                self.call_destination(d, Type::Nothing)?;
                let arguments = self.arguments(arguments, signature.parameters)?;
                Ok(Op::System(signature.call, arguments))
            }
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
        code: &[Op],
        lines: &[usize],
    ) -> Result<()> {
        let is_label: HashSet<usize> = self.labels.values().copied().collect();
        let mut known: HashMap<usize, Assigned> = HashMap::new();
        let mut pending = vec![(
            0,
            Assigned::first(self.registers.len(), self.parameters.len()),
        )];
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
                let op = &code[position];
                let (reads, write) = accesses(op);
                if let Some(&unset) = reads.iter().find(|&&r| !assigned.contains(r)) {
                    let mut all = function.parameters.iter().chain(&function.registers);
                    let name = all.nth(unset as usize).map_or("", |v| v.name.as_str());
                    return Err(IlError {
                        line: lines[position],
                        message: format!("%{name} may be read before it is assigned"),
                    });
                }
                if let Some(register) = write {
                    assigned.insert(register);
                }
                if let Op::Jump(target) | Op::JumpIf(_, _, target) = op {
                    pending.push((*target, assigned.clone()));
                }
                if is_terminator(op) {
                    break;
                }
                position += 1;
            }
        }
        Ok(())
    }
}

/// Execution never continues to the next instruction.
fn is_terminator(op: &Op) -> bool {
    matches!(
        op,
        Op::Jump(_) | Op::Return(_) | Op::Trap(_) | Op::TailCall(..)
    )
}

/// The registers an instruction reads, and the one it writes.
fn accesses(op: &Op) -> (Vec<Register>, Option<Register>) {
    match op {
        Op::Const(d, _) | Op::LoadGlobal(d, _) => (vec![], Some(*d)),
        Op::Copy(d, a) | Op::Negate(d, a) | Op::Not(d, a) | Op::Text(d, a) => (vec![*a], Some(*d)),
        Op::Arithmetic(_, d, a, b)
        | Op::Compare(_, d, a, b)
        | Op::Equal(d, a, b)
        | Op::NotEqual(d, a, b)
        | Op::Xor(d, a, b) => (vec![*a, *b], Some(*d)),
        Op::Concat(d, parts) => (parts.to_vec(), Some(*d)),
        Op::StoreGlobal(_, a) | Op::JumpIf(_, a, _) | Op::Return(Some(a)) => (vec![*a], None),
        Op::Call(d, _, arguments) => (arguments.to_vec(), *d),
        Op::TailCall(_, arguments) | Op::System(_, arguments) => (arguments.to_vec(), None),
        Op::Jump(_) | Op::Return(None) | Op::Trap(_) => (vec![], None),
    }
}

/// A set of registers.
#[derive(Clone)]
struct Assigned(Vec<u64>);

impl Assigned {
    /// The first `count` of `total` registers.
    fn first(total: usize, count: usize) -> Assigned {
        let mut set = Assigned(vec![0; total.div_ceil(64)]);
        (0..count).for_each(|register| set.insert(register as Register));
        set
    }

    fn insert(&mut self, register: Register) {
        self.0[register as usize / 64] |= 1 << (register % 64);
    }

    fn contains(&self, register: Register) -> bool {
        self.0[register as usize / 64] & (1 << (register % 64)) != 0
    }

    /// Drops the registers missing from `other`; tells if there were any.
    fn keep_common(&mut self, other: &Assigned) -> bool {
        let mut changed = false;
        for (mine, theirs) in self.0.iter_mut().zip(&other.0) {
            changed |= *mine & !theirs != 0;
            *mine &= theirs;
        }
        changed
    }
}
