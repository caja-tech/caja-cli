//! Lets other threads compute what the tasks of a program compute, without
//! anybody being able to tell.
//!
//! The scheduler alone decides the order, as if there was only one thread. A
//! task runs there until its turn is over. If it only computes, a helper then
//! goes on with a copy of it, as fast as it can. Whenever it would be the
//! task's turn, the scheduler looks what the helper has done in that turn, and
//! waits for it if necessary.
//!
//! The scheduler keeps the task as it was. If the helper meets anything that
//! isn't plain, such as an error, the scheduler runs the task itself.

use std::collections::VecDeque;
use std::sync::{Arc, Condvar, Mutex, MutexGuard, PoisonError};
use std::thread::{Builder, JoinHandle};

use crate::interpreter::{self, Destination, Frame, Limits};
use crate::parcel::{Packer, Parcel, Place};
use crate::program::{Op, Program, Register};
use crate::scheduler::Context;
use crate::value::Value;
use crate::verify;
use crate::workers::{ExitOnPanic, Threads};

/// How many values it may take to copy a task, for each turn it has had. They
/// take less time than the turns did, so little is lost if the task ends soon.
const VALUES_PER_TURN: usize = 5_000;

/// The copy of a task, and how far a helper is with it.
pub struct Errand {
    work: Work,
    progress: Mutex<Progress>,
    changed: Condvar,
}

/// A task that is in the middle of something.
struct Work {
    parcel: Parcel,
    registers: Vec<Place>,
    /// The running call comes last.
    calls: Vec<Call>,
    /// The variables that it can read, by position.
    globals: Vec<(usize, Place)>,
}

struct Call {
    function: usize,
    position: usize,
    base: usize,
    /// The caller's register for the result.
    destination: Option<Register>,
}

#[derive(Default)]
struct Progress {
    is_begun: bool,
    /// What it used at the end of each full turn.
    turns: Vec<Size>,
    end: Option<End>,
    /// Nobody will ask for it any more.
    is_unwanted: bool,
}

/// How much of the program's limits a task uses.
#[derive(Clone, Copy)]
pub struct Size {
    pub frames: usize,
    pub registers: usize,
}

enum End {
    /// The jumps and calls since the last full turn, and the result.
    Done(u64, Option<(Parcel, Place)>),
    /// It has to be done on the first thread.
    Lost,
}

/// What a helper did in a task's next turn.
pub enum Turn {
    Full,
    Last(u64, Option<Value>),
    /// The task has to have this many turns again.
    Again(usize),
}

/// What the scheduler has of a task that a helper goes on with.
pub struct Away {
    errand: Arc<Errand>,
    /// The turns that the task has had since.
    turns: usize,
    pub size: Size,
}

impl Away {
    /// Waits for the task's next turn.
    pub fn next(&mut self, program: &Program) -> Turn {
        let mut progress = self.errand.progress();
        if !progress.is_begun {
            // No helper had time, so this thread is faster.
            return Turn::Again(0);
        }
        loop {
            if let Some(End::Lost) = progress.end {
                return Turn::Again(self.turns);
            }
            if let Some(size) = progress.turns.get(self.turns) {
                self.turns += 1;
                self.size = *size;
                return Turn::Full;
            }
            if let Some(End::Done(transfers, result)) = progress.end.take() {
                drop(progress);
                let result = result.map(|(parcel, place)| parcel.open(program).remove(place));
                return Turn::Last(transfers, result);
            }
            let changed = self.errand.changed.wait(progress);
            progress = changed.unwrap_or_else(PoisonError::into_inner);
        }
    }

    /// The turns that the scheduler has taken over.
    pub fn turns(&self) -> usize {
        self.turns
    }
}

impl Drop for Away {
    fn drop(&mut self) {
        self.errand.progress().is_unwanted = true;
    }
}

impl Errand {
    fn progress(&self) -> MutexGuard<'_, Progress> {
        self.progress.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Notes that a turn is over. False if nobody wants another.
    pub fn report(&self, size: Size) -> bool {
        let mut progress = self.progress();
        progress.turns.push(size);
        self.changed.notify_one();
        !progress.is_unwanted
    }

    fn finish(&self, end: End) {
        self.progress().end = Some(end);
        self.changed.notify_one();
    }
}

/// The threads that go on with tasks. They start when there is a task for
/// them.
pub struct Helpers {
    threads: Threads,
    limits: Limits,
    list: Arc<List>,
    running: Vec<JoinHandle<()>>,
    /// For each global, whether it keeps the value it has. Known when it is
    /// needed.
    settled: Option<Vec<bool>>,
}

/// What there is to do.
#[derive(Default)]
struct List {
    errands: Mutex<(VecDeque<Arc<Errand>>, bool)>,
    changed: Condvar,
}

impl List {
    /// The errands, and whether there will be no more.
    fn lock(&self) -> MutexGuard<'_, (VecDeque<Arc<Errand>>, bool)> {
        self.errands.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn next(&self) -> Option<Arc<Errand>> {
        let is_empty =
            |(errands, is_over): &mut (VecDeque<_>, bool)| errands.is_empty() && !*is_over;
        let waited = self.changed.wait_while(self.lock(), is_empty);
        let mut list = waited.unwrap_or_else(PoisonError::into_inner);
        // The scheduler comes to the last one last, so there is most to gain.
        if list.1 { None } else { list.0.pop_back() }
    }

    /// Whether fewer than this many tasks wait for a helper. More would only be
    /// copied for nothing.
    fn has_room(&self, most: usize) -> bool {
        let errands = &mut self.lock().0;
        errands.retain(|errand| !errand.progress().is_unwanted);
        errands.len() < most
    }
}

impl Helpers {
    pub fn new(threads: Threads, limits: Limits) -> Helpers {
        Helpers {
            threads,
            limits,
            list: Arc::default(),
            running: Vec::new(),
            settled: None,
        }
    }

    /// Has a helper go on with a task that was just interrupted, if one can.
    pub fn offer(&mut self, program: &Program, globals: &[Value], context: &mut Context) {
        context.turns = context.turns.saturating_add(1);
        if context.turns < context.next_offer || !self.list.has_room(self.threads.count) {
            return;
        }
        // Trying takes time as well, so it happens less and less often if it
        // doesn't work.
        context.next_offer = context.turns.saturating_mul(2);
        let settled = self.settled.get_or_insert_with(|| settled(program));
        let most = VALUES_PER_TURN.saturating_mul(context.turns as usize);
        let Some(work) = Work::new(program, globals, settled, context, most) else {
            return;
        };
        // This thread also computes, unless it waits for the others.
        if self.running.is_empty() && !self.start(self.threads.count - 1) {
            return;
        }
        let errand = Arc::new(Errand {
            work,
            progress: Mutex::default(),
            changed: Condvar::new(),
        });
        self.list.lock().0.push_back(errand.clone());
        self.list.changed.notify_one();
        context.next_offer = 0;
        let size = context.size();
        context.away = Some(Box::new(Away {
            errand,
            turns: 0,
            size,
        }));
    }

    /// Starts the threads. False if there are none.
    fn start(&mut self, count: usize) -> bool {
        for _ in 0..count {
            let (text, list, limits) = (self.threads.text.clone(), self.list.clone(), self.limits);
            let help = move || {
                let _exit = ExitOnPanic;
                let program = verify::load(&text).expect("it was loaded before");
                while let Some(errand) = list.next() {
                    run(&program, &errand, limits);
                }
            };
            // Without this one, there are just fewer.
            self.running.extend(Builder::new().spawn(help));
        }
        !self.running.is_empty()
    }
}

impl Drop for Helpers {
    fn drop(&mut self) {
        // The tasks are gone by now, so no helper is busy for long.
        self.list.lock().1 = true;
        self.list.changed.notify_all();
        for thread in self.running.drain(..) {
            let _ = thread.join();
        }
    }
}

/// Runs a task to its end, if somebody still wants it.
fn run(program: &Program, errand: &Arc<Errand>, limits: Limits) {
    {
        let mut progress = errand.progress();
        if progress.is_unwanted {
            return;
        }
        progress.is_begun = true;
    }
    let (globals, registers, frames) = errand.work.open(program);
    let done = interpreter::run_errand(program, limits, globals, registers, frames, errand);
    let end = done.and_then(|(transfers, result)| {
        let Some(result) = result else {
            return Some(End::Done(transfers, None));
        };
        let mut packer = Packer::new(program);
        let place = packer.add(&result)?;
        // A copy of a closure isn't equal to the first one, if it holds values.
        let is_exact = !packer.has_captures();
        is_exact.then(|| End::Done(transfers, Some((packer.finish(), place))))
    });
    errand.finish(end.unwrap_or(End::Lost));
}

impl Work {
    /// Copies a task. `None` if it does more than compute, or is too large.
    fn new(
        program: &Program,
        globals: &[Value],
        settled: &[bool],
        context: &Context,
        most: usize,
    ) -> Option<Work> {
        let mut packer = Packer::new(program).with_limit(most);
        let frames = context.callers.iter().chain([&context.frame]);
        let mut calls = Vec::new();
        for frame in frames {
            let function = program.functions.element_offset(frame.function)?;
            packer.note_function(function);
            calls.push(Call {
                function,
                position: frame.position,
                base: frame.base,
                destination: match frame.destination {
                    Destination::Nowhere => None,
                    Destination::Register(register) => Some(register),
                    Destination::React(_) | Destination::Update(_) => return None,
                },
            });
        }
        // The functions first, since they are what most often makes it
        // impossible.
        let mut places = vec![None; globals.len()];
        let mut next = 0;
        let mut registers = None;
        loop {
            while let Some(&function) = packer.functions().get(next) {
                next += 1;
                let function = &program.functions[function];
                if function.is_memo {
                    return None;
                }
                for op in &function.code {
                    match op {
                        Op::LoadGlobal(_, global) => {
                            if places[*global].is_none() {
                                let value = &globals[*global];
                                if !settled[*global] || matches!(value, Value::Unset) {
                                    return None;
                                }
                                places[*global] = Some(packer.add(value)?);
                            }
                        }
                        op if !op.only_computes() => return None,
                        op => op
                            .function()
                            .into_iter()
                            .for_each(|f| packer.note_function(f)),
                    }
                }
            }
            if registers.is_some() {
                break;
            }
            let added = context.registers.iter().map(|value| packer.add(value));
            registers = Some(added.collect::<Option<Vec<_>>>()?);
        }
        let globals = places.into_iter().enumerate();
        Some(Work {
            registers: registers?,
            calls,
            globals: globals.filter_map(|(i, p)| Some((i, p?))).collect(),
            parcel: packer.finish(),
        })
    }

    fn open<'a>(&self, program: &'a Program) -> (Vec<Value>, Vec<Value>, Vec<Frame<'a>>) {
        let values = self.parcel.open(program);
        let mut globals = vec![Value::Unset; program.globals.len()];
        for (global, place) in &self.globals {
            globals[*global] = values[*place].clone();
        }
        let registers = self.registers.iter().map(|place| values[*place].clone());
        let frames = self.calls.iter().map(|call| Frame {
            function: &program.functions[call.function],
            position: call.position,
            base: call.base,
            destination: call
                .destination
                .map_or(Destination::Nowhere, Destination::Register),
            memo: None,
        });
        (globals, registers.collect(), frames.collect())
    }
}

/// For each global, whether nothing can give it a value a second time. Then a
/// task may read it whenever it likes.
fn settled(program: &Program) -> Vec<bool> {
    let mut stores = vec![0; program.globals.len()];
    let mut named = vec![Vec::new(); program.functions.len()];
    for (index, function) in program.functions.iter().enumerate() {
        for op in &function.code {
            if let Op::StoreGlobal(global, _) = op {
                stores[*global] += 1;
            }
            if let Some(function) = op.function() {
                named[function].push((index, matches!(op, Op::Call(..))));
            }
        }
    }
    let has_loop = |function: usize| {
        let code = program.functions[function].code.iter().enumerate();
        code.filter_map(|(position, op)| Some((position, op.jump_target()?)))
            .any(|(position, target)| target <= position)
    };
    // The entry runs once, and so does what only one call in it runs.
    let runs_once = |mut function: usize| {
        for _ in 0..program.functions.len() {
            if has_loop(function) {
                return false;
            }
            match named[function][..] {
                [] => return function == program.entry,
                [(caller, true)] if function != program.entry => function = caller,
                _ => return false,
            }
        }
        false
    };
    let mut settled = vec![false; stores.len()];
    for (index, function) in program.functions.iter().enumerate() {
        let stored = function.code.iter().filter_map(|op| match op {
            Op::StoreGlobal(global, _) if stores[*global] == 1 => Some(*global),
            _ => None,
        });
        let stored: Vec<_> = stored.collect();
        if !stored.is_empty() && runs_once(index) {
            stored.into_iter().for_each(|global| settled[global] = true);
        }
    }
    settled
}
