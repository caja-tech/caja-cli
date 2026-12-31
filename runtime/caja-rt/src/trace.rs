//! Writes down what a program does, for `--trace`. Section 15 of
//! `docs/runtime/IL.md` describes the events.
//!
//! The interpreter tells the tracer about each instruction before and after it
//! runs. Everything here only reads the program and its registers, so a trace
//! can't change a result.

use std::collections::{HashMap, HashSet};
use std::fmt::Write as _;
use std::io::Write;
use std::sync::Arc;

use crate::explain::Explainer;
use crate::json::write_string;
use crate::program::{Arithmetic, Comparison, Function, Op, Program, Register, Step};
use crate::scheduler::{Context, Role};
use crate::value::{Active, Closure, Key, Value};

/// How many events a trace has at most, unless somebody asks for more.
const TRACE_LIMIT: u64 = 10_000;
/// The same for explanations, which only show the few that matter.
const EXPLAIN_LIMIT: u64 = 200_000;
/// Longer values and expressions are cut, in bytes.
const LONGEST_TEXT: usize = 200;
/// Calls that are nested deeper aren't indented any further.
const DEEPEST_INDENT: usize = 20;
/// How deep an expression is written out.
const DEEPEST_EXPRESSION: usize = 20;
/// Stands for what was left out.
const CUT: &str = "...";

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Format {
    Text,
    /// One JSON object on each line.
    Json,
}

pub struct Tracer<'a> {
    program: &'a Program,
    output: Box<dyn Write>,
    format: Format,
    /// Only what happens in these functions, by address. `None` means all.
    only: Option<HashSet<*const Function>>,
    limit: u64,
    count: u64,
    /// The source of an instruction, by its function's address and position.
    expressions: HashMap<(*const Function, usize), Arc<str>>,
    /// The names of the reactive variables, by their order of creation.
    actives: HashMap<u64, Arc<str>>,
    /// Keeps the events instead of writing them, for `--explain`.
    explainer: Option<Explainer<'a>>,
    /// The arguments of the built-in that is running.
    arguments: Vec<String>,
    /// The last branch went to another one with the same condition, which it
    /// has already decided.
    is_decided: bool,
    /// How wide the column for locations is.
    width: usize,
}

type Arguments = Vec<(Arc<str>, String)>;

enum Event<'e> {
    Call {
        function: &'e str,
        arguments: Arguments,
        /// It replaces the running call.
        is_tail: bool,
    },
    /// A task begins, with a call.
    Start {
        task: u64,
        function: &'e str,
        arguments: Arguments,
    },
    Return {
        value: Option<String>,
        from: Option<Arc<str>>,
        /// It is the result that a memo function gave before.
        is_kept: bool,
    },
    Branch {
        condition: Arc<str>,
        result: bool,
    },
    Assign {
        variable: String,
        value: String,
        from: Option<Arc<str>>,
    },
    BuiltIn {
        name: &'e str,
        arguments: Vec<String>,
        result: Option<String>,
    },
    Error {
        message: &'e str,
    },
}

impl Event<'_> {
    /// Leaves out where a value comes from if that says nothing new.
    fn without_repetition(mut self) -> Self {
        let (value, variable, from) = match &mut self {
            Event::Return { value, from, .. } => (value.as_deref(), None, from),
            Event::Assign {
                variable,
                value,
                from,
            } => (Some(&**value), Some(&**variable), from),
            _ => return self,
        };
        let is_known = |from: &str| {
            let value = value.map(|value| value.strip_prefix("fn ").unwrap_or(value));
            from == CUT || Some(from) == value || Some(from) == variable
        };
        if from.as_deref().is_some_and(is_known) {
            *from = None;
        }
        self
    }
}

/// Where and when an event happens.
struct Place<'p> {
    task: u64,
    depth: usize,
    function: &'p Function,
    /// The instruction it belongs to.
    position: usize,
}

impl<'a> Tracer<'a> {
    /// The program must come from `load_for_trace`. Otherwise its variables
    /// have no names.
    pub fn new(program: &'a Program, output: Box<dyn Write>, format: Format) -> Tracer<'a> {
        let longest = program.files.iter().map(|f| f.chars().count()).max();
        Tracer {
            program,
            output,
            format,
            only: None,
            limit: TRACE_LIMIT,
            count: 0,
            expressions: HashMap::new(),
            actives: HashMap::new(),
            explainer: None,
            arguments: Vec::new(),
            is_decided: false,
            width: longest.unwrap_or(0) + ":1234  ".len(),
        }
    }

    /// Only writes the events that led to something: to each value the program
    /// logs, and to a failure.
    pub fn with_explanations(self) -> Tracer<'a> {
        Tracer {
            explainer: Some(Explainer::new(self.program)),
            limit: EXPLAIN_LIMIT,
            ..self
        }
    }

    pub fn with_limit(self, limit: u64) -> Tracer<'a> {
        Tracer { limit, ..self }
    }

    /// Leaves out what doesn't happen in a function with this name. Its module
    /// may be left out. Fails if there is none.
    pub fn with_only(self, name: &str) -> Result<Tracer<'a>, String> {
        let has_name = |function: &Function| {
            let rest = function.name.strip_suffix(name);
            rest.is_some_and(|rest| rest.is_empty() || rest.ends_with('.'))
        };
        let functions = self.program.functions.iter();
        let only: HashSet<_> = (functions.filter(|function| has_name(function)))
            .map(std::ptr::from_ref)
            .collect();
        if only.is_empty() {
            return Err(format!("the program has no function '{name}'"));
        }
        Ok(Tracer {
            only: Some(only),
            ..self
        })
    }

    pub fn is_over(&self) -> bool {
        self.count > self.limit
    }

    /// Called before an instruction runs, while its operands are still there.
    pub(crate) fn before(&mut self, now: &Context<'a>, op: &Op) {
        if let Some(explainer) = &mut self.explainer {
            explainer.before(now, op);
        }
        self.report_before(now, op);
        if let Some(explainer) = &mut self.explainer {
            explainer.reported(now, op);
        }
    }

    fn report_before(&mut self, now: &Context<'a>, op: &Op) {
        let place = Place::of(now);
        let get = |register: Register| register_of(now, register);
        match op {
            Op::Call(_, function, arguments) => {
                let given = arguments.iter().map(|a| get(a.register));
                self.call(&place, *function, given, false);
            }
            Op::CallValue(_, function, arguments) => {
                if let Value::Closure(closure) = get(*function) {
                    let given = arguments.iter().map(|a| get(a.register));
                    self.call(&place, closure.function, given, false);
                }
            }
            Op::TailCall(function, arguments) => {
                let given = arguments.iter().map(|a| get(a.register));
                self.call(&place, *function, given, true);
            }
            Op::Return(result) => {
                // The end of the program is no news.
                if result.is_none() && place.depth == 0 && place.task == 0 {
                    return;
                }
                let value = result.map(|a| value_text(get(a.register)));
                let from = result.map(|a| self.operand_text(&place, a.register));
                let is_kept = false;
                self.add(
                    &place,
                    Event::Return {
                        value,
                        from,
                        is_kept,
                    },
                );
            }
            Op::JumpIf(wanted, condition, target) => {
                let Value::Boolean(result) = *get(*condition) else {
                    return;
                };
                self.branch(
                    now,
                    &place,
                    *condition,
                    result,
                    (result == *wanted, *target),
                );
            }
            Op::JumpIfNil(a, _) => {
                let condition = format!("{} == nil", self.operand_text(&place, *a)).into();
                let result = matches!(get(*a), Value::Nil);
                self.add(&place, Event::Branch { condition, result });
                self.decided(now);
            }
            Op::Native(_, _, arguments) => {
                self.arguments = (arguments.iter().map(|a| value_text(get(a.register)))).collect();
            }
            Op::System(_, call, arguments) => {
                self.arguments = arguments.iter().map(|a| value_text(get(*a))).collect();
                if call.may_wait() {
                    // Its result, if any, comes later.
                    self.built_in(&place, None);
                }
            }
            Op::StoreGlobal(global, a) => {
                let variable = self.program.globals[*global].to_string();
                // A variable of a module can have a register too.
                let name = place.function.variable(a.register);
                if name.is_some() && name == variable.rsplit('.').next() {
                    return;
                }
                let value = value_text(get(a.register));
                let from = self.operand_text(&place, a.register);
                let assign = Event::Assign {
                    variable,
                    value,
                    from: Some(from),
                };
                self.add(&place, assign);
            }
            _ => {}
        }
    }

    /// Called after an instruction, unless the task stops at it.
    pub(crate) fn after(&mut self, now: &Context<'a>, op: &Op) {
        self.report_after(now, op);
        if let Some(explainer) = &mut self.explainer {
            explainer.after(now, op);
        }
    }

    fn report_after(&mut self, now: &Context<'a>, op: &Op) {
        match op {
            Op::Call(..) | Op::CallValue(..) | Op::React(..) | Op::Return(_) => {
                self.received(now);
            }
            Op::Native(d, ..) => {
                let place = Place::of(now);
                self.built_in(&place, Some(register_of(now, *d)));
                self.assigned(now, &place, *d);
            }
            Op::System(d, call, _) if !call.may_wait() => {
                let place = Place::of(now);
                self.built_in(&place, d.map(|d| register_of(now, d)));
                if let Some(d) = d {
                    self.assigned(now, &place, *d);
                }
            }
            // It didn't have to wait.
            Op::System(..) => self.resumed(now),
            Op::Set(root, steps, _) => {
                let place = Place::of(now);
                let Some(name) = place.function.variable(*root) else {
                    return;
                };
                let mut variable = name.to_string();
                let value = path_text(now, *root, steps, &mut variable);
                let from = self.source_text(&place);
                self.add(
                    &place,
                    Event::Assign {
                        variable,
                        value,
                        from,
                    },
                );
            }
            Op::CellSet(cell, _) => self.assigned(now, &Place::of(now), *cell),
            // A function's definition says nothing about a run.
            Op::Closure(..) | Op::Cell(_, None) => {}
            Op::JumpIf(..) | Op::JumpIfNil(..) | Op::Jump(_) => {}
            op => {
                if let Some(d) = op.destination() {
                    self.assigned(now, &Place::of(now), d);
                }
            }
        }
    }

    /// Called when a task goes on after it has waited.
    pub(crate) fn resumed(&mut self, now: &Context<'a>) {
        let place = Place::of(now);
        if let Some(Op::System(Some(d), call, _)) = place.function.code.get(place.position)
            && now.frame.position > 0
            && call.may_wait()
        {
            if let Some(explainer) = &mut self.explainer {
                explainer.resumed(now);
            }
            self.arguments = vec![CUT.to_string()];
            self.built_in(&place, Some(register_of(now, *d)));
            self.assigned(now, &place, *d);
            if let Some(explainer) = &mut self.explainer {
                explainer.wrote(now, *d);
            }
        }
    }

    /// Reports a variable that gets the result of a call which has ended.
    fn received(&mut self, now: &Context<'a>) {
        if now.frame.position == 0 {
            // The call has only begun.
            return;
        }
        let place = Place::of(now);
        match &place.function.code[place.position] {
            Op::Call(Some(d), ..) | Op::CallValue(Some(d), ..) | Op::React(d, ..) => {
                self.assigned(now, &place, *d);
            }
            _ => {}
        }
    }

    /// Reports the new value of a register, if it is a variable.
    fn assigned(&mut self, now: &Context<'a>, place: &Place<'a>, register: Register) {
        let Some(name) = place.function.variable(register) else {
            return;
        };
        if place.is_undecided(register) {
            return;
        }
        let value = register_of(now, register);
        if let Value::Active(active) = value {
            self.actives.insert(active.order, name.into());
        }
        let value = value_text(value);
        let from = self.source_text(place);
        let variable = name.to_string();
        self.add(
            place,
            Event::Assign {
                variable,
                value,
                from,
            },
        );
    }

    /// Reports a decision. `jump` tells whether it is taken, and where it goes.
    fn branch(
        &mut self,
        now: &Context<'a>,
        place: &Place<'a>,
        condition: Register,
        result: bool,
        (is_taken, target): (bool, usize),
    ) {
        // `and` and `or` compute a value with branches. Then the instruction
        // before says more than the name of the variable that gets the value.
        let written = place.write_in_statement(condition);
        if !std::mem::take(&mut self.is_decided) {
            let text = match written {
                Some(position) => self.expression(place.function, position),
                None => self.operand_text(place, condition),
            };
            let condition = text;
            self.add(place, Event::Branch { condition, result });
        }
        self.decided(now);
        if !is_taken {
            return;
        }
        let next = &place.function.code[target];
        self.is_decided = matches!(next, Op::JumpIf(_, again, _) if *again == condition);
        if let (false, Some(_), Some(name)) =
            (self.is_decided, written, place.function.variable(condition))
        {
            let assign = Event::Assign {
                variable: name.to_string(),
                value: result.to_string(),
                from: None,
            };
            self.add(place, assign);
            if let Some(explainer) = &mut self.explainer {
                explainer.wrote(now, condition);
            }
        }
    }

    fn decided(&mut self, now: &Context<'a>) {
        if let Some(explainer) = &mut self.explainer {
            explainer.decided(now);
        }
    }

    fn call<'v>(
        &mut self,
        place: &Place<'a>,
        callee: usize,
        given: impl Iterator<Item = &'v Value>,
        is_tail: bool,
    ) {
        let function = &self.program.functions[callee];
        if !self.wants(function, place) {
            return;
        }
        let arguments = named(function, given);
        self.write(
            place,
            Event::Call {
                function: &function.name,
                arguments,
                is_tail,
            },
        );
    }

    /// Reports the call that computes a derived variable: the one that is
    /// updated, or a new one.
    pub(crate) fn reaction(
        &mut self,
        now: &Context<'a>,
        function: &Arc<Closure>,
        arguments: &[Value],
        variable: Option<u64>,
    ) {
        if let Some(explainer) = &mut self.explainer {
            explainer.reaction(now, variable);
        }
        self.call(&Place::of(now), function.function, arguments.iter(), false);
        if let Some(explainer) = &mut self.explainer {
            explainer.called(now);
        }
    }

    /// Reports a new value for a reactive variable, except its first.
    pub(crate) fn updated(&mut self, now: &Context<'a>, active: &Active, value: &Value) {
        self.report_update(now, active, value);
        if let Some(explainer) = &mut self.explainer {
            let dependents = active.dependents.borrow();
            let dependents = dependents.iter();
            let dependents = dependents.map(|(other, argument)| (other.order, *argument));
            explainer.updated(active.order, dependents);
        }
    }

    fn report_update(&mut self, now: &Context<'a>, active: &Active, value: &Value) {
        let Some(name) = self.actives.get(&active.order) else {
            return;
        };
        let variable = name.to_string();
        let place = Place::of(now);
        let value = value_text(value);
        // Those of the derived ones are in the call before.
        let from = match active.derived {
            None => self.source_text(&place),
            Some(_) => None,
        };
        self.add(
            &place,
            Event::Assign {
                variable,
                value,
                from,
            },
        );
    }

    /// Reports that a memo function didn't have to run.
    /// `memo` is what `remember` gave for this result.
    pub(crate) fn kept(&mut self, now: &Context<'a>, function: usize, value: &Value, memo: usize) {
        if let Some(explainer) = &mut self.explainer {
            explainer.kept(now, memo);
        }
        let mut place = Place::of(now);
        place.depth += 1;
        if !self.wants(&self.program.functions[function], &place) {
            return;
        }
        self.write(
            &place,
            Event::Return {
                value: Some(value_text(value)),
                from: None,
                is_kept: true,
            },
        );
    }

    /// Called when the result of a memo function is kept. Returns a number for
    /// it, or 0.
    pub(crate) fn remember(&mut self) -> usize {
        self.explainer.as_mut().map_or(0, Explainer::remember)
    }

    /// Reports a new task, which the running one or the runtime starts.
    pub(crate) fn started(&mut self, now: &Context<'a>, new: &Context<'a>) {
        let before = (self.explainer.as_mut()).map(|explainer| explainer.starting(now, new));
        self.report_start(now, new);
        if let (Some(explainer), Some(before)) = (&mut self.explainer, before) {
            explainer.began(now, new, before);
        }
    }

    fn report_start(&mut self, now: &Context<'a>, new: &Context<'a>) {
        let function = new.frame.function;
        let place = match new.role {
            // It comes from outside, not from what runs at the moment.
            Role::Request(_) => Place {
                task: 0,
                ..Place::of(new)
            },
            _ => Place::of(now),
        };
        if !self.wants(function, &place) {
            return;
        }
        let arguments = named(function, new.registers.iter());
        self.write(
            &place,
            Event::Start {
                task: new.number,
                function: &function.name,
                arguments,
            },
        );
    }

    pub(crate) fn failed(&mut self, now: &Context<'a>, message: &str) {
        let place = Place::of(now);
        let event = Event::Error { message };
        // In code from the compiler, this is still the only word about it.
        let event = match self.explainer {
            Some(_) => self.write(&place, event),
            None => self.add(&place, event),
        };
        let is_raised_again = matches!(place.function.code.get(place.position), Some(Op::Wait(..)));
        if let Some(explainer) = &mut self.explainer {
            explainer.failed(now);
        }
        // The task it comes from has explained it.
        if !is_raised_again {
            self.explain(event);
        }
    }

    /// Writes what led to an event, if there are explanations.
    fn explain(&mut self, event: Option<usize>) {
        let (Some(explainer), Some(event)) = (&self.explainer, event) else {
            return;
        };
        let (causes, left_out) = explainer.explain(event);
        let line = explainer.line(event);
        let mut text = String::new();
        match self.format {
            Format::Text => {
                text.push_str(line);
                text.push_str(if causes.is_empty() {
                    "\n"
                } else {
                    "  because\n"
                });
                if left_out > 0 {
                    write_to(&mut text, format_args!("  ... {left_out} earlier events\n"));
                }
                for cause in causes {
                    write_to(&mut text, format_args!("  {cause}\n"));
                }
            }
            Format::Json => {
                // The event is an object. This adds two members to it.
                text.push_str(line.strip_suffix('}').unwrap_or(line));
                let causes = causes.join(",");
                write_to(
                    &mut text,
                    format_args!(",\"left_out\":{left_out},\"because\":[{causes}]}}\n"),
                );
            }
        }
        let _ = self.output.write_all(text.as_bytes());
    }

    fn built_in(&mut self, place: &Place<'a>, result: Option<&Value>) {
        let Some(name) = place.function.details.names.get(&place.position) else {
            return;
        };
        let arguments = std::mem::take(&mut self.arguments);
        let result = result.map(value_text);
        let event = self.add(
            place,
            Event::BuiltIn {
                name,
                arguments,
                result,
            },
        );
        if name.starts_with("log.") {
            self.explain(event);
        }
    }

    /// Whether to report a call of this function. What the compiler made would
    /// mean nothing to the reader.
    fn wants(&self, callee: &Function, place: &Place<'a>) -> bool {
        !callee.locations.is_empty() && (self.is_wanted(callee) || self.is_wanted(place.function))
    }

    fn is_wanted(&self, function: &Function) -> bool {
        let only = self.only.as_ref();
        only.is_none_or(|only| only.contains(&std::ptr::from_ref(function)))
    }

    /// Writes an event that happens inside a function. Returns its number if
    /// it is only kept.
    fn add(&mut self, place: &Place<'a>, event: Event) -> Option<usize> {
        if place.function.locations.is_empty() || !self.is_wanted(place.function) {
            return None;
        }
        self.write(place, event.without_repetition())
    }

    fn write(&mut self, place: &Place<'a>, event: Event) -> Option<usize> {
        if self.is_over() {
            return None;
        }
        self.count += 1;
        let mut line = match (self.format, self.is_over()) {
            (Format::Text, false) => self.text_line(place, &event),
            (Format::Json, false) => self.json_line(place, &event),
            (Format::Text, true) => format!(
                "The {} here, after {} events. --trace-limit allows more.",
                match self.explainer {
                    Some(_) => "explanations stop",
                    None => "trace stops",
                },
                self.limit
            ),
            (Format::Json, true) => format!("{{\"event\":\"cut\",\"after\":{}}}", self.limit),
        };
        if let Some(explainer) = &mut self.explainer
            && !(self.count > self.limit)
        {
            return Some(explainer.record(line));
        }
        line.push('\n');
        // Nobody reads it any more, but the program has to go on.
        let _ = self.output.write_all(line.as_bytes());
        None
    }

    fn text_line(&self, place: &Place, event: &Event) -> String {
        let location = (place.function.location(place.position)).map_or(String::new(), |l| {
            format!("{}:{}", self.program.files[l.file], l.line)
        });
        let mut line = format!("{location:width$}", width = self.width);
        if place.task > 0 {
            write_to(&mut line, format_args!("task {}: ", place.task));
        }
        line.push_str(&"  ".repeat(place.depth.min(DEEPEST_INDENT)));
        let list = |arguments: &Arguments| {
            let each = arguments
                .iter()
                .map(|(name, value)| format!("{name} = {value}"));
            each.collect::<Vec<_>>().join(", ")
        };
        let comment = |from: &Option<Arc<str>>| match from {
            Some(from) => format!("  # {from}"),
            None => String::new(),
        };
        match event {
            Event::Call {
                function,
                arguments,
                is_tail,
            } => {
                let verb = if *is_tail { "call again" } else { "call" };
                write_to(
                    &mut line,
                    format_args!("{verb} {function}({})", list(arguments)),
                );
            }
            Event::Start {
                task,
                function,
                arguments,
            } => write_to(
                &mut line,
                format_args!("start task {task}: {function}({})", list(arguments)),
            ),
            Event::Return {
                value,
                from,
                is_kept,
            } => {
                line.push_str("return");
                if let Some(value) = value {
                    write_to(&mut line, format_args!(" {value}{}", comment(from)));
                }
                if *is_kept {
                    line.push_str("  # kept from an earlier call");
                }
            }
            Event::Branch { condition, result } => {
                write_to(&mut line, format_args!("{condition} is {result}"));
            }
            Event::Assign {
                variable,
                value,
                from,
            } => write_to(
                &mut line,
                format_args!("{variable} = {value}{}", comment(from)),
            ),
            Event::BuiltIn {
                name,
                arguments,
                result,
            } => {
                write_to(&mut line, format_args!("{name}({})", arguments.join(", ")));
                if let Some(result) = result {
                    write_to(&mut line, format_args!(" gives {result}"));
                }
            }
            Event::Error { message } => write_to(&mut line, format_args!("error: {message}")),
        }
        line
    }

    fn json_line(&self, place: &Place, event: &Event) -> String {
        let kind = match event {
            Event::Call { is_tail: false, .. } => "call",
            Event::Call { is_tail: true, .. } => "tailcall",
            Event::Start { .. } => "start",
            Event::Return { .. } => "return",
            Event::Branch { .. } => "branch",
            Event::Assign { .. } => "assign",
            Event::BuiltIn { .. } => "builtin",
            Event::Error { .. } => "error",
        };
        let mut line = format!("{{\"event\":\"{kind}\"");
        let mut text = |name: &str, value: &str| {
            write_to(&mut line, format_args!(",\"{name}\":"));
            write_string(&mut line, value);
        };
        if let Some(location) = place.function.location(place.position) {
            text("in", &place.function.name);
            text("file", &self.program.files[location.file]);
            write_to(&mut line, format_args!(",\"line\":{}", location.line));
        }
        write_to(
            &mut line,
            format_args!(",\"task\":{},\"depth\":{}", place.task, place.depth),
        );
        let mut text = |name: &str, value: &str| {
            write_to(&mut line, format_args!(",\"{name}\":"));
            write_string(&mut line, value);
        };
        let mut named_arguments = None;
        let mut started = None;
        let mut list = None;
        let mut flag = None;
        match event {
            Event::Call {
                function,
                arguments,
                ..
            } => {
                text("function", function);
                named_arguments = Some(arguments);
            }
            Event::Start {
                task,
                function,
                arguments,
            } => {
                text("function", function);
                started = Some(task);
                named_arguments = Some(arguments);
            }
            Event::Return {
                value,
                from,
                is_kept,
            } => {
                value.iter().for_each(|value| text("value", value));
                from.iter().for_each(|from| text("from", from));
                flag = is_kept.then_some(("kept", true));
            }
            Event::Branch { condition, result } => {
                text("condition", condition);
                flag = Some(("result", *result));
            }
            Event::Assign {
                variable,
                value,
                from,
            } => {
                text("variable", variable);
                text("value", value);
                from.iter().for_each(|from| text("from", from));
            }
            Event::BuiltIn {
                name,
                arguments,
                result,
            } => {
                text("function", name);
                result.iter().for_each(|result| text("result", result));
                list = Some(arguments);
            }
            Event::Error { message } => text("message", message),
        }
        if let Some(task) = started {
            write_to(&mut line, format_args!(",\"started\":{task}"));
        }
        if let Some((name, value)) = flag {
            write_to(&mut line, format_args!(",\"{name}\":{value}"));
        }
        if let Some(arguments) = named_arguments {
            line.push_str(",\"arguments\":{");
            for (index, (name, value)) in arguments.iter().enumerate() {
                if index > 0 {
                    line.push(',');
                }
                write_string(&mut line, name);
                line.push(':');
                write_string(&mut line, value);
            }
            line.push('}');
        }
        if let Some(arguments) = list {
            line.push_str(",\"arguments\":[");
            for (index, value) in arguments.iter().enumerate() {
                if index > 0 {
                    line.push(',');
                }
                write_string(&mut line, value);
            }
            line.push(']');
        }
        line.push('}');
        line
    }

    /// Where the value of this instruction comes from, as in the source.
    fn source_text(&mut self, place: &Place<'a>) -> Option<Arc<str>> {
        let text = match &place.function.code[place.position] {
            // The call before this has the same text and more.
            Op::Const(..) => return None,
            Op::Set(_, _, a) | Op::CellSet(_, a) | Op::ActiveSet(_, a) => {
                self.operand_text(place, a.register)
            }
            _ => self.expression(place.function, place.position),
        };
        Some(text)
    }

    fn operand_text(&mut self, place: &Place<'a>, register: Register) -> Arc<str> {
        let writer = Expressions {
            program: self.program,
            function: place.function,
        };
        let mut text = String::new();
        writer.operand(&mut text, register, place.position, 0);
        cut(&mut text);
        text.into()
    }

    /// The source of an instruction. Loops ask for the same ones many times.
    fn expression(&mut self, function: &'a Function, position: usize) -> Arc<str> {
        let writer = Expressions {
            program: self.program,
            function,
        };
        let known = self
            .expressions
            .entry((std::ptr::from_ref(function), position));
        let text = known.or_insert_with(|| {
            let mut text = String::new();
            writer.op(&mut text, position, 0);
            cut(&mut text);
            text.into()
        });
        text.clone()
    }
}

impl<'a> Place<'a> {
    /// The instruction that is running, or has just run.
    fn of(now: &Context<'a>) -> Place<'a> {
        Place {
            task: now.number,
            depth: now.callers.len(),
            function: now.frame.function,
            position: now.frame.position.saturating_sub(1),
        }
    }

    /// Whether `and` or `or` may still replace the value that a register just
    /// got.
    fn is_undecided(&self, register: Register) -> bool {
        let next = self.position + 1;
        matches!(self.function.code.get(next), Some(Op::JumpIf(_, a, _)) if *a == register)
            && self.function.are_in_one_statement(self.position, next)
    }

    /// The last instruction of this statement that writes a register.
    fn write_in_statement(&self, register: Register) -> Option<usize> {
        let position = self.function.last_write(register, self.position)?;
        let is_near = self.function.are_in_one_statement(position, self.position);
        is_near.then_some(position)
    }
}

impl Function {
    /// The name of a variable, and nothing for a register that holds something
    /// for the compiler. Variables with the same name get a number at the end.
    fn variable(&self, register: Register) -> Option<&str> {
        let name = self.details.registers.get(register as usize)?;
        let is_variable = !name.starts_with(|c: char| c.is_ascii_digit());
        is_variable.then(|| name.split('.').next().unwrap_or(name))
    }

    fn are_in_one_statement(&self, a: usize, b: usize) -> bool {
        let start = |position| self.location(position).map(|l| l.start);
        start(a) == start(b)
    }

    /// The closest instruction before this one that writes a register.
    fn last_write(&self, register: Register, before: usize) -> Option<usize> {
        let mut positions = (0..before).rev();
        positions.find(|&position| self.code[position].destination() == Some(register))
    }

    /// Whether a jump leads to one of the instructions after `from`, up to
    /// `to`. Then there are several ways to get there.
    fn is_joined_between(&self, from: usize, to: usize) -> bool {
        let mut targets = self.code.iter().filter_map(Op::jump_target);
        targets.any(|target| from < target && target <= to)
    }
}

/// Puts instructions together again to what they were in the source.
struct Expressions<'a> {
    program: &'a Program,
    function: &'a Function,
}

impl Expressions<'_> {
    /// Writes what a register holds when the instruction at `at` reads it.
    fn operand(&self, text: &mut String, register: Register, at: usize, depth: usize) {
        if let Some(name) = self.function.variable(register) {
            return text.push_str(name);
        }
        match self.function.last_write(register, at) {
            Some(position) if !self.function.is_joined_between(position, at) => {
                let needs_parentheses = depth > 0
                    && matches!(
                        self.function.code[position],
                        Op::Arithmetic(..)
                            | Op::Compare(..)
                            | Op::Equal(..)
                            | Op::NotEqual(..)
                            | Op::Xor(..)
                            | Op::Concat(..)
                            | Op::Is(..)
                    );
                if needs_parentheses {
                    text.push('(');
                }
                self.op(text, position, depth);
                if needs_parentheses {
                    text.push(')');
                }
            }
            _ => text.push_str(CUT),
        }
    }

    /// Writes what the instruction at a position computes.
    fn op(&self, text: &mut String, position: usize, depth: usize) {
        if depth > DEEPEST_EXPRESSION || text.len() > LONGEST_TEXT {
            return text.push_str(CUT);
        }
        let inner = depth + 1;
        let operand = |text: &mut String, a: Register| self.operand(text, a, position, inner);
        // Between commas, nothing needs parentheses. Something is written at
        // each level, so the length is limit enough.
        let alone = |text: &mut String, a: Register| self.operand(text, a, position, 0);
        let list = |text: &mut String, registers: Vec<Register>| {
            for (index, register) in registers.into_iter().enumerate() {
                if index > 0 {
                    text.push_str(", ");
                }
                alone(text, register);
            }
        };
        let binary = |text: &mut String, a: Register, sign: &str, b: Register| {
            operand(text, a);
            write_to(text, format_args!(" {sign} "));
            operand(text, b);
        };
        let name = |function: usize| &*self.program.functions[function].name;
        match &self.function.code[position] {
            Op::Const(_, value) => write_value(text, value),
            Op::Copy(_, a) | Op::Check(_, a, _) | Op::Active(_, a) | Op::Cell(_, Some(a)) => {
                self.operand(text, a.register, position, depth);
            }
            Op::Text(_, a) | Op::CellGet(_, a) | Op::ActiveGet(_, a) => {
                self.operand(text, *a, position, depth);
            }
            Op::LoadGlobal(_, global) => text.push_str(&self.program.globals[*global]),
            Op::Arithmetic(operation, _, a, b) => {
                let sign = match operation {
                    Arithmetic::Add => "+",
                    Arithmetic::Sub => "-",
                    Arithmetic::Mul => "*",
                    Arithmetic::Div => "/",
                    Arithmetic::Mod => "%",
                    Arithmetic::Pow => "^",
                };
                binary(text, *a, sign, *b);
            }
            Op::Compare(comparison, _, a, b) => {
                let sign = match comparison {
                    Comparison::Lt => "<",
                    Comparison::Le => "<=",
                    Comparison::Gt => ">",
                    Comparison::Ge => ">=",
                    Comparison::Eq => "==",
                };
                binary(text, *a, sign, *b);
            }
            Op::Equal(_, a, b) => binary(text, *a, "==", *b),
            Op::NotEqual(_, a, b) => binary(text, *a, "!=", *b),
            Op::Xor(_, a, b) => binary(text, *a, "xor", *b),
            Op::Negate(_, a) => {
                text.push('-');
                operand(text, *a);
            }
            Op::Not(_, a) => {
                text.push('!');
                operand(text, *a);
            }
            Op::Concat(_, parts) => {
                for (index, part) in parts.iter().enumerate() {
                    if index > 0 {
                        text.push_str(" + ");
                    }
                    operand(text, *part);
                }
            }
            Op::Call(_, function, arguments) => {
                write_to(text, format_args!("{}(", name(*function)));
                list(text, arguments.iter().map(|a| a.register).collect());
                text.push(')');
            }
            Op::CallValue(_, function, arguments) => {
                operand(text, *function);
                text.push('(');
                list(text, arguments.iter().map(|a| a.register).collect());
                text.push(')');
            }
            Op::Spawn(_, function, arguments) => {
                write_to(text, format_args!("async {}(", name(*function)));
                list(text, arguments.iter().map(|a| a.register).collect());
                text.push(')');
            }
            Op::SpawnValue(_, function, arguments) => {
                text.push_str("async ");
                operand(text, *function);
                text.push('(');
                list(text, arguments.iter().map(|a| a.register).collect());
                text.push(')');
            }
            Op::Wait(_, task) => {
                // Caja has no word for waiting for a stream.
                let made = self.function.last_write(*task, position);
                if !made.is_some_and(|at| matches!(self.function.code[at], Op::Stream(..))) {
                    text.push_str("unwrap ");
                }
                operand(text, *task);
            }
            Op::Stream(_, items, stages) => {
                operand(text, items.register);
                for (function, is_safe) in stages {
                    text.push_str(if *is_safe { " ?>> " } else { " |>> " });
                    operand(text, *function);
                }
            }
            Op::Closure(_, function, _) => text.push_str(name(*function)),
            Op::React(_, function, sources) => {
                operand(text, *function);
                text.push('(');
                for (index, source) in sources.iter().enumerate() {
                    text.push_str(if index > 0 { ", react " } else { "react " });
                    operand(text, *source);
                }
                text.push(')');
            }
            Op::Native(_, _, arguments) => {
                write_to(text, format_args!("{}(", self.name(position)));
                list(text, arguments.iter().map(|a| a.register).collect());
                text.push(')');
            }
            Op::System(_, _, arguments) => {
                write_to(text, format_args!("{}(", self.name(position)));
                list(text, arguments.to_vec());
                text.push(')');
            }
            Op::Array(_, items) => {
                text.push('[');
                list(text, items.iter().map(|a| a.register).collect());
                text.push(']');
            }
            Op::Map(_, pairs) => {
                text.push('{');
                for (index, (key, value)) in pairs.iter().enumerate() {
                    if index > 0 {
                        text.push_str(", ");
                    }
                    alone(text, key.register);
                    text.push_str(": ");
                    alone(text, value.register);
                }
                text.push('}');
            }
            Op::Struct(_, ty, fields) => {
                write_to(text, format_args!("{} {{", ty.name));
                for (index, (name, value)) in ty.fields.iter().zip(fields).enumerate() {
                    text.push_str(if index > 0 { ", " } else { " " });
                    write_to(text, format_args!("{name}: "));
                    alone(text, value.register);
                }
                text.push_str(" }");
            }
            Op::Get(_, root, steps) => {
                operand(text, *root);
                for (index, step) in steps.iter().enumerate() {
                    match step {
                        // Only the value would tell its name.
                        Step::Field(_) => {
                            match self.function.details.fields.get(&(position, index)) {
                                Some(name) => write_to(text, format_args!(".{name}")),
                                None => text.push_str(CUT),
                            }
                        }
                        Step::Item(register) => {
                            text.push('[');
                            self.operand(text, *register, position, 0);
                            text.push(']');
                        }
                    }
                }
            }
            Op::Is(_, a, _) => {
                operand(text, *a);
                text.push_str(" is ");
                text.push_str(self.name(position));
            }
            _ => text.push_str(CUT),
        }
    }

    /// The built-in that an instruction calls, or the type that it tests.
    fn name(&self, position: usize) -> &str {
        let name = self.function.details.names.get(&position);
        name.map_or(CUT, |name| name)
    }
}

/// The parameters of a function with the values they get. What it captured
/// comes after them.
fn named<'v>(function: &Function, given: impl Iterator<Item = &'v Value>) -> Arguments {
    let names = (0..function.parameters as Register).map(|register| {
        let name = function.variable(register).unwrap_or(CUT);
        Arc::from(name)
    });
    names.zip(given.map(value_text)).collect()
}

fn register_of<'c>(now: &'c Context, register: Register) -> &'c Value {
    &now.registers[now.frame.base + register as usize]
}

/// Adds a path to the name of a variable, and returns the value that is there.
fn path_text(now: &Context, root: Register, steps: &[Step], path: &mut String) -> String {
    let root = register_of(now, root);
    let cell = match root {
        Value::Cell(cell) => Some(cell.value.borrow()),
        _ => None,
    };
    let mut value = Some(cell.as_deref().unwrap_or(root));
    for step in steps {
        value = match (value, *step) {
            (Some(Value::Struct(inner)), Step::Field(index)) => {
                write_to(path, format_args!(".{}", inner.ty.fields[index]));
                Some(&inner.fields[index])
            }
            (Some(inner), Step::Item(index)) => {
                let index = register_of(now, index);
                write_to(path, format_args!("[{}]", value_text(index)));
                match inner {
                    Value::Array(array) => match index {
                        Value::Number(number) => (crate::builtins::position(*number).ok())
                            .and_then(|index| array.items.get(index)),
                        _ => None,
                    },
                    Value::Map(map) => {
                        (crate::builtins::map_key(index).ok()).and_then(|key| map.entries.get(&key))
                    }
                    _ => None,
                }
            }
            _ => None,
        };
    }
    value.map_or(CUT.to_string(), value_text)
}

/// The text of a value, as in Caja's source where that exists. It is cut if it
/// is long, so its size doesn't matter.
fn value_text(value: &Value) -> String {
    let mut text = String::new();
    write_value(&mut text, value);
    cut(&mut text);
    text
}

fn cut(text: &mut String) {
    if text.len() > LONGEST_TEXT {
        let end = text.floor_char_boundary(LONGEST_TEXT);
        text.truncate(end);
        text.push_str(CUT);
    }
}

/// It stops soon after the longest text, so it can't recurse deeper than that.
fn write_value(text: &mut String, value: &Value) {
    if text.len() > LONGEST_TEXT {
        return;
    }
    let short = |string: &str| -> usize { string.floor_char_boundary(LONGEST_TEXT + 1) };
    match value {
        Value::String(string) => write_string(text, &string[..short(string)]),
        Value::Array(array) => {
            text.push('[');
            for (index, item) in array.items.iter().take(LONGEST_TEXT).enumerate() {
                if index > 0 {
                    text.push_str(", ");
                }
                write_value(text, item);
            }
            text.push(']');
        }
        Value::Map(map) => {
            text.push('{');
            for (index, (key, item)) in map.entries.iter().take(LONGEST_TEXT).enumerate() {
                if index > 0 {
                    text.push_str(", ");
                }
                match key {
                    Key::Number(number) => write_to(text, format_args!("{number}")),
                    Key::String(string) => write_string(text, &string[..short(string)]),
                }
                text.push_str(": ");
                write_value(text, item);
            }
            text.push('}');
        }
        Value::Struct(value) => {
            write_to(text, format_args!("{} {{", value.ty.name));
            for (index, (name, item)) in value.ty.fields.iter().zip(&value.fields).enumerate() {
                text.push_str(if index > 0 { ", " } else { " " });
                write_to(text, format_args!("{name}: "));
                write_value(text, item);
            }
            text.push_str(" }");
        }
        Value::Cell(cell) => write_value(text, &cell.value.borrow()),
        Value::Active(active) => write_value(text, &active.value.borrow()),
        value => write_to(text, format_args!("{value}")),
    }
}

/// Writing to a text can't fail.
fn write_to(text: &mut String, arguments: std::fmt::Arguments) {
    let _ = text.write_fmt(arguments);
}
