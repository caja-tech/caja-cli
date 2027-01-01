//! Finds out why a program has a result, for `--explain`. Section 15 of
//! `docs/runtime/IL.md` says what counts as a cause.
//!
//! Next to each value that a program can read, this keeps the events that led
//! to it. The tracer makes the events. An instruction starts with the causes of
//! what it reads and of the last decision, each event it reports takes their
//! place, and what remains belongs to the value it writes.

use std::collections::{HashMap, HashSet};
use std::sync::Arc;

use crate::memory::Memory;
use crate::program::{Function, Op, Program, Register, SystemCall};
use crate::scheduler::{Context, Role};
use crate::value::{Cell, Value};

/// Events by number, in order.
type Causes = Arc<[u32]>;

/// How many events an explanation shows. The last ones are the closest to the
/// result.
const LONGEST_EXPLANATION: usize = 100;
/// More causes than this become one, which stands for all of them. Otherwise a
/// value that goes from call to call would copy a longer list each time.
const MOST_CAUSES: usize = 8;

pub struct Explainer<'a> {
    program: &'a Program,
    events: Vec<Event>,
    /// The causes of what the running instruction does.
    flow: Causes,
    tasks: HashMap<u64, Task>,
    globals: HashMap<usize, Causes>,
    /// By address. A new variable at the same one replaces the old.
    cells: HashMap<*const Cell, Causes>,
    /// Reactive variables, by their order of creation.
    actives: HashMap<u64, Causes>,
    /// Shared values that have changed, by address.
    shared: HashMap<*const Memory, Causes>,
    /// For the derived ones, their function and its arguments.
    derived: HashMap<u64, (Causes, Vec<Causes>)>,
    /// What tasks gave or why they failed, by the number of the task.
    results: HashMap<u64, Causes>,
    streams: HashMap<u64, Stream>,
    /// Results that memo functions gave.
    memos: Vec<Causes>,
    joins: HashMap<*const Function, Arc<HashMap<usize, Join>>>,
}

struct Event {
    /// Empty if it only stands for its causes.
    line: String,
    causes: Causes,
}

/// What this knows about a running task.
struct Task {
    /// As in the context of the task.
    registers: Vec<Causes>,
    calls: Vec<Call>,
    /// The call that begins with the next instruction.
    next: Option<NextCall>,
    /// The flow of an instruction that waits.
    waiting: Causes,
}

struct Call {
    /// Why it runs.
    reason: Causes,
    /// The decisions that the code at this place depends on, last one last.
    decisions: Vec<Decision>,
}

struct Decision {
    causes: Causes,
    /// Where it was made.
    position: usize,
    /// Where it stops to matter, if that is in the same function.
    join: Option<usize>,
}

struct NextCall {
    reason: Causes,
    arguments: Vec<Causes>,
    captures: Causes,
}

/// Where the two ways of a branch meet again, and what changes on the way.
struct Join {
    position: Option<usize>,
    registers: Vec<Register>,
    /// Registers whose variables change.
    variables: Vec<Register>,
    globals: Vec<usize>,
}

struct Stream {
    items: Causes,
    /// For each stage, its function and the last result.
    stages: Vec<(Causes, Causes)>,
    output: Vec<u32>,
}

impl<'a> Explainer<'a> {
    pub fn new(program: &'a Program) -> Explainer<'a> {
        Explainer {
            program,
            events: Vec::new(),
            flow: none(),
            tasks: HashMap::new(),
            globals: HashMap::new(),
            cells: HashMap::new(),
            actives: HashMap::new(),
            shared: HashMap::new(),
            derived: HashMap::new(),
            results: HashMap::new(),
            streams: HashMap::new(),
            memos: Vec::new(),
            joins: HashMap::new(),
        }
    }

    /// Adds an event with the current causes. It becomes the only one of what
    /// comes next. Returns its number.
    pub fn record(&mut self, line: String) -> usize {
        let number = self.events.len();
        let causes = std::mem::replace(&mut self.flow, Arc::new([number as u32]));
        self.events.push(Event { line, causes });
        number
    }

    pub fn line(&self, event: usize) -> &str {
        &self.events[event].line
    }

    /// Everything that led to an event, in the order in which it happened, and
    /// how many earlier events are left out.
    pub fn explain(&self, event: usize) -> (Vec<&str>, usize) {
        let mut found = HashSet::new();
        let mut rest = self.events[event].causes.to_vec();
        while let Some(cause) = rest.pop() {
            if found.insert(cause) {
                rest.extend_from_slice(&self.events[cause as usize].causes);
            }
        }
        found.retain(|&cause| !self.events[cause as usize].line.is_empty());
        let mut found: Vec<_> = found.into_iter().collect();
        found.sort_unstable();
        let left_out = found.len().saturating_sub(LONGEST_EXPLANATION);
        let lines = found[left_out..].iter();
        let lines = lines.map(|&cause| &*self.events[cause as usize].line);
        (lines.collect(), left_out)
    }

    /// Called before the tracer looks at an instruction.
    pub fn before(&mut self, now: &Context<'a>, op: &Op) {
        self.follow_calls(now);
        self.leave_branches(now);
        let reason = self.reason(now);
        let position = now.frame.position - 1;
        let reads = |explainer: &Self| {
            let registers = now.frame.function.details.reads(position).iter();
            let causes = registers.map(|&register| explainer.causes(now, register));
            join(causes.chain([reason.clone()]))
        };
        self.flow = match op {
            Op::Call(_, _, arguments) | Op::TailCall(_, arguments) => {
                let arguments = arguments.iter().map(|a| self.causes(now, a.register));
                let arguments = arguments.collect();
                self.prepare(now, arguments, none());
                reason
            }
            Op::CallValue(_, function, arguments) => {
                let arguments = arguments.iter().map(|a| self.causes(now, a.register));
                let arguments = arguments.collect();
                let function = self.causes(now, *function);
                self.prepare(now, arguments, function.clone());
                join([reason, function])
            }
            // The old value of the variable doesn't matter.
            Op::CellSet(_, a) | Op::ActiveSet(_, a) => join([reason, self.causes(now, a.register)]),
            Op::LoadGlobal(_, global) => {
                let value = self.globals.get(global).cloned();
                join([reason, value.unwrap_or_else(none)])
            }
            Op::Wait(_, task) => {
                let result = match value_of(now, *task) {
                    Value::Task(task) => self.result(task.number),
                    _ => None,
                };
                join([reason, result.unwrap_or_else(|| self.causes(now, *task))])
            }
            Op::System(_, SystemCall::ReadShared, arguments) => {
                join([reason, self.shared_value(now, arguments[0])])
            }
            // Like that of a variable, the old value doesn't matter.
            Op::System(_, SystemCall::EndUpdate, arguments) => {
                join([reason, self.causes(now, arguments[1])])
            }
            _ => reads(self),
        };
        if self.flow.len() > MOST_CAUSES {
            self.record(String::new());
        }
    }

    /// Why a shared value is what it is.
    fn shared_value(&mut self, now: &Context<'a>, register: Register) -> Causes {
        let known = self.shared.get(&memory_of(now, register)).cloned();
        known.unwrap_or_else(|| self.causes(now, register))
    }

    /// Called after the tracer has reported what an instruction needed.
    pub fn reported(&mut self, now: &Context<'a>, op: &Op) {
        let flow = self.flow.clone();
        match op {
            Op::Call(..) | Op::CallValue(..) | Op::TailCall(..) => self.called(now),
            Op::StoreGlobal(global, _) => {
                self.globals.insert(*global, flow);
            }
            Op::System(_, SystemCall::EndUpdate, arguments) => {
                self.shared.insert(memory_of(now, arguments[0]), flow);
            }
            Op::System(_, call, _) if call.may_wait() => self.task(now).waiting = flow,
            Op::Return(_) if now.callers.is_empty() => {
                self.finish(&now.role, flow);
                self.tasks.remove(&now.number);
            }
            _ => {}
        }
    }

    /// Called when a branch has been reported, or could have been.
    pub fn decided(&mut self, now: &Context<'a>) {
        let position = now.frame.position - 1;
        let joins = self.joins(now.frame.function);
        let decision = Decision {
            causes: self.flow.clone(),
            position,
            join: joins.get(&position).and_then(|join| join.position),
        };
        if let Some(call) = self.task(now).calls.last_mut() {
            call.decisions.push(decision);
        }
    }

    /// Called when a register has a new value, after its events.
    pub fn wrote(&mut self, now: &Context<'a>, register: Register) {
        let index = now.frame.base + register as usize;
        let flow = self.flow.clone();
        let registers = &mut self.task(now).registers;
        if registers.len() <= index {
            registers.resize(index + 1, none());
        }
        registers[index] = flow;
    }

    /// The same for a variable that a register holds, or is.
    pub fn changed(&mut self, now: &Context<'a>, register: Register) {
        let flow = self.flow.clone();
        match value_of(now, register) {
            Value::Cell(cell) => {
                self.cells.insert(Arc::as_ptr(cell), flow);
            }
            Value::Active(active) => {
                self.actives.insert(active.order, flow);
            }
            _ => self.wrote(now, register),
        }
    }

    /// Called after an instruction and its events.
    pub fn after(&mut self, now: &Context<'a>, op: &Op) {
        if now.frame.position == 0 {
            // A call has only begun.
            return;
        }
        // After a return, it is the call that gets its result.
        let op = match op {
            Op::Return(_) => &now.frame.function.code[now.frame.position - 1],
            op => op,
        };
        match op {
            Op::React(d, function, sources) => {
                let arguments = sources.iter().map(|s| self.causes(now, *s)).collect();
                let function = self.causes(now, *function);
                if let Value::Active(active) = value_of(now, *d) {
                    self.derived.insert(active.order, (function, arguments));
                }
                self.changed(now, *d);
            }
            Op::Active(d, _) | Op::Cell(d, _) | Op::CellSet(d, _) | Op::Set(d, ..) => {
                self.changed(now, *d);
            }
            op => {
                if let Some(d) = op.destination() {
                    self.wrote(now, d);
                }
            }
        }
    }

    /// Called when a task goes on. Its last instruction may have waited.
    pub fn resumed(&mut self, now: &Context<'a>) {
        self.flow = self.task(now).waiting.clone();
        let op = &now.frame.function.code[now.frame.position - 1];
        if let Op::System(_, SystemCall::StartUpdate, arguments) = op {
            // Others may have changed it since.
            let value = self.shared_value(now, arguments[0]);
            self.flow = join([self.flow.clone(), value]);
        }
    }

    /// Called before the call that computes a derived variable. That is the
    /// one with this number, or the new one of a `react`.
    pub fn reaction(&mut self, now: &Context<'a>, variable: Option<u64>) {
        let known = variable.and_then(|order| self.derived.get(&order).cloned());
        let (function, arguments) =
            known.unwrap_or_else(|| match &now.frame.function.code[now.frame.position - 1] {
                Op::React(_, function, sources) => (
                    self.causes(now, *function),
                    sources.iter().map(|s| self.causes(now, *s)).collect(),
                ),
                _ => (none(), Vec::new()),
            });
        let reason = self.reason(now);
        self.flow = join(arguments.iter().cloned().chain([function.clone(), reason]));
        self.prepare(now, arguments, function);
    }

    /// Called when the event of a call has been reported, or could have been.
    pub fn called(&mut self, now: &Context<'a>) {
        let flow = self.flow.clone();
        if let Some(next) = &mut self.task(now).next {
            next.reason = flow;
        }
    }

    /// Called when a reactive variable has a new value. It becomes the argument
    /// with this number of each of these others.
    pub fn updated(&mut self, variable: u64, dependents: impl Iterator<Item = (u64, usize)>) {
        self.actives.insert(variable, self.flow.clone());
        for (dependent, argument) in dependents {
            if let Some((_, arguments)) = self.derived.get_mut(&dependent)
                && let Some(causes) = arguments.get_mut(argument)
            {
                *causes = self.flow.clone();
            }
        }
    }

    /// Keeps the causes of a memo function's result. Returns their number,
    /// which is never 0.
    pub fn remember(&mut self) -> usize {
        self.memos.push(self.flow.clone());
        self.memos.len()
    }

    /// Called when a memo function gives a result again, before that event.
    pub fn kept(&mut self, now: &Context<'a>, memo: usize) {
        self.task(now).next = None;
        if let Some(causes) = memo.checked_sub(1).and_then(|index| self.memos.get(index)) {
            self.flow = join([self.flow.clone(), causes.clone()]);
        }
    }

    /// Called before the event of a new task. Returns the current causes, to
    /// give back to `began`.
    pub fn starting(&mut self, now: &Context<'a>, new: &Context<'a>) -> Causes {
        let before = self.flow.clone();
        match &new.role {
            Role::Stage(stream, stage) => {
                let number = stream.task.number;
                if !self.streams.contains_key(&number) {
                    let known = self.new_stream(now);
                    self.streams.insert(number, known);
                }
                let known = &self.streams[&number];
                self.flow = join([known.stages[*stage].0.clone(), known.input(*stage)]);
            }
            Role::Request(_) => self.flow = none(),
            _ => {}
        }
        before
    }

    /// Called after the event of a new task.
    pub fn began(&mut self, now: &Context<'a>, new: &Context<'a>, before: Causes) {
        let parameters = new.frame.function.parameters;
        let registers = match &new.role {
            Role::Stage(stream, stage) => {
                let known = &self.streams[&stream.task.number];
                let mut registers = vec![known.input(*stage); parameters];
                registers.resize(new.registers.len(), known.stages[*stage].0.clone());
                registers
            }
            Role::Request(_) => Vec::new(),
            _ => match &now.frame.function.code[now.frame.position.saturating_sub(1)] {
                Op::Spawn(_, _, arguments) => {
                    let arguments = arguments.iter().map(|a| self.causes(now, a.register));
                    arguments.collect()
                }
                Op::SpawnValue(_, function, arguments) => {
                    let arguments = arguments.iter().map(|a| self.causes(now, a.register));
                    let mut registers: Vec<_> = arguments.collect();
                    registers.resize(new.registers.len(), self.causes(now, *function));
                    registers
                }
                _ => Vec::new(),
            },
        };
        let mut task = Task::new(self.flow.clone());
        task.registers = registers;
        self.tasks.insert(new.number, task);
        if matches!(new.role, Role::Stage(..)) {
            // The running task has nothing to do with it.
            self.flow = before;
        }
    }

    /// Called after the event of a failure, which ends the task.
    pub fn failed(&mut self, now: &Context<'a>) {
        let flow = self.flow.clone();
        match &now.role {
            Role::Stage(stream, _) => {
                self.results.insert(stream.task.number, flow);
            }
            role => self.finish(role, flow),
        }
        self.tasks.remove(&now.number);
    }

    fn finish(&mut self, role: &Role, result: Causes) {
        match role {
            Role::Task(task) => {
                self.results.insert(task.number, result);
            }
            Role::Stage(stream, stage) => {
                let Some(known) = self.streams.get_mut(&stream.task.number) else {
                    return;
                };
                if stage + 1 == known.stages.len() {
                    known.output.extend_from_slice(&result);
                }
                known.stages[*stage].1 = result;
            }
            Role::Main | Role::Request(_) => {}
        }
    }

    /// The causes of what a task gave, if it has ended.
    fn result(&self, task: u64) -> Option<Causes> {
        let known = self.results.get(&task).cloned();
        known.or_else(|| {
            let stream = self.streams.get(&task)?;
            let mut output = stream.output.clone();
            output.extend_from_slice(&stream.items);
            output.sort_unstable();
            output.dedup();
            Some(output.into())
        })
    }

    fn new_stream(&mut self, now: &Context<'a>) -> Stream {
        let op = &now.frame.function.code[now.frame.position - 1];
        let Op::Stream(_, items, stages) = op else {
            unreachable!("only this instruction makes a stream");
        };
        let stages = stages.iter();
        Stream {
            items: join([self.causes(now, items.register), self.reason(now)]),
            stages: stages
                .map(|(function, _)| (self.causes(now, *function), none()))
                .collect(),
            output: Vec::new(),
        }
    }

    fn task(&mut self, now: &Context<'a>) -> &mut Task {
        let new = || Task::new(none());
        self.tasks.entry(now.number).or_insert_with(new)
    }

    fn prepare(&mut self, now: &Context<'a>, arguments: Vec<Causes>, captures: Causes) {
        self.task(now).next = Some(NextCall {
            reason: none(),
            arguments,
            captures,
        });
    }

    /// Takes over the calls that have begun or ended.
    fn follow_calls(&mut self, now: &Context<'a>) {
        let base = now.frame.base;
        let function = now.frame.function;
        let task = self.task(now);
        if let Some(next) = task.next.take() {
            // One at the same depth has ended without another instruction in
            // between, such as the caller of a tail call.
            task.calls.truncate(now.callers.len());
            task.registers.resize(base, none());
            task.registers.extend(next.arguments);
            let count = base + function.register_count;
            task.registers.resize(count, next.captures);
            task.calls.push(Call {
                reason: next.reason,
                decisions: Vec::new(),
            });
        }
        task.calls.truncate(now.callers.len() + 1);
    }

    /// Ends the decisions that make no difference from here on. What could
    /// have changed in between depends on them all the same.
    fn leave_branches(&mut self, now: &Context<'a>) {
        let position = now.frame.position - 1;
        loop {
            let Some(call) = self.task(now).calls.last_mut() else {
                return;
            };
            let is_over = |decision: &mut Decision| decision.join == Some(position);
            let Some(decision) = call.decisions.pop_if(is_over) else {
                return;
            };
            let joins = self.joins(now.frame.function);
            let join_ = &joins[&decision.position];
            for &register in &join_.registers {
                self.flow = join([self.own_causes(now, register), decision.causes.clone()]);
                self.wrote(now, register);
            }
            for &register in &join_.variables {
                self.flow = join([self.causes(now, register), decision.causes.clone()]);
                self.changed(now, register);
            }
            for &global in &join_.globals {
                let causes = self.globals.entry(global).or_insert_with(none);
                *causes = join([causes.clone(), decision.causes.clone()]);
            }
        }
    }

    /// Why the running instruction runs at all.
    fn reason(&mut self, now: &Context<'a>) -> Causes {
        let Some(call) = self.task(now).calls.last() else {
            return none();
        };
        let decision = call.decisions.last();
        decision.map_or(&call.reason, |d| &d.causes).clone()
    }

    /// The causes of what a register stands for.
    fn causes(&self, now: &Context<'a>, register: Register) -> Causes {
        let known = match value_of(now, register) {
            Value::Cell(cell) => self.cells.get(&Arc::as_ptr(cell)).cloned(),
            Value::Active(active) => self.actives.get(&active.order).cloned(),
            _ => return self.own_causes(now, register),
        };
        known.unwrap_or_else(none)
    }

    fn own_causes(&self, now: &Context<'a>, register: Register) -> Causes {
        let index = now.frame.base + register as usize;
        let task = self.tasks.get(&now.number);
        let known = task.and_then(|task| task.registers.get(index));
        known.cloned().unwrap_or_else(none)
    }

    fn joins(&mut self, function: &'a Function) -> Arc<HashMap<usize, Join>> {
        debug_assert!(
            self.program
                .functions
                .iter()
                .any(|known| std::ptr::eq(known, function))
        );
        let known = self.joins.entry(std::ptr::from_ref(function));
        known
            .or_insert_with(|| Arc::new(find_joins(&function.code)))
            .clone()
    }
}

impl Task {
    fn new(reason: Causes) -> Task {
        Task {
            registers: Vec::new(),
            calls: vec![Call {
                reason,
                decisions: Vec::new(),
            }],
            next: None,
            waiting: none(),
        }
    }
}

impl Stream {
    /// The causes of what a stage takes. The one before can't go on until
    /// this has its result.
    fn input(&self, stage: usize) -> Causes {
        match stage.checked_sub(1) {
            Some(before) => self.stages[before].1.clone(),
            None => self.items.clone(),
        }
    }
}

fn none() -> Causes {
    Arc::new([])
}

fn join(all: impl IntoIterator<Item = Causes>) -> Causes {
    let mut joined = none();
    for causes in all {
        if joined.is_empty() {
            joined = causes;
        } else if !causes.is_empty() && *causes != *joined {
            let mut both = [&*joined, &*causes].concat();
            both.sort_unstable();
            both.dedup();
            joined = both.into();
        }
    }
    joined
}

/// Where the shared value is that a register holds.
fn memory_of(now: &Context, register: Register) -> *const Memory {
    let Value::Shared(memory) = value_of(now, register) else {
        unreachable!("the verifier checks the type of every operand");
    };
    Arc::as_ptr(memory)
}

fn value_of<'c>(now: &'c Context, register: Register) -> &'c Value {
    &now.registers[now.frame.base + register as usize]
}

/// Finds for each branch where its two ways meet again: the first instruction
/// that every way from there to the end of the function goes through.
fn find_joins(code: &[Op]) -> HashMap<usize, Join> {
    let end = code.len();
    let is_backward =
        |(position, op): (usize, &Op)| op.jump_target().is_some_and(|t| t <= position);
    // The compiler only jumps forward. Otherwise, every decision matters until
    // the function ends.
    let has_loops = code.iter().enumerate().any(is_backward);
    // For each instruction, the next one that every way goes through.
    let mut next = vec![end; end + 1];
    let mut joins = HashMap::new();
    for (position, op) in code.iter().enumerate().rev() {
        next[position] = match op {
            Op::Jump(target) => *target,
            Op::Return(_) | Op::Trap(_) | Op::TailCall(..) => end,
            Op::JumpIf(_, _, target) | Op::JumpIfNil(_, target) if !has_loops => {
                let (mut one, mut other) = (position + 1, *target);
                while one != other {
                    if one < other {
                        one = next[one];
                    } else {
                        other = next[other];
                    }
                }
                one
            }
            Op::JumpIf(..) | Op::JumpIfNil(..) => end,
            _ => position + 1,
        };
        if matches!(op, Op::JumpIf(..) | Op::JumpIfNil(..)) {
            joins.insert(position, Join::new(code, position, next[position]));
        }
    }
    joins
}

impl Join {
    fn new(code: &[Op], branch: usize, position: usize) -> Join {
        let mut join = Join {
            position: (position < code.len()).then_some(position),
            registers: Vec::new(),
            variables: Vec::new(),
            globals: Vec::new(),
        };
        if join.position.is_none() {
            return join;
        }
        for op in &code[branch + 1..position] {
            match op {
                Op::Set(variable, ..) | Op::CellSet(variable, _) | Op::ActiveSet(variable, _) => {
                    join.variables.push(*variable);
                }
                Op::StoreGlobal(global, _) => join.globals.push(*global),
                op => join.registers.extend(op.destination()),
            }
        }
        join
    }
}
