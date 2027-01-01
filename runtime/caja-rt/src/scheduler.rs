//! Decides which task runs next. Section 10 of `docs/runtime/IL.md` has the
//! rules. Nothing here depends on how fast the machine is, so a program runs
//! its tasks in the same order every time.

use std::cell::RefCell;
use std::collections::{BTreeMap, HashMap, VecDeque};
use std::rc::Rc;
use std::sync::Arc;
use std::sync::mpsc::Sender;
use std::time;

use crate::errands::{Away, Size};
use crate::http::Response;
use crate::http::server::Pending;
use crate::interpreter::Frame;
use crate::jobs::{End, Job};
use crate::mcp;
use crate::memory::Update;
use crate::program::Register;
use crate::value::{Array, Closure, Task, TaskState, Value};

/// The jumps and calls a task may do before it is another's turn.
pub const TURN: u64 = 10_000;

/// What a jump or a call adds to the program's clock. It is less than they
/// really take, so a sleeping task has seldom any time left to wait.
const NANOSECONDS_PER_TRANSFER: i128 = 10;

/// The calls of one task and their registers.
pub struct Context<'a> {
    pub registers: Vec<Value>,
    pub callers: Vec<Frame<'a>>,
    pub frame: Frame<'a>,
    pub role: Role,
    /// Its place among all tasks, by when they started. The program itself is 0.
    pub number: u64,
    /// The request that it works for, or 0.
    pub request: u64,
    /// What it belongs to, if that can end before the program does.
    pub job: Option<Arc<Job>>,
    /// How often it was interrupted.
    pub turns: u32,
    /// From which turn on a helper may be asked to go on with it.
    pub next_offer: u32,
    /// Set while another thread goes on with it. The rest is then as it was
    /// before.
    pub away: Option<Box<Away>>,
    /// Set while it computes a new shared value. Few tasks do, and all are moved
    /// around, so it only takes the space of a pointer.
    pub update: Option<Box<Update>>,
    /// The update of a shared value that it helps with, or has itself. Others
    /// wait for that, so it can only compute. 0 for none.
    pub within: u64,
}

/// Where the response to a request goes.
#[derive(Clone)]
pub struct Reply {
    /// Requests count from 1.
    pub number: u64,
    pub to: Asker,
}

/// Who gets the response.
#[derive(Clone)]
pub enum Asker {
    Client(Sender<Response>),
    Agent(Rc<Agent>),
    /// The task with this number, which goes on with the response. There can be
    /// a limit for that.
    Handler(u64, Option<End>),
}

/// An agent that has called a tool.
pub struct Agent {
    pub reply: mcp::Reply,
    /// When it has waited for long enough.
    pub end: End,
    pub _pending: Option<Pending>,
}

/// What a task's result is for.
#[derive(Clone)]
pub enum Role {
    Main,
    Task(Arc<Task>),
    /// It is what a stage makes of one element.
    Stage(Rc<Stream>, usize),
    /// It answers a request to a server.
    Request(Reply),
}

impl Context<'_> {
    pub fn belongs_to(&self, job: &Arc<Job>) -> bool {
        self.job.as_ref().is_some_and(|own| Arc::ptr_eq(own, job))
    }

    /// What it uses of the program's limits.
    #[inline]
    pub fn size(&self) -> Size {
        match &self.away {
            Some(away) => away.size,
            None => Size {
                frames: self.callers.len() + 1,
                registers: self.registers.len(),
            },
        }
    }

    /// The rest of a stream that has failed must not run.
    fn is_cancelled(&self) -> bool {
        match &self.role {
            Role::Stage(stream, _) => !stream.task.is_running(),
            _ => false,
        }
    }
}

struct Sleeper<'a> {
    context: Context<'a>,
    since: time::Instant,
    duration: time::Duration,
}

#[derive(Default)]
pub struct Scheduler<'a> {
    ready: VecDeque<Context<'a>>,
    /// The tasks that wait for another, by its number.
    waiting: HashMap<u64, Vec<Context<'a>>>,
    /// By deadline on the program's clock, and then by when they began.
    sleepers: BTreeMap<(i128, u64), Sleeper<'a>>,
    /// A replay has nothing to wait for.
    pub is_replay: bool,
    /// What the clock gained by going straight to a deadline.
    skipped: i128,
    /// How many tasks and sleepers there were.
    numbers: u64,
    /// What the tasks that aren't running use.
    pub frames: usize,
    pub registers: usize,
}

impl<'a> Scheduler<'a> {
    pub fn next_number(&mut self) -> u64 {
        self.numbers += 1;
        self.numbers
    }

    fn park(&mut self, context: &Context<'a>) {
        let size = context.size();
        self.frames += size.frames;
        self.registers += size.registers;
    }

    pub fn add(&mut self, context: Context<'a>) {
        self.park(&context);
        self.ready.push_back(context);
    }

    /// Parks one that waits for the task, or for the answer, with this number.
    pub fn wait_for(&mut self, number: u64, context: Context<'a>) {
        self.park(&context);
        self.waiting.entry(number).or_default().push(context);
    }

    /// Makes the one that waits for this answer ready, and puts the answer in
    /// its register, if it wants it.
    pub fn answer(&mut self, number: u64, register: Option<Register>, value: Value) {
        for mut context in self.waiting.remove(&number).into_iter().flatten() {
            if let Some(register) = register {
                context.registers[context.frame.base + register as usize] = value.clone();
            }
            self.ready.push_back(context);
        }
    }

    /// Makes the one that waits for this turn to change a shared value ready.
    pub fn start_update(&mut self, number: u64, register: Option<Register>, update: Update) {
        let mut waiting = self.waiting.remove(&number).into_iter().flatten();
        if let Some(mut context) = waiting.next() {
            if let Some(register) = register {
                context.registers[context.frame.base + register as usize] = update.value();
            }
            context.update = Some(Box::new(update));
            context.within = number;
            self.ready.push_back(context);
        }
    }

    pub fn sleep(&mut self, nanoseconds: i128, transfers: u64, context: Context<'a>) {
        self.park(&context);
        let deadline = self.clock(transfers) + nanoseconds;
        let number = self.next_number();
        let duration = time::Duration::new(
            u64::try_from(nanoseconds / 1_000_000_000).unwrap_or(u64::MAX),
            (nanoseconds % 1_000_000_000) as u32,
        );
        let sleeper = Sleeper {
            context,
            since: time::Instant::now(),
            duration,
        };
        self.sleepers.insert((deadline, number), sleeper);
    }

    /// Makes the tasks that wait for the one with this number ready.
    pub fn wake(&mut self, number: u64) {
        self.ready
            .extend(self.waiting.remove(&number).into_iter().flatten());
    }

    /// The program's clock, after this many jumps and calls.
    fn clock(&self, transfers: u64) -> i128 {
        self.skipped + i128::from(transfers) * NANOSECONDS_PER_TRANSFER
    }

    /// Whether another task could run now.
    pub fn has_ready(&self, transfers: u64) -> bool {
        let is_due = |(&(deadline, _), _)| deadline <= self.clock(transfers);
        !self.ready.is_empty() || self.sleepers.first_key_value().is_some_and(is_due)
    }

    /// How long nothing here will be ready. `None` if only something from
    /// outside can change that.
    pub fn time_to_wait(&self, transfers: u64) -> Option<time::Duration> {
        if self.has_ready(transfers) {
            return Some(time::Duration::ZERO);
        }
        let (_, sleeper) = self.sleepers.first_key_value()?;
        Some(sleeper.duration.saturating_sub(sleeper.since.elapsed()))
    }

    /// Moves the program's clock on, by time spent waiting for something from
    /// outside. It stops at the next deadline.
    pub fn pass(&mut self, waited: time::Duration, transfers: u64) {
        let Some((&(deadline, _), _)) = self.sleepers.first_key_value() else {
            return;
        };
        let left = (deadline - self.clock(transfers)).max(0);
        self.skipped += left.min(waited.as_nanos() as i128);
    }

    /// Takes the task whose turn it is. Without any, all that are left wait
    /// for each other.
    pub fn next(&mut self, transfers: u64) -> Option<Context<'a>> {
        loop {
            if self.ready.is_empty()
                && let Some((&(deadline, _), _)) = self.sleepers.first_key_value()
            {
                self.skipped += (deadline - self.clock(transfers)).max(0);
            }
            let now = self.clock(transfers);
            while let Some(entry) = self.sleepers.first_entry() {
                if entry.key().0 > now {
                    break;
                }
                let sleeper = entry.remove();
                if !sleeper.context.is_cancelled() && !self.is_replay {
                    let passed = sleeper.since.elapsed();
                    std::thread::sleep(sleeper.duration.saturating_sub(passed));
                }
                self.ready.push_back(sleeper.context);
            }
            let context = self.ready.pop_front()?;
            let size = context.size();
            self.frames -= size.frames;
            self.registers -= size.registers;
            if !context.is_cancelled() {
                return Some(context);
            }
        }
    }

    /// Takes out all tasks that belong to a job, wherever they wait.
    pub fn remove(&mut self, job: &Arc<Job>) -> Vec<Context<'a>> {
        let is_out = |context: &mut Context| context.belongs_to(job);
        let mut removed = Vec::new();
        for context in std::mem::take(&mut self.ready) {
            match context.belongs_to(job) {
                true => removed.push(context),
                false => self.ready.push_back(context),
            }
        }
        for contexts in self.waiting.values_mut() {
            removed.extend(contexts.extract_if(.., is_out));
        }
        self.waiting.retain(|_, contexts| !contexts.is_empty());
        let sleepers = std::mem::take(&mut self.sleepers);
        for (deadline, sleeper) in sleepers {
            match sleeper.context.belongs_to(job) {
                true => removed.push(sleeper.context),
                false => drop(self.sleepers.insert(deadline, sleeper)),
            }
        }
        for size in removed.iter().map(Context::size) {
            self.frames -= size.frames;
            self.registers -= size.registers;
        }
        removed
    }

    /// Finds the task of the program itself among those that wait.
    pub fn take_main(&mut self) -> Option<Context<'a>> {
        let mut waiting = self.waiting.drain().flat_map(|(_, contexts)| contexts);
        waiting.find(|context| matches!(context.role, Role::Main))
    }
}

/// Elements on their way through the stages of a `stream`.
pub struct Stream {
    /// Its result is the array of what the last stage gives.
    pub task: Arc<Task>,
    pub stages: Vec<Stage>,
    items: Arc<Array>,
    progress: RefCell<Progress>,
}

pub struct Stage {
    pub function: Arc<Closure>,
    /// It drops nil instead of taking it.
    pub is_safe: bool,
}

struct Progress {
    /// The next element to take.
    next: usize,
    stages: Vec<StageState>,
    output: Vec<Value>,
}

enum StageState {
    Idle,
    Busy,
    /// It is done with an element that the next stage hasn't taken yet.
    Holding(Value),
}

impl Stream {
    pub fn new(task: Arc<Task>, items: Arc<Array>, stages: Vec<Stage>) -> Stream {
        Stream {
            task,
            items,
            progress: RefCell::new(Progress {
                next: 0,
                stages: stages.iter().map(|_| StageState::Idle).collect(),
                output: Vec::new(),
            }),
            stages,
        }
    }

    pub fn finish_stage(&self, stage: usize, result: Value) {
        self.progress.borrow_mut().stages[stage] = StageState::Holding(result);
    }

    /// Moves elements on. Returns the stages that start now, the last one
    /// first, and what each takes. When nothing is left, it finishes the
    /// stream's task.
    pub fn advance(&self) -> Vec<(usize, Value)> {
        let progress = &mut *self.progress.borrow_mut();
        let mut started = Vec::new();
        for stage in (0..self.stages.len()).rev() {
            if stage + 1 == self.stages.len() {
                let result = progress.stages[stage].release();
                progress.output.extend(result);
            }
            while let StageState::Idle = progress.stages[stage] {
                let Some(value) = progress.input(stage, &self.items) else {
                    break;
                };
                if !(self.stages[stage].is_safe && matches!(value, Value::Nil)) {
                    progress.stages[stage] = StageState::Busy;
                    started.push((stage, value));
                }
            }
        }
        let is_idle = |state: &StageState| matches!(state, StageState::Idle);
        if progress.stages.iter().all(is_idle) {
            let output = Value::array(std::mem::take(&mut progress.output));
            self.task.settle(TaskState::Done(Some(output)));
        }
        started
    }
}

impl Progress {
    /// Takes what a stage works on next, if that is there.
    fn input(&mut self, stage: usize, items: &Array) -> Option<Value> {
        if stage == 0 {
            let item = items.items.get(self.next).cloned();
            self.next += 1;
            return item;
        }
        self.stages[stage - 1].release()
    }
}

impl StageState {
    /// Takes the result it is holding, which leaves it free for another.
    fn release(&mut self) -> Option<Value> {
        match std::mem::replace(self, StageState::Idle) {
            StageState::Holding(value) => Some(value),
            other => {
                *self = other;
                None
            }
        }
    }
}
