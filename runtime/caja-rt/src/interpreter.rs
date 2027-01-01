//! Runs a verified program.

use std::collections::{BTreeMap, HashMap};
use std::fmt::Write as _;
use std::io::Write;
use std::net::SocketAddr;
use std::path::Path;
use std::rc::Rc;
use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::sync::mpsc::Sender;
use std::time::Instant;

use crate::builtins::{map_key, position};
use crate::errands::{Errand, Helpers, Turn};
use crate::host::Host;
use crate::http::client::Client;
use crate::http::guard::{self, Guard};
use crate::http::limits::{Decision, Limiter, Pass};
use crate::http::routes::Routes;
use crate::http::server::{self, Desk};
use crate::http::{Event, Network, Response};
use crate::http_values;
use crate::jobs::{End, Jobs, STEP};
use crate::json;
use crate::mcp::{self, Conversation, Output, Tools};
use crate::memory::Memory;
use crate::number::Number;
use crate::program::{
    Arithmetic, Comparison, Function, HttpTypes, Op, Program, Register, Source, Step, SystemCall,
};
use crate::recording::{Answer, Call, Tape};
use crate::restart::Pending;
use crate::scheduler::{Agent, Asker, Context, Reply, Role, Scheduler, Stage, Stream, TURN};
use crate::slot::Slot;
use crate::trace::Tracer;
pub use crate::trap::Trap;
use crate::trap::{Calls, Failure};
use crate::value::{Active, Closure, Key, Origin, Router, Task, TaskState, Value};
use crate::workers::{Order, Threads, Workers};

/// How much a program may use before it traps.
#[derive(Clone, Copy, Debug)]
pub struct Limits {
    /// Nested calls.
    pub frames: usize,
    /// Registers in all active calls together, at 32 bytes each.
    pub registers: usize,
    /// Jumps and calls in the whole run. Every loop contains one.
    pub transfers: u64,
}

impl Default for Limits {
    fn default() -> Limits {
        Limits {
            frames: 1_000_000,
            registers: 16_000_000,
            transfers: u64::MAX,
        }
    }
}

pub(crate) struct Frame<'a> {
    pub(crate) function: &'a Function,
    /// The next instruction.
    pub(crate) position: usize,
    /// Where this call's registers start.
    pub(crate) base: usize,
    pub(crate) destination: Destination,
    /// For a memo function, what to keep its result under.
    pub(crate) memo: Option<Box<MemoKey>>,
}

/// What happens to the result of a call.
pub(crate) enum Destination {
    Nowhere,
    /// A register of the caller.
    Register(Register),
    /// It becomes a new derived variable.
    React(Box<Reaction>),
    Update(Box<Update>),
}

pub(crate) struct Reaction {
    register: Register,
    function: Arc<Closure>,
    sources: Vec<Arc<Active>>,
}

/// The variables that still have to be updated after a write, oldest first.
/// That way each is computed once, after everything it depends on.
pub(crate) struct Update {
    current: Arc<Active>,
    waiting: BTreeMap<u64, Arc<Active>>,
}

/// A memo function and its arguments, compared by content.
#[derive(PartialEq, Eq, Hash)]
pub(crate) struct MemoKey {
    function: usize,
    arguments: Vec<Value>,
}

/// Runs the program and returns the value of its entry function, if any.
pub fn run(
    program: &Program,
    output: &mut dyn Write,
    limits: Limits,
) -> Result<Option<Value>, Trap> {
    run_on(program, Host::new(output), limits)
}

/// Like `run`, for a program that does more than print.
pub fn run_on<'a>(
    program: &'a Program,
    host: Host<'a>,
    limits: Limits,
) -> Result<Option<Value>, Trap> {
    run_traced(program, host, limits, None)
}

/// Like `run_on`, and writes down what happens.
pub fn run_traced<'a>(
    program: &'a Program,
    host: Host<'a>,
    limits: Limits,
    tracer: Option<Tracer<'a>>,
) -> Result<Option<Value>, Trap> {
    let mut machine = Machine::new(program, host, limits);
    machine.tracer = tracer.map(Box::new);
    // A trace or a recording shows the turns of each task.
    if machine.tracer.is_none()
        && machine.host.tape.is_none()
        && let Some(threads) = machine.host.threads.clone()
    {
        machine.helpers = Some(Helpers::new(threads, limits));
    }
    machine.run().map_err(Failure::into_trap)
}

/// Answers requests from the network until the program ends. Returns the
/// failure of a task that nobody waited for.
pub(crate) fn answer_requests<'a>(
    program: &'a Program,
    host: Host<'a>,
    limits: Limits,
    order: &Order,
    network: Network,
) -> Option<Failure> {
    let mut machine = Machine::new(program, host, limits);
    let (globals, handlers) = order.open(program);
    machine.globals = globals;
    machine.network = network;
    // No task waits for this one here.
    let number = machine.others.next_number();
    machine.servers.push(Some(Server { handlers, number }));
    // The program itself runs elsewhere, so this starts with a request. It only
    // gives up when there will be no more.
    if machine.go_on().is_ok() {
        let _ = machine.run();
    }
    machine.forgotten_failure()
}

/// A task that is about to call a function with these arguments.
fn new_context(function: &Function, mut registers: Vec<Value>, role: Role) -> Context<'_> {
    registers.resize(function.register_count, Value::Unset);
    Context {
        registers,
        callers: Vec::new(),
        frame: Frame {
            function,
            position: 0,
            base: 0,
            destination: Destination::Nowhere,
            memo: None,
        },
        role,
        number: 0,
        request: 0,
        job: None,
        turns: 0,
        next_offer: 0,
        away: None,
        update: None,
        within: 0,
    }
}

/// Goes on with a copy of a task for another thread, and reports each turn.
/// Returns the jumps and calls since the last full one, and the result. `None`
/// if it failed, or nobody wants it any more.
pub(crate) fn run_errand<'a>(
    program: &'a Program,
    limits: Limits,
    globals: Vec<Value>,
    registers: Vec<Value>,
    mut calls: Vec<Frame<'a>>,
    errand: &Arc<Errand>,
) -> Option<(u64, Option<Value>)> {
    let mut output = std::io::empty();
    let mut machine = Machine::new(program, Host::new(&mut output), limits);
    machine.globals = globals;
    machine.now.registers = registers;
    machine.now.frame = calls.pop()?;
    machine.now.callers = calls;
    machine.errand = Some(errand.clone());
    match machine.execute::<false>() {
        Ok(Stop::Finished(result)) => Some((TURN - machine.turn, result)),
        _ => None,
    }
}

/// Why a task stops running.
enum Stop {
    Finished(Option<Value>),
    /// It will go on later, and is already where it waits for that.
    Parked,
}

const NOT_RECORDED: &str = "a program that offers tools can't be recorded or replayed, because a recording doesn't have when its calls were cancelled or took too long";

struct Server {
    /// The functions that answer the requests for each route.
    handlers: Vec<Value>,
    /// The task that started it waits for this number.
    number: u64,
}

/// Runs the program, and then its function for questions with one question.
/// Until the end, it can't do anything outside.
pub fn ask<'a>(
    program: &'a Program,
    oracle: usize,
    question: &str,
    host: Host<'a>,
    limits: Limits,
) -> Result<Option<Value>, Trap> {
    let mut machine = Machine::new(program, host, limits);
    machine.is_answering = true;
    if let Some(threads) = machine.host.threads.clone() {
        machine.helpers = Some(Helpers::new(threads, limits));
    }
    machine.run().map_err(Failure::into_trap)?;
    let question = vec![Value::String(question.into())];
    machine.now = new_context(&program.functions[oracle], question, Role::Main);
    machine.run().map_err(Failure::into_trap)
}

struct Machine<'a> {
    program: &'a Program,
    host: Host<'a>,
    /// It is only here to answer a question.
    is_answering: bool,
    limits: Limits,
    globals: Vec<Value>,
    /// The task that is running.
    now: Context<'a>,
    /// How many tasks there were, besides the program itself.
    contexts: u64,
    /// What writes the trace, if somebody wants one.
    tracer: Option<Box<Tracer<'a>>>,
    others: Scheduler<'a>,
    /// What can end before the program does.
    jobs: Jobs,
    /// The jumps and calls left until it is another task's turn.
    turn: u64,
    /// The jumps and calls of the whole run.
    transfers: u64,
    /// The failure of another task that the running one is about to trap with.
    raised: Option<Arc<Failure>>,
    /// The tasks that failed while no other waited for them, first one first.
    failed: Vec<Arc<Task>>,
    /// What memo functions returned, and the tracer's number for it.
    results: HashMap<MemoKey, (Value, usize)>,
    /// How many reactive variables were created.
    actives: u64,
    /// More registers than a task can add in one turn.
    turn_registers: usize,
    /// Where texts are put together, to need less memory from the system.
    text: String,
    network: Network,
    /// `None` for one that has stopped.
    servers: Vec<Option<Server>>,
    /// How many requests there were.
    requests: u64,
    /// Why the program ends, although its tasks could go on.
    given_up: Option<Failure>,
    /// Where the answers go to what the program asked for over the network, by
    /// number.
    sending: HashMap<u64, Option<Register>>,
    /// The threads that answer requests for this one.
    workers: Vec<Workers>,
    /// The threads that go on with tasks. They end after the tasks.
    helpers: Option<Helpers>,
    /// The turns of the running task that it has had already.
    again: usize,
    /// What this whole interpreter is for, if it belongs to a helper.
    errand: Option<Arc<Errand>>,
}

impl<'a> Machine<'a> {
    /// Gets a program ready to start.
    fn new(program: &'a Program, host: Host<'a>, limits: Limits) -> Machine<'a> {
        let entry = &program.functions[program.entry];
        let largest = program.functions.iter().map(|f| f.register_count).max();
        // A call pushes its arguments first, and then has room for them.
        let turn_registers = 2 * largest.unwrap_or(0) * (TURN as usize + 1);
        let mut others = Scheduler::default();
        others.is_replay = host.is_replay();
        Machine {
            program,
            host,
            is_answering: false,
            limits,
            globals: vec![Value::Unset; program.globals.len()],
            now: new_context(entry, Vec::new(), Role::Main),
            contexts: 0,
            tracer: None,
            others,
            jobs: Jobs::default(),
            turn: TURN,
            transfers: 0,
            raised: None,
            failed: Vec::new(),
            results: HashMap::new(),
            actives: 0,
            turn_registers,
            text: String::new(),
            network: Network::default(),
            servers: Vec::new(),
            requests: 0,
            given_up: None,
            sending: HashMap::new(),
            workers: Vec::new(),
            helpers: None,
            again: 0,
            errand: None,
        }
    }

    fn get(&self, register: Register) -> &Value {
        &self.now.registers[self.now.frame.base + register as usize]
    }

    fn set(&mut self, register: Register, value: Value) {
        let place = &mut self.now.registers[self.now.frame.base + register as usize];
        std::mem::replace(place, value).discard();
    }

    /// Ends the use of all registers from this one on.
    fn free_registers(&mut self, base: usize) {
        while self.now.registers.len() > base {
            if let Some(value) = self.now.registers.pop() {
                value.discard();
            }
        }
    }

    /// The value of an operand that is stored or passed on.
    fn take(&mut self, source: Source) -> Value {
        let value = &mut self.now.registers[self.now.frame.base + source.register as usize];
        if source.last {
            std::mem::replace(value, Value::Unset)
        } else {
            value.copy()
        }
    }

    fn take_all(&mut self, sources: &[Source]) -> Vec<Value> {
        sources.iter().map(|&source| self.take(source)).collect()
    }

    /// The verifier has already checked the type of every operand, so the
    /// other cases of these three can't happen.
    fn number(&self, register: Register) -> Number {
        number(self.get(register))
    }

    fn boolean(&self, register: Register) -> bool {
        match self.get(register) {
            Value::Boolean(boolean) => *boolean,
            other => unreachable!("expected a Boolean, found {other:?}"),
        }
    }

    fn string(&self, register: Register) -> &str {
        match self.get(register) {
            Value::String(string) => string,
            other => unreachable!("expected a String, found {other:?}"),
        }
    }

    fn closure(&self, register: Register) -> Arc<Closure> {
        match self.get(register) {
            Value::Closure(closure) => closure.clone(),
            other => unreachable!("expected a function, found {other:?}"),
        }
    }

    fn memory(&self, register: Register) -> &Arc<Memory> {
        let Value::Shared(memory) = self.get(register) else {
            unreachable!("the verifier checks the type of every operand");
        };
        memory
    }

    fn active(&self, register: Register) -> &Arc<Active> {
        match self.get(register) {
            Value::Active(active) => active,
            other => unreachable!("expected a reactive variable, found {other:?}"),
        }
    }

    /// Runs tasks until the main one ends.
    fn run(&mut self) -> Result<Option<Value>, Failure> {
        loop {
            // The two are the same, apart from the trace. A program without one
            // doesn't even check for it at each instruction.
            let stop = match self.now.away {
                Some(_) => self.follow(),
                None => None,
            };
            let result = if let Some(stop) = stop {
                Ok(stop)
            } else if self.tracer.as_ref().is_some_and(|t| !t.is_over()) {
                self.execute::<true>()
            } else {
                self.execute::<false>()
            };
            match result {
                Ok(Stop::Parked) => {}
                Ok(Stop::Finished(result)) => {
                    match self.now.role.clone() {
                        Role::Main => {
                            // Those of requests come last, whenever they happened.
                            let ends = self.workers.iter_mut().map(Workers::finish);
                            let failure = ends.fold(None, Option::or);
                            let failure = self.forgotten_failure().or(failure);
                            return failure.map_or(Ok(result), Err);
                        }
                        Role::Task(task) => {
                            task.settle(TaskState::Done(result));
                            self.others.wake(task.number);
                        }
                        Role::Stage(stream, stage) => {
                            stream.finish_stage(stage, result.unwrap_or(Value::Nil));
                            self.advance(&stream);
                        }
                        Role::Request(reply) => self.reply(&reply, result),
                    }
                    self.leave_job();
                }
                Err(message) => {
                    self.fail(message)?;
                }
            }
            self.go_on()?;
        }
    }

    /// Ends the running task with a failure. That is one of the program if
    /// nothing can go on.
    fn fail(&mut self, message: String) -> Result<(), Failure> {
        self.trace(|tracer, now| tracer.failed(now, &message));
        let failure = self.describe_failure(message);
        if self.replay_problem().is_some() {
            return Err(failure);
        }
        let task = match &self.now.role {
            Role::Main => return Err(failure),
            Role::Task(task) => task.clone(),
            Role::Stage(stream, _) => stream.task.clone(),
            Role::Request(reply) => {
                // One bad request must not end the server.
                let reply = reply.clone();
                self.leave_job();
                // What it holds, such as its place in a limiter, is free
                // before the client can send another request.
                drop(self.pause());
                self.refuse(&reply, failure);
                return Ok(());
            }
        };
        task.settle(TaskState::Failed(Arc::new(failure)));
        self.others.wake(task.number);
        self.failed.push(task);
        self.leave_job();
        Ok(())
    }

    /// If a job ends with the running task, ends the others that belong to it.
    fn leave_job(&mut self) {
        let Some(job) = self.now.job.clone() else {
            return;
        };
        if job.root == self.now.number {
            self.jobs.remove(&job);
            for context in self.others.remove(&job) {
                self.abandon(context, "it ended with the task that started it");
            }
        }
    }

    /// Ends a task that nobody of its job needs any more. Others could still
    /// wait for it, such as those that got it from a memo function.
    fn abandon(&mut self, context: Context<'a>, reason: &str) {
        let task = match &context.role {
            Role::Task(task) => task.clone(),
            Role::Stage(stream, _) => stream.task.clone(),
            Role::Main | Role::Request(_) => return,
        };
        if task.is_running() {
            let message = reason.to_string();
            let calls = Calls::default();
            let failure = Failure { message, calls };
            task.settle(TaskState::Failed(Arc::new(failure)));
            self.others.wake(task.number);
        }
    }

    /// Ends the jobs that have to end. Their own tasks fail, and the rest is
    /// just gone.
    fn end_jobs(&mut self) -> Result<(), Failure> {
        self.jobs.look();
        while let Some((job, reason)) = self.jobs.next_ended() {
            let mut root = None;
            for context in self.others.remove(&job) {
                if context.number == job.root {
                    root = Some(context);
                } else {
                    self.abandon(context, &reason);
                }
            }
            if let Some(root) = root {
                self.now = root;
                self.pass_wait();
                self.fail(reason)?;
            }
        }
        Ok(())
    }

    /// A task that waits for another looks at the same instruction again. For
    /// a failure, it is the one that is running.
    fn pass_wait(&mut self) {
        let frame = &mut self.now.frame;
        if let Some(Op::Wait(..)) = frame.function.code.get(frame.position) {
            frame.position += 1;
        }
    }

    /// Makes the next task the running one, and waits for it if necessary.
    fn go_on(&mut self) -> Result<(), Failure> {
        self.turn = TURN;
        // It has ended or waits elsewhere, so others can have their turn.
        self.now.update = None;
        loop {
            self.receive(false);
            if let Some(failure) = self.given_up.take() {
                return Err(failure);
            }
            self.end_jobs()?;
            let uses_network = self.uses_network();
            let has_waited = if uses_network {
                self.wait()
            } else {
                self.rest()
            };
            if has_waited {
                continue;
            }
            if let Some(next) = self.others.next(self.transfers) {
                self.now = next;
                return Ok(());
            }
            if !uses_network {
                break;
            }
            if let Some(Tape::Replay(replayer)) = &mut self.host.tape {
                replayer.check_idle();
            }
        }
        if let Some(main) = self.others.take_main() {
            self.now = main;
            // It was about to look again.
            self.now.frame.position += 1;
        }
        let message = "every task is waiting for another";
        Err(self.describe_failure(message.to_string()))
    }

    /// Sleeps for a moment if no task can go on yet, and something may have to
    /// end before one can. True if it did.
    fn rest(&self) -> bool {
        if self.jobs.is_empty() {
            return false;
        }
        let left = self.others.time_to_wait(self.transfers);
        let Some(left) = left.filter(|left| !left.is_zero()) else {
            return false;
        };
        std::thread::sleep(left.min(STEP));
        true
    }

    /// Waits until a task can go on, or something arrives. True if something
    /// did, or it is time to look whether something has to end.
    fn wait(&mut self) -> bool {
        if let Some(Tape::Replay(replayer)) = &mut self.host.tape {
            let is_idle = !self.others.has_ready(self.transfers);
            let Some((waited, arrived)) = replayer.wait(is_idle) else {
                return false;
            };
            self.others.pass(waited, self.transfers);
            return arrived;
        }
        let limit = self.others.time_to_wait(self.transfers);
        if limit.is_some_and(|limit| limit.is_zero()) {
            return false;
        }
        let is_short = !self.jobs.is_empty() && limit.is_none_or(|limit| limit > STEP);
        let limit = if is_short { Some(STEP) } else { limit };
        let start = Instant::now();
        self.network.wait(limit);
        let waited = start.elapsed();
        self.others.pass(waited, self.transfers);
        let arrived = self.network.has_event();
        if let Some(Tape::Record(recorder)) = &mut self.host.tape {
            recorder.waited(waited, arrived);
        }
        arrived || is_short
    }

    /// Takes the next thing that came from the network, or from a recording.
    fn arrival(&mut self, is_running: bool) -> Option<Event> {
        let live = self.network.take();
        if let Some(Event::Turn { .. }) = live {
            // It comes from the program itself, so a replay has it too.
            return live;
        }
        let Some(tape) = &mut self.host.tape else {
            return live;
        };
        let is_idle = !is_running && !self.others.has_ready(self.transfers);
        tape.arrival(live, is_idle)
    }

    /// Why the replay can't go on, if there is one.
    fn replay_problem(&self) -> Option<&str> {
        self.host.tape.as_ref()?.stopped()
    }

    /// Whether anything can still come from the network.
    fn uses_network(&self) -> bool {
        self.servers.iter().any(Option::is_some) || !self.sending.is_empty()
    }

    /// Handles everything that came from the network. Nothing else from outside
    /// can change which task runs next.
    fn receive(&mut self, is_running: bool) {
        // Most programs never do, and tasks can be very short.
        if self.host.tape.is_none() && !self.uses_network() {
            return;
        }
        if let Some(tape) = &mut self.host.tape {
            tape.look();
        }
        while let Some(event) = self.arrival(is_running) {
            match event {
                Event::Request {
                    server,
                    route,
                    request,
                    reply,
                } => self.accept(server, route, Asker::Client(reply), |machine| {
                    http_values::request(&machine.http_types().request, request)
                }),
                Event::Call {
                    server,
                    tool,
                    call,
                    limit,
                    pending,
                } => {
                    let end = End::new(limit, call.reply.is_cancelled.clone());
                    let reply = call.reply;
                    let to = Asker::Agent(Rc::new(Agent {
                        reply,
                        end,
                        _pending: Some(pending),
                    }));
                    let argument = Value::String(call.arguments.into());
                    self.accept(server, tool, to, |_| argument);
                }
                Event::Answer { number, response } => {
                    let types = self.http_types();
                    let response = response.map(|r| http_values::response(&types.response, r));
                    self.arrive(number, response.unwrap_or(Value::Nil));
                }
                Event::Decision { number, decision } => {
                    if let Some(register) = self.sending.remove(&number) {
                        let pass = Value::Pass(Arc::new(decision.into()));
                        self.others.answer(number, register, pass);
                    }
                }
                // If the task is gone, it is the turn of the next one.
                Event::Turn { number, update } => {
                    if let Some(register) = self.sending.remove(&number) {
                        self.others.start_update(number, register, update);
                    }
                }
                Event::Stopped { server, unfinished } => {
                    if unfinished > 0 {
                        let message = format!(
                            "the server stopped, but {unfinished} of its requests did not end in 10 seconds"
                        );
                        let calls = Calls::default();
                        self.given_up = Some(Failure { message, calls });
                    }
                    if let Some(server) = self.servers[server].take() {
                        self.others.wake(server.number);
                    }
                }
                Event::Ended => {
                    let message = "the program has ended".to_string();
                    let calls = Calls::default();
                    self.given_up = Some(Failure { message, calls });
                }
            }
        }
        if let Some(message) = self.replay_problem() {
            let message = message.to_string();
            let calls = Calls::default();
            self.given_up = Some(Failure { message, calls });
        }
    }

    fn http_types(&self) -> &'a HttpTypes {
        let types = self.program.http.as_ref();
        types.expect("the verifier wants them wherever something needs http")
    }

    /// Adds a task that answers a request.
    fn accept(
        &mut self,
        server: usize,
        handler: usize,
        to: Asker,
        argument: impl FnOnce(&Self) -> Value,
    ) {
        self.requests += 1;
        let reply = Reply {
            number: self.requests,
            to,
        };
        let Some(server) = &self.servers[server] else {
            // It came too late. Without a reply, the connection closes.
            return;
        };
        let handler = server.handlers[handler].clone();
        let argument = argument(self);
        self.start_reply(&handler, argument, reply);
    }

    /// Adds a task that calls a function with one argument, and gives its
    /// result to whoever asked.
    fn start_reply(&mut self, function: &Value, argument: Value, reply: Reply) {
        let Value::Closure(handler) = function else {
            unreachable!("the verifier checks the type of every operand");
        };
        let function = &self.program.functions[handler.function];
        if let Err(message) = self.check_room(function) {
            let calls = Calls::default();
            return self.refuse(&reply, Failure { message, calls });
        }
        let mut arguments = vec![argument];
        arguments.extend(held_values(handler));
        self.start(function, arguments, Role::Request(reply));
    }

    fn reply(&mut self, reply: &Reply, result: Option<Value>) {
        let result = result.unwrap_or(Value::Nil);
        let sent = match &reply.to {
            Asker::Client(sender) => http_values::read_response(&result)
                .map(|response| self.respond(reply.number, sender, response)),
            Asker::Agent(agent) => mcp::read_answer(&result).map(|answer| agent.reply.send(answer)),
            // Checked here, so that a wrong one is a failure of the handler.
            Asker::Handler(number, _) => {
                http_values::read_response(&result).map(|_| self.arrive(*number, result))
            }
        };
        if let Err(message) = sent {
            let calls = Calls::default();
            self.refuse(reply, Failure { message, calls });
        }
    }

    /// Gives a task what it waits for.
    fn arrive(&mut self, number: u64, value: Value) {
        if let Some(register) = self.sending.remove(&number) {
            self.others.answer(number, register, value);
        }
    }

    fn respond(&mut self, number: u64, sender: &Sender<Response>, response: Response) {
        if let Some(tape) = &mut self.host.tape {
            tape.respond(number, &response);
        }
        // It fails if the client is gone, which is fine.
        let _ = sender.send(response);
    }

    /// Ends the whole program, because it says so. The message is for whoever
    /// started it, so it has no calls.
    fn give_up(&mut self, message: String) -> Stop {
        let calls = Calls::default();
        let failure = Failure { message, calls };
        if self.host.is_beside {
            eprintln!("{}", failure.into_trap());
            std::process::exit(1);
        }
        self.given_up = Some(failure);
        self.pause();
        Stop::Parked
    }

    /// Reports what went wrong with a request, and tells the client that
    /// something did. An agent also learns what, so that it can ask again.
    fn refuse(&mut self, reply: &Reply, failure: Failure) {
        let problem = failure.into_trap().to_string();
        let sender = match &reply.to {
            Asker::Client(sender) => sender,
            Asker::Handler(number, _) => {
                eprintln!("{problem}");
                let problem = problem.strip_prefix("error: ").unwrap_or(&problem);
                let response = guard::error_response(500, problem);
                let response = http_values::response(&self.http_types().response, response);
                return self.arrive(*number, response);
            }
            Asker::Agent(agent) => {
                if !agent.reply.is_cancelled.load(Ordering::Relaxed) {
                    eprintln!("{problem}");
                }
                return agent.reply.send(mcp::Answer {
                    text: problem,
                    data: None,
                    is_error: true,
                });
            }
        };
        eprintln!("{problem}");
        let response = Response {
            status: 500,
            headers: Vec::new(),
            body: "internal server error\n".to_string(),
        };
        self.respond(reply.number, sender, response);
    }

    /// The first failure that no task has seen.
    fn forgotten_failure(&self) -> Option<Failure> {
        let task = self
            .failed
            .iter()
            .find(|task| !task.is_noticed.load(Ordering::Relaxed))?;
        match task.state() {
            TaskState::Failed(failure) => Some((*failure).clone()),
            _ => None,
        }
    }

    /// Takes the running task away, so that it can wait somewhere.
    fn pause(&mut self) -> Context<'a> {
        let entry = &self.program.functions[self.program.entry];
        let nothing = Context {
            registers: Vec::new(),
            callers: Vec::new(),
            frame: Frame {
                function: entry,
                position: 0,
                base: 0,
                destination: Destination::Nowhere,
                memo: None,
            },
            role: Role::Main,
            number: 0,
            request: 0,
            job: None,
            turns: 0,
            next_offer: 0,
            away: None,
            update: None,
            within: 0,
        };
        std::mem::replace(&mut self.now, nothing)
    }

    /// Lets the tracer look at the running task, if there is a tracer.
    fn trace(&mut self, report: impl FnOnce(&mut Tracer<'a>, &Context<'a>)) {
        if let Some(tracer) = &mut self.tracer
            && !tracer.is_over()
        {
            report(tracer, &self.now);
        }
    }

    /// Adds a task to those that are ready.
    fn start(&mut self, function: &'a Function, arguments: Vec<Value>, role: Role) {
        let mut context = new_context(function, arguments, role);
        self.contexts += 1;
        context.number = self.contexts;
        context.request = match &context.role {
            Role::Request(reply) => reply.number,
            _ => self.now.request,
        };
        context.job = match &context.role {
            Role::Request(Reply {
                to: Asker::Agent(agent),
                ..
            }) => Some(self.jobs.start(context.number, agent.end.clone())),
            Role::Request(Reply {
                to: Asker::Handler(_, Some(end)),
                ..
            }) => Some(self.jobs.start(context.number, end.clone())),
            Role::Request(_) => None,
            _ => self.now.job.clone(),
        };
        if !matches!(context.role, Role::Request(_)) {
            context.within = self.now.within;
        }
        self.trace(|tracer, now| tracer.started(now, &context));
        self.others.add(context);
    }

    /// Adds a task that calls a function.
    fn spawn(&mut self, index: usize, arguments: Vec<Value>) -> Result<Value, String> {
        let function = &self.program.functions[index];
        self.check_room(function)?;
        let task = Task::new(
            self.others.next_number(),
            Origin::Spawned(index),
            self.now.within,
        );
        let role = Role::Task(task.clone());
        self.start(function, arguments, role);
        Ok(Value::Task(task))
    }

    /// Others wait while a task computes a new shared value. So it can only wait
    /// for tasks that it started for that, which can't do more either.
    fn check_wait(&self, task: &Task) -> Result<(), String> {
        match self.now.within {
            0 => Ok(()),
            within if within == task.within => Ok(()),
            _ => Err(not_in_update("waiting for a task that began before it")),
        }
    }

    /// Checks that there can be one more task.
    fn check_room(&self, function: &Function) -> Result<(), String> {
        let frames = self.others.frames + self.now.callers.len() + 1;
        let registers = self.others.registers + self.now.registers.len();
        if frames >= self.limits.frames
            || registers + function.register_count > self.limits.registers
        {
            return Err("too many tasks".to_string());
        }
        Ok(())
    }

    /// Starts the stages that can go on, or ends the stream.
    fn advance(&mut self, stream: &Rc<Stream>) {
        for (stage, value) in stream.advance() {
            let closure = &stream.stages[stage].function;
            let function = &self.program.functions[closure.function];
            // This happens for every element, so the registers get all of their
            // space at once.
            let mut arguments = Vec::with_capacity(function.register_count);
            arguments.push(value);
            arguments.extend(held_values(closure));
            let role = Role::Stage(stream.clone(), stage);
            // Each stage has one task at most, so this needs no limit.
            self.start(function, arguments, role);
        }
        if !stream.task.is_running() {
            self.others.wake(stream.task.number);
        }
    }

    /// Runs the current task until it ends or has to wait.
    fn execute<const TRACE: bool>(&mut self) -> Result<Stop, String> {
        if TRACE {
            self.trace(|tracer, now| tracer.resumed(now));
        }
        loop {
            if self.turn == 0 {
                if self.is_turn_over()? {
                    let mut context = self.pause();
                    if let Some(helpers) = &mut self.helpers {
                        helpers.offer(self.program, &self.globals, &mut context);
                    }
                    self.others.add(context);
                    return Ok(Stop::Parked);
                }
                self.turn = TURN;
            }
            let function = self.now.frame.function;
            let op = &function.code[self.now.frame.position];
            self.now.frame.position += 1;
            if TRACE {
                self.trace(|tracer, now| tracer.before(now, op));
            }
            match op {
                Op::Const(d, value) => self.set(*d, value.copy()),
                Op::Copy(d, a) => {
                    let value = self.take(*a);
                    self.set(*d, value);
                }
                Op::LoadGlobal(d, global) => match &self.globals[*global] {
                    Value::Unset => {
                        let name = &self.program.globals[*global];
                        return Err(format!("'{name}' is read before it has a value"));
                    }
                    value => self.set(*d, value.clone()),
                },
                Op::StoreGlobal(global, a) => self.globals[*global] = self.take(*a),
                Op::Arithmetic(operation, d, a, b) => {
                    let result = calculate(*operation, self.number(*a), self.number(*b))?;
                    self.set(*d, result);
                }
                Op::ArithmeticWith(operation, d, a, b) => {
                    let result = calculate(*operation, self.number(*a), *b)?;
                    self.set(*d, result);
                }
                Op::Compare(comparison, d, a, b) => {
                    let result = compare(*comparison, self.get(*a), self.get(*b));
                    self.set(*d, Value::Boolean(result));
                }
                Op::CompareWith(comparison, d, a, b) => {
                    let result = compare(*comparison, self.get(*a), b);
                    self.set(*d, Value::Boolean(result));
                }
                Op::JumpIfCompared(comparison, wanted, a, b, target) => {
                    if compare(*comparison, self.get(*a), self.get(*b)) == *wanted {
                        self.count_transfer()?;
                        self.now.frame.position = *target;
                    }
                }
                Op::JumpIfComparedWith(comparison, wanted, a, b, target) => {
                    if compare(*comparison, self.get(*a), b) == *wanted {
                        self.count_transfer()?;
                        self.now.frame.position = *target;
                    }
                }
                Op::Negate(d, a) => self.set(*d, Value::Number(-self.number(*a))),
                Op::Equal(d, a, b) => {
                    let equal = self.get(*a) == self.get(*b);
                    self.set(*d, Value::Boolean(equal));
                }
                Op::NotEqual(d, a, b) => {
                    let different = self.get(*a) != self.get(*b);
                    self.set(*d, Value::Boolean(different));
                }
                Op::Not(d, a) => self.set(*d, Value::Boolean(!self.boolean(*a))),
                Op::Xor(d, a, b) => {
                    let different = self.boolean(*a) != self.boolean(*b);
                    self.set(*d, Value::Boolean(different));
                }
                Op::Text(d, a) => {
                    if let string @ Value::String(_) = self.get(*a) {
                        let string = string.clone();
                        self.set(*d, string);
                    } else {
                        let mut text = std::mem::take(&mut self.text);
                        text.clear();
                        let _ = match self.get(*a) {
                            Value::Number(number) => write!(text, "{number}"),
                            value => write!(text, "{value}"),
                        };
                        self.set(*d, Value::String(text.as_str().into()));
                        self.text = text;
                    }
                }
                Op::Concat(d, parts) => {
                    let mut text = std::mem::take(&mut self.text);
                    text.clear();
                    for part in parts {
                        text.push_str(self.string(*part));
                    }
                    self.set(*d, Value::String(text.as_str().into()));
                    self.text = text;
                }
                Op::Jump(target) => {
                    self.count_transfer()?;
                    self.now.frame.position = *target;
                }
                Op::JumpIf(wanted, condition, target) => {
                    if self.boolean(*condition) == *wanted {
                        self.count_transfer()?;
                        self.now.frame.position = *target;
                    }
                }
                Op::JumpIfNil(a, target) => {
                    if matches!(self.get(*a), Value::Nil) {
                        self.count_transfer()?;
                        self.now.frame.position = *target;
                    }
                }
                Op::Return(result) => {
                    let result = result.map(|source| self.take(source));
                    self.free_registers(self.now.frame.base);
                    let Some(caller) = self.now.callers.pop() else {
                        return Ok(Stop::Finished(result));
                    };
                    let finished = std::mem::replace(&mut self.now.frame, caller);
                    if let (Some(key), Some(value)) = (finished.memo, &result) {
                        let number = self.tracer.as_mut().map_or(0, |t| t.remember());
                        self.results.insert(*key, (value.clone(), number));
                    }
                    self.deliver(finished.destination, result)?;
                }
                Op::Trap(message) => return Err(message.to_string()),
                Op::Call(destination, function, arguments) => {
                    let base = self.now.registers.len();
                    self.push_all(arguments);
                    let destination =
                        destination.map_or(Destination::Nowhere, Destination::Register);
                    self.call(destination, *function, base)?;
                }
                Op::CallValue(destination, function, arguments) => {
                    let closure = self.closure(*function);
                    let base = self.now.registers.len();
                    self.push_all(arguments);
                    self.push_captures(&closure);
                    let destination =
                        destination.map_or(Destination::Nowhere, Destination::Register);
                    self.call(destination, closure.function, base)?;
                }
                Op::TailCall(function, arguments) => {
                    self.count_transfer()?;
                    self.tail_call(&self.program.functions[*function], arguments);
                }
                Op::Spawn(d, function, arguments) => {
                    let arguments = self.take_all(arguments);
                    let task = self.spawn(*function, arguments)?;
                    self.set(*d, task);
                }
                Op::SpawnValue(d, function, arguments) => {
                    let closure = self.closure(*function);
                    let mut arguments = self.take_all(arguments);
                    arguments.extend(held_values(&closure));
                    let task = self.spawn(closure.function, arguments)?;
                    self.set(*d, task);
                }
                Op::Wait(d, task) => {
                    let Value::Task(task) = self.get(*task) else {
                        unreachable!("the verifier checks the type of every operand");
                    };
                    self.check_wait(task)?;
                    match task.state() {
                        TaskState::Running => {
                            let task = task.clone();
                            // It looks again when the task is done.
                            self.now.frame.position -= 1;
                            let context = self.pause();
                            self.others.wait_for(task.number, context);
                            return Ok(Stop::Parked);
                        }
                        TaskState::Done(result) => {
                            if let (Some(d), Some(result)) = (d, result) {
                                self.set(*d, result);
                            }
                        }
                        TaskState::Failed(failure) => {
                            task.is_noticed.store(true, Ordering::Relaxed);
                            let message = failure.message.clone();
                            self.raised = Some(failure);
                            return Err(message);
                        }
                    }
                }
                Op::Stream(d, items, stages) => {
                    let Value::Array(items) = self.take(*items) else {
                        unreachable!("the verifier checks the type of every operand");
                    };
                    let stages: Vec<_> = stages
                        .iter()
                        .map(|(function, is_safe)| Stage {
                            function: self.closure(*function),
                            is_safe: *is_safe,
                        })
                        .collect();
                    let number = self.others.next_number();
                    let last = stages.last().map_or(0, |stage| stage.function.function);
                    let task = Task::new(number, Origin::Streamed(last), self.now.within);
                    self.advance(&Rc::new(Stream::new(task.clone(), items, stages)));
                    self.set(*d, Value::Task(task));
                }
                Op::Closure(d, function, captures) => {
                    let captures = captures
                        .iter()
                        .map(|capture| capture.map_or(Value::Unset, |source| self.take(source)))
                        .collect();
                    let name = self.program.functions[*function].name.clone();
                    self.set(*d, Value::closure(*function, name, captures));
                }
                Op::Cell(d, a) => {
                    let value = a.map_or(Value::Unset, |source| self.take(source));
                    self.set(*d, Value::cell(value));
                }
                Op::CellGet(d, cell) => {
                    let Value::Cell(cell) = self.get(*cell) else {
                        unreachable!("the verifier checks the type of every operand");
                    };
                    let value = cell.value.borrow().clone();
                    if matches!(value, Value::Unset) {
                        return Err(NO_VALUE_YET.to_string());
                    }
                    self.set(*d, value);
                }
                Op::CellSet(cell, a) => {
                    let value = self.take(*a);
                    let Value::Cell(cell) = self.get(*cell) else {
                        unreachable!("the verifier checks the type of every operand");
                    };
                    // The old value may own much, so drop it after the borrow.
                    drop(cell.value.replace(value));
                }
                Op::Active(d, a) => {
                    let value = self.take(*a);
                    let active = self.new_active(value, None);
                    self.set(*d, Value::Active(active));
                }
                Op::React(d, function, sources) => {
                    let function = self.closure(*function);
                    let sources: Vec<_> = sources.iter().map(|s| self.active(*s).clone()).collect();
                    let arguments: Vec<_> =
                        sources.iter().map(|s| s.value.borrow().clone()).collect();
                    let reaction = Destination::React(Box::new(Reaction {
                        register: *d,
                        function: function.clone(),
                        sources,
                    }));
                    let base = self.push_reaction(&function, arguments, None);
                    self.call(reaction, function.function, base)?;
                }
                Op::ActiveGet(d, active) => {
                    let value = self.active(*active).value.borrow().clone();
                    self.set(*d, value);
                }
                Op::ActiveSet(active, a) => {
                    let value = self.take(*a);
                    let current = self.active(*active).clone();
                    let update = Update {
                        current,
                        waiting: BTreeMap::new(),
                    };
                    self.deliver(Destination::Update(Box::new(update)), Some(value))?;
                }
                // A question from the command line gets its answer there, so
                // nobody else can ask.
                Op::System(_, SystemCall::Offer | SystemCall::Serve, _) if self.is_answering => {}
                Op::System(_, call, _) if self.now.within != 0 && !call.fits_in_update() => {
                    let name = crate::builtins::system_name(*call);
                    let name = name.replace("startUpdate", "update");
                    return Err(not_in_update(&name));
                }
                Op::System(d, SystemCall::StartUpdate, arguments) => {
                    let memory = self.memory(arguments[0]).clone();
                    let number = self.others.next_number();
                    let Some(update) = memory.ask(number, self.network.sender()) else {
                        self.sending.insert(number, *d);
                        let context = self.pause();
                        self.others.wait_for(number, context);
                        return Ok(Stop::Parked);
                    };
                    if let Some(d) = d {
                        self.set(*d, update.value());
                    }
                    self.now.update = Some(Box::new(update));
                    self.now.within = number;
                }
                // The compiler names these lines, so nobody gets this far.
                Op::System(_, call, _) if self.is_answering && !call.is_harmless() => {
                    let name = crate::builtins::system_name(*call);
                    return Err(format!("{name} isn't allowed while answering a question"));
                }
                Op::System(_, SystemCall::RefuseOption, arguments) => {
                    let (name, reason) = (self.get(arguments[0]), self.get(arguments[1]));
                    let name = name.to_string();
                    let message = match self.host.options.get(&name) {
                        Some(file) => format!("--{name} {}: {reason}", file.path),
                        None => format!("--{name}: {reason}"),
                    };
                    return Ok(self.give_up(message));
                }
                Op::System(_, SystemCall::Fail, arguments) => {
                    let reason = self.get(arguments[0]).to_string();
                    return Ok(self.give_up(reason));
                }
                Op::System(_, SystemCall::Sleep, arguments) => {
                    self.act(SystemCall::Sleep, arguments, |_| Ok(()))?;
                    let Value::Duration(duration) = self.get(arguments[0]) else {
                        unreachable!("the verifier checks the type of every operand");
                    };
                    let nanoseconds = duration.nanoseconds();
                    if nanoseconds > 0 {
                        let context = self.pause();
                        self.others.sleep(nanoseconds, self.transfers, context);
                        return Ok(Stop::Parked);
                    }
                }
                Op::System(_, SystemCall::Serve, arguments) => {
                    let number = self.others.next_number();
                    self.serve(number, arguments)?;
                    let context = self.pause();
                    self.others.wait_for(number, context);
                    return Ok(Stop::Parked);
                }
                Op::System(_, SystemCall::Offer, arguments) => {
                    let number = self.others.next_number();
                    self.offer(number, arguments)?;
                    let context = self.pause();
                    self.others.wait_for(number, context);
                    return Ok(Stop::Parked);
                }
                Op::System(d, call @ (SystemCall::Respond | SystemCall::Attempt), arguments) => {
                    let number = self.others.next_number();
                    let calls = match call {
                        SystemCall::Respond => self.respond_to_agent(number, arguments),
                        _ => vec![self.attempt(number, arguments)?],
                    };
                    self.sending.insert(number, *d);
                    let context = self.pause();
                    self.others.wait_for(number, context);
                    // Only now, since one can fail at once.
                    for (function, argument, reply) in calls {
                        self.start_reply(&function, argument, reply);
                    }
                    return Ok(Stop::Parked);
                }
                Op::System(d, SystemCall::Send, arguments) => {
                    let number = self.others.next_number();
                    self.send(number, arguments)?;
                    self.sending.insert(number, *d);
                    let context = self.pause();
                    self.others.wait_for(number, context);
                    return Ok(Stop::Parked);
                }
                Op::System(d, SystemCall::Admit, arguments) => {
                    let (Value::Limiter(limiter), Value::String(key)) =
                        (self.get(arguments[0]), self.get(arguments[1]))
                    else {
                        unreachable!("the verifier checks the type of every operand");
                    };
                    let (limiter, key) = (limiter.clone(), key.clone());
                    let number = self.others.next_number();
                    let Some(pass) = self.admit(&limiter, &key, number, arguments)? else {
                        self.sending.insert(number, *d);
                        let context = self.pause();
                        self.others.wait_for(number, context);
                        return Ok(Stop::Parked);
                    };
                    if let Some(d) = d {
                        self.set(*d, Value::Pass(Arc::new(pass)));
                    }
                }
                Op::System(d, call, arguments) => {
                    let result = self.system(*call, arguments)?;
                    if let Some(d) = d {
                        self.set(*d, result);
                    }
                }
                Op::Native(d, native, arguments) => {
                    let start = self.now.registers.len();
                    self.push_all(arguments);
                    let result = native(&mut self.now.registers[start..]);
                    self.free_registers(start);
                    self.set(*d, result?);
                }
                Op::Array(d, items) => {
                    let items = self.take_all(items);
                    self.set(*d, Value::array(items));
                }
                Op::Map(d, pairs) => {
                    let mut entries = BTreeMap::new();
                    for (key, value) in pairs {
                        let key = map_key(&self.take(*key))?;
                        entries.insert(key, self.take(*value));
                    }
                    self.set(*d, Value::map(entries));
                }
                Op::Struct(d, ty, fields) => {
                    let fields = self.take_all(fields).into();
                    self.set(*d, Value::structure(ty.clone(), fields));
                }
                Op::Get(d, root, steps) => {
                    let root = self.get(*root);
                    let cell = match root {
                        Value::Cell(cell) => Some(cell.value.borrow()),
                        _ => None,
                    };
                    let mut value = cell.as_deref().unwrap_or(root);
                    for step in steps {
                        value = self.read_step(value, *step)?;
                    }
                    let value = value.clone();
                    drop(cell);
                    self.set(*d, value);
                }
                Op::Set(root, steps, a) => {
                    let value = self.take(*a);
                    // Out of its register, so that the steps can read others.
                    let position = self.now.frame.base + *root as usize;
                    let mut root =
                        std::mem::replace(&mut self.now.registers[position], Value::Unset);
                    match &root {
                        Value::Cell(cell) => {
                            let mut inner = cell.value.replace(Value::Unset);
                            self.write_path(&mut inner, steps, value)?;
                            cell.value.replace(inner);
                        }
                        _ => self.write_path(&mut root, steps, value)?,
                    }
                    self.now.registers[position] = root;
                }
                Op::Is(d, a, check) => {
                    let result = check.accepts(self.get(*a));
                    self.set(*d, Value::Boolean(result));
                }
                Op::Check(d, a, check) => {
                    let (check, wanted) = &**check;
                    let value = self.take(*a);
                    if !check.accepts(&value) {
                        return Err(match value {
                            Value::Nil => NIL.to_string(),
                            _ => format!("expected {wanted}, found {}", value.kind()),
                        });
                    }
                    self.set(*d, value);
                }
            }
            if TRACE {
                self.trace(|tracer, now| tracer.after(now, op));
            }
        }
    }

    /// Whether the running task has to let others go on after its last jump or
    /// call.
    // As a part of the loop over the instructions, it makes calls 20% slower.
    #[inline(never)]
    fn is_turn_over(&mut self) -> Result<bool, String> {
        if let Some(errand) = &self.errand {
            return match errand.report(self.now.size()) {
                true => Ok(false),
                false => Err("nobody wants the result".to_string()),
            };
        }
        let must_end = self.jobs.look();
        if self.again > 0 {
            let job = self.now.job.as_ref();
            if must_end && job.is_some_and(|job| self.jobs.has_ended(job)) {
                self.again = 0;
                return Ok(true);
            }
            self.again -= 1;
            return Ok(false);
        }
        self.receive(true);
        Ok(must_end || self.given_up.is_some() || self.others.has_ready(self.transfers))
    }

    /// Lets the running task have its turn, if a helper goes on with it. `None`
    /// if it isn't away, or not any more.
    fn follow(&mut self) -> Option<Stop> {
        loop {
            let away = self.now.away.as_mut()?;
            // Whether it could meet a limit is only clear on this thread.
            let is_free = self.others.frames + away.size.frames + (TURN as usize)
                < self.limits.frames
                && self.others.registers + away.size.registers + self.turn_registers
                    < self.limits.registers
                && self.limits.transfers - self.transfers > TURN;
            let turn = match is_free {
                true => away.next(self.program),
                false => Turn::Again(away.turns()),
            };
            match turn {
                Turn::Full => {
                    self.transfers += TURN;
                    self.receive(true);
                    let must_end = self.jobs.look();
                    if must_end || self.given_up.is_some() || self.others.has_ready(self.transfers)
                    {
                        let context = self.pause();
                        self.others.add(context);
                        return Some(Stop::Parked);
                    }
                }
                Turn::Last(transfers, result) => {
                    self.transfers += transfers;
                    return Some(Stop::Finished(result));
                }
                Turn::Again(turns) => {
                    // It counts them again on the way.
                    self.transfers -= turns as u64 * TURN;
                    self.again = turns;
                    self.now.away = None;
                }
            }
        }
    }

    fn count_transfer(&mut self) -> Result<(), String> {
        if self.transfers == self.limits.transfers {
            return Err("the program ran for too long".to_string());
        }
        self.transfers += 1;
        self.turn = self.turn.saturating_sub(1);
        Ok(())
    }

    fn push_all(&mut self, sources: &[Source]) {
        for source in sources {
            let value = self.take(*source);
            self.now.registers.push(value);
        }
    }

    /// Puts what a closure holds after the arguments of its call.
    fn push_captures(&mut self, closure: &Arc<Closure>) {
        self.now.registers.extend(held_values(closure));
    }

    /// Prepares the call that computes a derived variable, and returns where
    /// its registers start.
    ///
    /// `variable` is the order of the one to update, if it isn't new.
    fn push_reaction(
        &mut self,
        function: &Arc<Closure>,
        arguments: Vec<Value>,
        variable: Option<u64>,
    ) -> usize {
        self.trace(|tracer, now| tracer.reaction(now, function, &arguments, variable));
        let base = self.now.registers.len();
        self.now.registers.extend(arguments);
        self.push_captures(function);
        base
    }

    /// Calls a function whose arguments and captures are the registers from
    /// `base` on.
    fn call(
        &mut self,
        destination: Destination,
        function: usize,
        base: usize,
    ) -> Result<(), String> {
        match self.enter(destination, function, base)? {
            Some((destination, result)) => self.deliver(destination, Some(result)),
            None => Ok(()),
        }
    }

    /// Starts a call. If its result is already known, nothing runs, and this
    /// returns the result and where it goes.
    fn enter(
        &mut self,
        destination: Destination,
        index: usize,
        base: usize,
    ) -> Result<Option<(Destination, Value)>, String> {
        self.count_transfer()?;
        let function = &self.program.functions[index];
        let mut memo = None;
        if function.is_memo {
            let key = MemoKey {
                function: index,
                arguments: self.now.registers[base..]
                    .iter()
                    .map(current_value)
                    .collect(),
            };
            if let Some((result, number)) = self.results.get(&key) {
                let (result, number) = (result.clone(), *number);
                self.now.registers.truncate(base);
                self.trace(|tracer, now| tracer.kept(now, index, &result, number));
                return Ok(Some((destination, result)));
            }
            memo = Some(Box::new(key));
        }
        // The running call counts too, besides its callers.
        if self.others.frames + self.now.callers.len() + 1 >= self.limits.frames
            || self.others.registers + base + function.register_count > self.limits.registers
        {
            return Err("too many nested calls".to_string());
        }
        self.now
            .registers
            .resize(base + function.register_count, Value::Unset);
        let callee = Frame {
            function,
            position: 0,
            base,
            destination,
            memo,
        };
        self.now
            .callers
            .push(std::mem::replace(&mut self.now.frame, callee));
        Ok(None)
    }

    /// Puts the result of a call where it belongs. An update may need another
    /// call for that, which this starts.
    fn deliver(
        &mut self,
        mut destination: Destination,
        mut result: Option<Value>,
    ) -> Result<(), String> {
        loop {
            let Some(value) = result else { return Ok(()) };
            let mut update = match destination {
                Destination::Nowhere => return Ok(()),
                Destination::Register(register) => {
                    self.set(register, value);
                    return Ok(());
                }
                Destination::React(reaction) => {
                    self.finish_reaction(*reaction, value);
                    return Ok(());
                }
                Destination::Update(update) => update,
            };
            self.trace(|tracer, now| tracer.updated(now, &update.current, &value));
            for (dependent, argument) in update.current.dependents.borrow().iter() {
                if let Some((_, arguments)) = &dependent.derived {
                    arguments.borrow_mut()[*argument] = value.clone();
                }
                update.waiting.insert(dependent.order, dependent.clone());
            }
            drop(update.current.value.replace(value));
            let Some((_, next)) = update.waiting.pop_first() else {
                return Ok(());
            };
            let Some((function, arguments)) = &next.derived else {
                unreachable!("only a derived variable depends on others");
            };
            let function = function.clone();
            let arguments = arguments.borrow().clone();
            let order = next.order;
            update.current = next;
            let base = self.push_reaction(&function, arguments, Some(order));
            match self.enter(Destination::Update(update), function.function, base)? {
                Some((again, known)) => (destination, result) = (again, Some(known)),
                None => return Ok(()),
            }
        }
    }

    fn new_active(
        &mut self,
        value: Value,
        derived: Option<(Arc<Closure>, Slot<Vec<Value>>)>,
    ) -> Arc<Active> {
        self.actives += 1;
        Active::new(self.actives, value, derived)
    }

    fn finish_reaction(&mut self, reaction: Reaction, value: Value) {
        let Reaction {
            register,
            function,
            sources,
        } = reaction;
        let arguments = sources.iter().map(|s| s.value.borrow().clone()).collect();
        let active = self.new_active(value, Some((function, Slot::new(arguments))));
        for (argument, source) in sources.iter().enumerate() {
            let mut dependents = source.dependents.borrow_mut();
            dependents.push((active.clone(), argument));
        }
        self.set(register, Value::Active(active));
    }

    /// Reuses the running call's frame, so it needs no limit.
    fn tail_call(&mut self, function: &'a Function, arguments: &[Source]) {
        // Copy every argument before replacing any: one may be another's source.
        let copies = self.now.registers.len();
        self.push_all(arguments);
        let base = self.now.frame.base;
        let end = base + function.register_count;
        if end <= copies {
            // As in a loop: everything fits where the running call is.
            for index in 0..arguments.len() {
                self.now.registers.swap(base + index, copies + index);
            }
            self.free_registers(end);
            for register in &mut self.now.registers[base + arguments.len()..] {
                std::mem::replace(register, Value::Unset).discard();
            }
        } else {
            self.now.registers.drain(base..copies);
            self.now.registers.resize(end, Value::Unset);
        }
        self.now.frame.function = function;
        self.now.frame.position = 0;
    }

    #[inline]
    fn read_step<'v>(&self, value: &'v Value, step: Step) -> Result<&'v Value, String> {
        match (value, step) {
            (Value::Struct(value), Step::Field(index)) => Ok(&value.fields[index]),
            (Value::Array(array), Step::Item(index)) => {
                let index = array_index(self.number(index), array.items.len())?;
                Ok(&array.items[index])
            }
            (Value::Map(map), Step::Item(key)) => {
                let key = map_key(self.get(key))?;
                map.entries.get(&key).ok_or_else(|| missing_key(&key))
            }
            (Value::Nil, _) => Err(NIL.to_string()),
            _ => unreachable!("the verifier checks the type of every level"),
        }
    }

    /// Replaces the value at the end of a path. `make_mut` copies each level
    /// that is shared, and only that level.
    fn write_path(&self, root: &mut Value, steps: &[Step], value: Value) -> Result<(), String> {
        let mut target = root;
        for (position, step) in steps.iter().enumerate() {
            target = match (target, *step) {
                (Value::Struct(value), Step::Field(index)) => {
                    &mut Arc::make_mut(value).fields[index]
                }
                (Value::Array(array), Step::Item(index)) => {
                    let index = array_index(self.number(index), array.items.len())?;
                    &mut Arc::make_mut(array).items.own()[index]
                }
                (Value::Map(map), Step::Item(key)) => {
                    let key = map_key(self.get(key))?;
                    if position + 1 == steps.len() {
                        Arc::make_mut(map).entries.insert(key, value);
                        return Ok(());
                    }
                    let entry = Arc::make_mut(map).entries.get_mut(&key);
                    entry.ok_or_else(|| missing_key(&key))?
                }
                (Value::Nil, _) => return Err(NIL.to_string()),
                _ => unreachable!("the verifier checks the type of every level"),
            };
        }
        *target = value;
        Ok(())
    }

    /// The result is nil for a call that returns nothing.
    fn system(&mut self, call: SystemCall, arguments: &[Register]) -> Result<Value, String> {
        use SystemCall::{LogError, LogExport, LogInfo, LogWarn, Now, Random, Since, Today};
        match call {
            _ if self.host.tape.is_none() => self.perform(call, arguments),
            LogInfo | LogWarn | LogError | LogExport | SystemCall::WriteFile => {
                self.act(call, arguments, |machine| {
                    machine.perform(call, arguments).map(drop)
                })?;
                Ok(Value::Nil)
            }
            Now | Today | Since | Random | SystemCall::OptionFile => {
                let answer = self.ask(call, arguments, None, |machine| {
                    machine.perform(call, arguments).map(Answer::Value)
                })?;
                let Answer::Value(value) = answer else {
                    unreachable!("a recording has the answer that the call needs");
                };
                Ok(value)
            }
            // They only build something for the program.
            _ => self.perform(call, arguments),
        }
    }

    /// Asks the world outside for something, or the recording. The number is
    /// for an answer that comes later.
    fn ask(
        &mut self,
        call: SystemCall,
        arguments: &[Register],
        number: Option<u64>,
        live: impl FnOnce(&mut Self) -> Result<Answer, String>,
    ) -> Result<Answer, String> {
        if self.host.tape.is_none() {
            return live(self);
        }
        let asked = self.describe_call(call, arguments);
        if let Some(Tape::Replay(replayer)) = &mut self.host.tape {
            return replayer.ask(&asked, number);
        }
        let answer = live(self);
        if let Some(Tape::Record(recorder)) = &mut self.host.tape {
            let number = number.filter(|_| matches!(answer, Ok(Answer::Later)));
            recorder.call(&asked, number, &answer);
        }
        answer
    }

    /// Does something outside that has no answer. In a replay, it is up to
    /// `live` to leave that out.
    fn act(
        &mut self,
        call: SystemCall,
        arguments: &[Register],
        live: impl FnOnce(&mut Self) -> Result<(), String>,
    ) -> Result<(), String> {
        if self.host.tape.is_none() {
            return live(self);
        }
        let done = self.describe_call(call, arguments);
        let result = live(self);
        match &mut self.host.tape {
            Some(Tape::Replay(replayer)) => result.and(replayer.act(&done)),
            Some(Tape::Record(recorder)) => {
                let answer = result.clone().map(|()| Answer::Value(Value::Nil));
                recorder.call(&done, None, &answer);
                result
            }
            None => result,
        }
    }

    /// Describes a call for a recording.
    fn describe_call(&self, call: SystemCall, arguments: &[Register]) -> Call {
        let text = |index: usize| self.get(arguments[index]).to_string();
        let arguments = match call {
            SystemCall::LogExport => {
                let value = self.get(arguments[0]);
                vec![json::write(value).unwrap_or_else(|_| value.to_string())]
            }
            // The routes are the program's own, and a request names its route.
            SystemCall::Serve => vec![text(1)],
            SystemCall::Admit => vec![text(1)],
            // Without the client's headers, which can hold keys.
            SystemCall::Send => {
                let Value::Client(client) = self.get(arguments[0]) else {
                    unreachable!("the verifier checks the type of every operand");
                };
                vec![text(1), client.url(self.string(arguments[2])), text(3)]
            }
            _ => (0..arguments.len()).map(text).collect(),
        };
        // A function without lines was made by the compiler.
        let mut frames = std::iter::once(&self.now.frame).chain(self.now.callers.iter().rev());
        let location = frames.find_map(|f| f.function.location(f.position.saturating_sub(1)));
        let place = match location {
            Some(location) => {
                format!("{}:{}", self.program.files[location.file], location.line)
            }
            None => self.now.frame.function.name.to_string(),
        };
        Call {
            call,
            arguments,
            place,
            request: self.now.request,
        }
    }

    /// Lets a limiter decide. `None` if the decision comes later.
    fn admit(
        &mut self,
        limiter: &Arc<Limiter>,
        key: &Arc<str>,
        number: u64,
        arguments: &[Register],
    ) -> Result<Option<Pass>, String> {
        if let Limiter::Concurrency(_) = **limiter {
            // It only depends on the program and its requests.
            return Ok(limiter.admit(key, number, self.network.sender()));
        }
        let answer = self.ask(SystemCall::Admit, arguments, Some(number), |machine| {
            let pass = limiter.admit(key, number, machine.network.sender());
            Ok(pass.map_or(Answer::Later, |pass| Answer::Decision(pass.decision)))
        })?;
        Ok(match answer {
            Answer::Decision(decision) => Some(Decision::into(decision)),
            _ => None,
        })
    }

    fn perform(&mut self, call: SystemCall, arguments: &[Register]) -> Result<Value, String> {
        let host = &mut self.host;
        let get =
            |index: usize| &self.now.registers[self.now.frame.base + arguments[index] as usize];
        match call {
            SystemCall::LogInfo => host.log("INFO", get(0), get(1))?,
            SystemCall::LogWarn => host.log("WARN", get(0), get(1))?,
            SystemCall::LogError => host.log("ERROR", get(0), get(1))?,
            SystemCall::LogExport => host.export(get(0))?,
            SystemCall::Now => return host.now().map(Value::Instant),
            SystemCall::Today => return Ok(Value::Date(host.now()?.date())),
            SystemCall::Random => return Ok(Value::Number(host.random())),
            SystemCall::Since => {
                let Value::Instant(start) = get(0) else {
                    unreachable!("the verifier checks the type of every operand");
                };
                return Ok(Value::Duration(host.now()?.since(*start)));
            }
            SystemCall::OptionFile => {
                let file = host.options.get(&get(0).to_string());
                return Ok(file.map_or(Value::Nil, |file| Value::String(file.text.clone())));
            }
            SystemCall::WriteFile => {
                let (Value::String(path), Value::String(text)) = (get(0), get(1)) else {
                    unreachable!("the verifier checks the type of every operand");
                };
                host.write_file(path, text)?;
            }
            SystemCall::NewRouter => return Ok(Value::Router(Router::new())),
            SystemCall::AddRoute => {
                let (Value::String(method), Value::String(path)) = (get(1), get(2)) else {
                    unreachable!("the verifier checks the type of every operand");
                };
                let route = (method.clone(), path.clone(), get(3).clone());
                router(get(0)).routes.borrow_mut().push(route);
            }
            SystemCall::AddFolder => {
                let (Value::String(prefix), Value::String(folder)) = (get(1), get(2)) else {
                    unreachable!("the verifier checks the type of every operand");
                };
                let folder = (prefix.clone(), folder.clone());
                router(get(0)).folders.borrow_mut().push(folder);
            }
            SystemCall::AddMiddleware => {
                router(get(0)).middleware.borrow_mut().push(get(1).clone());
            }
            SystemCall::Handlers => return Ok(Value::array(router(get(0)).handlers())),
            SystemCall::Middleware => {
                return Ok(Value::array(router(get(0)).middleware.borrow().clone()));
            }
            SystemCall::NewClient => {
                let Value::String(base) = get(0) else {
                    unreachable!("the verifier checks the type of every operand");
                };
                let client = Client::new(base, http_values::read_headers(get(1)))?;
                return Ok(Value::Client(Arc::new(client)));
            }
            SystemCall::LimitRate => {
                let limiter = Limiter::rate(number(get(0)), number(get(1)))?;
                return Ok(Value::Limiter(limiter));
            }
            SystemCall::LimitConcurrency => {
                return Ok(Value::Limiter(Limiter::concurrency(number(get(0)))?));
            }
            SystemCall::LimitSharedRate => {
                let limiter = Limiter::shared(number(get(0)), number(get(1)))?;
                return Ok(Value::Limiter(limiter));
            }
            SystemCall::Kept => {
                let notes = self.host.notes.as_ref();
                let kept = notes.map(|notes| notes.kept(&get(0).to_string()));
                return Ok(Value::array(kept.unwrap_or_default()));
            }
            SystemCall::Keep | SystemCall::ReplaceKept | SystemCall::Tell => {
                let first = get(0).clone();
                let texts = arguments.get(1).map(|_| get(1).clone());
                let Some(notes) = self.host.notes.clone() else {
                    return Ok(Value::Nil);
                };
                let mut alone = Pending::default();
                let pending = match &mut self.now.update {
                    Some(update) => &mut update.pending,
                    None if self.now.within != 0 => {
                        let name = crate::builtins::system_name(call);
                        return Err(format!("{name} isn't allowed in a task of shared.update"));
                    }
                    None => &mut alone,
                };
                match texts {
                    Some(texts) => pending.note(&first, &texts)?,
                    None => pending.tell(&first),
                }
                if !alone.is_empty() {
                    notes.write(&alone)?;
                }
            }
            SystemCall::NewShared => return Ok(Value::Shared(Memory::new(get(0).clone()))),
            SystemCall::ReadShared => return Ok(self.memory(arguments[0]).read()),
            SystemCall::EndUpdate => {
                let (memory, value) = (self.memory(arguments[0]).clone(), get(1).clone());
                let update = self.now.update.take();
                let update = update.ok_or("no update of a shared value has begun")?;
                if !update.is_of(&memory) {
                    let message =
                        "this is another shared value than the one whose update has begun";
                    return Err(message.to_string());
                }
                self.now.within = 0;
                if let Some(notes) = &self.host.notes {
                    notes.write(&update.pending)?;
                }
                update.finish(value);
            }
            SystemCall::Refusal => {
                let types = self.http_types();
                return Ok(http_values::refusal(
                    &types.response,
                    &pass(get(0)).decision,
                ));
            }
            SystemCall::Finish => {
                let pass = pass(get(0));
                pass.finish();
                return Ok(http_values::with_headers(get(1).clone(), &pass.decision));
            }
            SystemCall::Prepare => {
                if self.host.tape.is_some() {
                    return Err(NOT_RECORDED.to_string());
                }
                let Value::Array(tools) = get(0) else {
                    unreachable!("the verifier checks the type of every operand");
                };
                let (catalog, _) = mcp::read_tools(&tools.items, &get(1).to_string())?;
                let limit = mcp::read_limit(number(get(2)))?;
                let name = mcp::name_of(self.program.files.first().map(Path::new));
                let tools = Tools::new(name, catalog, self.host.is_watched, limit);
                return Ok(Value::Tools(Arc::new(tools)));
            }
            SystemCall::Sleep
            | SystemCall::Serve
            | SystemCall::Offer
            | SystemCall::RefuseOption
            | SystemCall::Fail
            | SystemCall::Respond
            | SystemCall::Attempt
            | SystemCall::Send
            | SystemCall::Admit
            | SystemCall::StartUpdate => {
                unreachable!("execute handles these")
            }
        }
        Ok(Value::Nil)
    }

    /// Answers a request with a message of an agent, through the tools that are
    /// prepared for that. Returns the calls in it, each for a task of its own.
    fn respond_to_agent(&self, number: u64, arguments: &[Register]) -> Vec<(Value, Value, Reply)> {
        let [Value::Tools(tools), Value::Array(all), request] =
            [0, 1, 2].map(|index| self.get(arguments[index]))
        else {
            unreachable!("the verifier checks the type of every operand");
        };
        let (headers, body) = http_values::headers_and_body(request);
        let output = Output::Task(self.network.sender(), number);
        let calls = tools.receive(body, &headers, output).into_iter();
        let start = |(position, call): (usize, mcp::Call)| {
            let end = End::new(tools.limit, call.reply.is_cancelled.clone());
            let agent = Agent {
                reply: call.reply,
                end,
                _pending: None,
            };
            let reply = Reply {
                number: self.now.request,
                to: Asker::Agent(Rc::new(agent)),
            };
            let function = mcp::function_of(&all.items[position]).clone();
            (function, Value::String(call.arguments.into()), reply)
        };
        calls.map(start).collect()
    }

    /// Calls the handler of a request as a task of its own, so that a failure
    /// or a limit only ends that. The arguments are the handler, the request
    /// and the seconds it may take.
    fn attempt(
        &self,
        number: u64,
        arguments: &[Register],
    ) -> Result<(Value, Value, Reply), String> {
        let limit = self.number(arguments[2]);
        let limit = mcp::read_seconds(limit).ok_or_else(|| {
            format!("a request may take from 0.001 to 86400 seconds, and not {limit}")
        })?;
        // A replay takes another time, so it would end other requests.
        let end = self
            .host
            .tape
            .is_none()
            .then(|| End::new(limit, Arc::default()));
        let reply = Reply {
            number: self.now.request,
            to: Asker::Handler(number, end),
        };
        let handler = self.get(arguments[0]).clone();
        let request = self.get(arguments[1]).clone();
        Ok((handler, request, reply))
    }

    /// Starts a server. Its arguments are a router, the port, the functions
    /// that answer the router's routes, the address, the name of the variable
    /// with a token, whether everybody may come without one, and whether other
    /// websites are kept out.
    fn serve(&mut self, number: u64, arguments: &[Register]) -> Result<(), String> {
        let router = router(self.get(arguments[0]));
        let Value::Array(handlers) = self.get(arguments[2]) else {
            unreachable!("the verifier checks the type of every operand");
        };
        let mut routes = Routes::default();
        for (method, path, _) in &*router.routes.borrow() {
            routes.add(method, path)?;
        }
        for (prefix, folder) in &*router.folders.borrow() {
            routes.add_folder(prefix, folder)?;
        }
        if handlers.items.len() != routes.routes.len() {
            return Err("a server needs one function for each route".to_string());
        }
        let handlers = handlers.items.to_vec();
        if let Some(tape) = &mut self.host.tape {
            let names = routes.routes.iter();
            let names = names.map(|route| format!("{} {}", route.method, route.pattern.text()));
            tape.serve(names.collect());
        }
        let port = self.number(arguments[1]);
        self.ask(SystemCall::Serve, arguments, None, |machine| {
            let port = machine.host.port(port)?;
            let host = guard::read_host(machine.string(arguments[3]))?;
            let guard = Guard::new(
                host,
                machine.string(arguments[4]),
                machine.boolean(arguments[5]),
                machine.boolean(arguments[6]),
            )?;
            let address = SocketAddr::new(host, port);
            machine.listen(&handlers, |desk, index, events| {
                server::listen(address, guard, routes, desk, index, events)
            })?;
            Ok(Answer::Value(Value::Nil))
        })?;
        self.servers.push(Some(Server { handlers, number }));
        Ok(())
    }

    /// Offers tools to agents on standard input and output, until the input
    /// ends. Its arguments are the tools, what they are for, and how many
    /// seconds a call may take.
    fn offer(&mut self, number: u64, arguments: &[Register]) -> Result<(), String> {
        if self.host.tape.is_some() {
            return Err(NOT_RECORDED.to_string());
        }
        let Value::Array(tools) = self.get(arguments[0]) else {
            unreachable!("the verifier checks the type of every operand");
        };
        let (catalog, handlers) = mcp::read_tools(&tools.items, self.string(arguments[1]))?;
        let limit = mcp::read_limit(self.number(arguments[2]))?;
        let name = mcp::name_of(self.program.files.first().map(Path::new));
        let conversation = Conversation::new(name, Arc::new(catalog), self.host.is_watched);
        self.listen(&handlers, |desk, index, events| {
            conversation.listen(limit, desk, index, events)
        })?;
        self.servers.push(Some(Server { handlers, number }));
        Ok(())
    }

    /// Starts the threads of a server: one that takes the requests, and those
    /// that answer, unless this one has to do that.
    fn listen(
        &mut self,
        handlers: &[Value],
        take: impl FnOnce(Desk, usize, Sender<Event>) -> Result<(), String>,
    ) -> Result<(), String> {
        let index = self.servers.len();
        let events = self.network.sender();
        let Some((threads, order)) = self.share_work(handlers) else {
            let desk = Desk::new(index, [events.clone()]);
            return take(desk, index, events);
        };
        let shared = self.host.share()?;
        let networks: Vec<_> = (0..threads.count).map(|_| Network::default()).collect();
        // For each of them, it is the only server.
        let desk = Desk::new(0, networks.iter().map(Network::sender));
        take(desk, index, events)?;
        let workers = Workers::start(&threads.text, order, networks, &shared, self.limits)
            .map_err(|error| format!("cannot start the server: {error}"))?;
        self.workers.push(workers);
        Ok(())
    }

    /// What other threads need to answer requests, if they can. A trace or a
    /// recording has to show all in one order.
    fn share_work(&self, handlers: &[Value]) -> Option<(Threads, Order)> {
        let threads = self.host.threads.clone()?;
        let is_main = matches!(self.now.role, Role::Main);
        if self.tracer.is_some() || self.host.tape.is_some() {
            return None;
        }
        let order = Order::new(self.program, &self.globals, handlers, is_main)?;
        Some((threads, order))
    }

    /// Sends a request to another server. Its arguments are a client, the
    /// method, the path and the body.
    fn send(&mut self, number: u64, arguments: &[Register]) -> Result<(), String> {
        self.ask(SystemCall::Send, arguments, Some(number), |machine| {
            let Value::Client(client) = machine.get(arguments[0]) else {
                unreachable!("the verifier checks the type of every operand");
            };
            let [method, path, body] = [1, 2, 3].map(|index| machine.string(arguments[index]));
            client.send(method, path, body, number, machine.network.sender())?;
            Ok(Answer::Later)
        })
        .map(drop)
    }

    /// Describes an error with the active calls, innermost first. If it comes
    /// from another task, the calls of that one come before.
    fn describe_failure(&mut self, message: String) -> Failure {
        let describe = |frame: &Frame| {
            let function = frame.function;
            // The position has moved past the instruction that is running.
            match function.location(frame.position.saturating_sub(1)) {
                Some(location) => format!(
                    "at {} ({}:{})",
                    function.name, self.program.files[location.file], location.line
                ),
                None => format!("at {}", function.name),
            }
        };
        let mut calls = match self.raised.take() {
            Some(failure) => failure.calls.clone(),
            None => Calls::default(),
        };
        // A function that says nothing about where it comes from was made by
        // the compiler, and would mean nothing to the reader.
        let is_shown = |frame: &&Frame| !frame.function.locations.is_empty();
        let callers = self.now.callers.iter().rev().filter(is_shown);
        calls.extend(std::iter::once(&self.now.frame).chain(callers), describe);
        Failure { message, calls }
    }
}

/// What a function that computes a shared value can't do.
fn not_in_update(what: &str) -> String {
    format!("{what} isn't allowed in the function of shared.update, which can only compute")
}

#[inline]
fn calculate(operation: Arithmetic, a: Number, b: Number) -> Result<Value, String> {
    let result = match operation {
        Arithmetic::Add => a.checked_add(b),
        Arithmetic::Sub => a.checked_sub(b),
        Arithmetic::Mul => a.checked_mul(b),
        Arithmetic::Div => a.checked_div(b),
        Arithmetic::Mod => a.checked_rem(b),
        Arithmetic::Pow => a.checked_pow(b),
    };
    result.map(Value::Number).map_err(|e| e.to_string())
}

/// All but `Eq` are only for two numbers or two texts.
#[inline]
fn compare(comparison: Comparison, a: &Value, b: &Value) -> bool {
    match (comparison, a, b) {
        (Comparison::Eq, Value::Number(a), Value::Number(b)) => a == b,
        (Comparison::Eq, a, b) => a == b,
        (comparison, Value::String(a), Value::String(b)) => compare_texts(comparison, a, b),
        (Comparison::Lt, a, b) => number(a) < number(b),
        (Comparison::Le, a, b) => number(a) <= number(b),
        (Comparison::Gt, a, b) => number(a) > number(b),
        (Comparison::Ge, a, b) => number(a) >= number(b),
    }
}

/// The bytes of UTF-8 have the same order as the code points that they stand
/// for.
#[inline(never)]
fn compare_texts(comparison: Comparison, a: &str, b: &str) -> bool {
    match comparison {
        Comparison::Eq => a == b,
        Comparison::Lt => a < b,
        Comparison::Le => a <= b,
        Comparison::Gt => a > b,
        Comparison::Ge => a >= b,
    }
}

#[inline]
fn number(value: &Value) -> Number {
    match value {
        Value::Number(number) => *number,
        other => unreachable!("expected a Number, found {other:?}"),
    }
}

fn pass(value: &Value) -> &Pass {
    match value {
        Value::Pass(pass) => pass,
        other => unreachable!("expected a pass, found {other:?}"),
    }
}

fn router(value: &Value) -> &Router {
    match value {
        Value::Router(router) => router,
        other => unreachable!("expected a router, found {other:?}"),
    }
}

/// What a closure holds, for a call of its function.
fn held_values(closure: &Arc<Closure>) -> impl Iterator<Item = Value> {
    closure.captures.iter().map(|value| match value {
        Value::Unset => Value::Closure(closure.clone()),
        value => value.clone(),
    })
}

/// What a memo function's result depends on: for a shared variable, what it
/// holds now.
fn current_value(value: &Value) -> Value {
    match value {
        Value::Cell(cell) => cell.value.borrow().clone(),
        Value::Active(active) => active.value.borrow().clone(),
        value => value.clone(),
    }
}

const NIL: &str = "value is nil";
const NO_VALUE_YET: &str = "a variable is read before it has a value";

fn missing_key(key: &Key) -> String {
    match key {
        Key::Number(number) => format!("key not found: {number}"),
        Key::String(text) => format!("key not found: {text:?}"),
    }
}

fn array_index(index: Number, length: usize) -> Result<usize, String> {
    match position(index)? {
        place if place >= length => {
            let items = if length == 1 { "item" } else { "items" };
            Err(format!("index out of range: {index} of {length} {items}"))
        }
        place => Ok(place),
    }
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::{AtomicBool, Ordering};
    use std::time::Duration;

    use super::*;
    use crate::verify::load;

    /// `main` sleeps for 300 milliseconds, while the tests' own tasks run.
    const PROGRAM: &str = ".il 1
.file 0 \"t.caja\"
.needs log, time
.entry @main
.func @spin(%n: Number) -> Number
  .loc 0 2
again:
  jmp again
.end
.func @nap(%n: Number) -> Number
  .reg %d: Duration
  .loc 0 4
  native %d, time.milliseconds(%n)
  .loc 0 5
  sys _, time.sleep(%d)
  ret %n
.end
.func @wait_for(%t: Task<Number>) -> Number
  .reg %n: Number
  .loc 0 7
  result %n, %t
  ret %n
.end
.func @start(%n: Number) -> Number
  .reg %t: Task<Number>
  .reg %f: fn(Number) -> Number
  .reg %ns: [Number]
  .reg %st: Task<[Number]>
  spawn %t, @spin(%n)
  spawn %t, @nap(%n)
  array %ns, [%n, %n, %n]
  closure %f, @nap []
  stream %st, %ns, [%f, %f]
  ret %n
.end
.func @family(%n: Number) -> Number
  .reg %t: Task<Number>
  .loc 0 9
  call %n, @start(%n)
  .loc 0 10
  spawn %t, @spin(%n)
  .loc 0 11
  result %n, %t
  ret %n
.end
.func @count(%n: Number) -> Number
  .reg %i: Number
  .reg %one: Number
  .reg %more: Boolean
  const %i, 0
  const %one, 1
again:
  add %i, %i, %one
  lt %more, %i, %n
  brtrue %more, again
  ret %i
.end
.func @main() -> Number
  .reg %n: Number
  const %n, 300
  call %n, @nap(%n)
  ret %n
.end
";
    const HOUR: Duration = Duration::from_secs(3600);
    const HOUR_IN_MILLISECONDS: i128 = 3_600_000;
    const SHORT: Duration = Duration::from_millis(50);

    fn end(limit: Duration) -> End {
        End::new(limit, Arc::default())
    }

    impl Machine<'_> {
        /// Starts a task by the name of its function, as a part of what is
        /// running, or as a job.
        fn begin(&mut self, name: &str, argument: Value, end: Option<End>) -> Arc<Task> {
            let mut functions = self.program.functions.iter();
            let index = functions.position(|f| f.name.trim_start_matches('@') == name);
            let outer = self.now.job.clone();
            if let Some(end) = end {
                self.now.job = Some(self.jobs.start(self.contexts + 1, end));
            }
            let task = self.spawn(index.unwrap(), vec![argument]);
            self.now.job = outer;
            match task {
                Ok(Value::Task(task)) => task,
                other => panic!("{other:?}"),
            }
        }
    }

    fn number_value(number: i128) -> Value {
        Value::Number(Number::from(number))
    }

    /// Runs the program with one thread, and with helpers. Nothing may be left
    /// of what the test starts.
    fn with_machine(test: impl Fn(&mut Machine) -> Box<dyn Fn()>) {
        let program = load(PROGRAM).unwrap();
        for count in [1, 4] {
            let mut output = std::io::empty();
            let mut machine = Machine::new(&program, Host::new(&mut output), Limits::default());
            if count > 1 {
                let text = PROGRAM.into();
                machine.helpers = Some(Helpers::new(Threads { count, text }, machine.limits));
            }
            let check = test(&mut machine);
            // Failures of the tests' tasks are also those of the program.
            let _ = machine.run();
            check();
            assert_eq!((machine.others.frames, machine.others.registers), (0, 0));
            assert!(machine.jobs.is_empty());
        }
    }

    fn describe(task: &Task) -> String {
        match task.state() {
            TaskState::Running => "running".to_string(),
            TaskState::Done(result) => result.map_or(String::new(), |r| r.to_string()),
            TaskState::Failed(failure) => (*failure).clone().into_trap().to_string(),
        }
    }

    #[test]
    fn a_job_ends_with_everything_it_started() {
        for (name, place) in [
            ("spin", "spin (t.caja:2)"),
            ("nap", "nap (t.caja:5)"),
            ("family", "family (t.caja:11)"),
        ] {
            with_machine(|machine| {
                let hour = number_value(HOUR_IN_MILLISECONDS);
                let slow = machine.begin(name, hour, Some(end(SHORT)));
                let other = machine.begin("count", number_value(200_000), Some(end(HOUR)));
                let plain = machine.begin("count", number_value(100_000), None);
                Box::new(move || {
                    let message = "it took longer than the time limit of 0.05 seconds";
                    assert_eq!(describe(&slow), format!("error: {message}\n    at {place}"));
                    assert_eq!(describe(&other), "200000");
                    assert_eq!(describe(&plain), "100000");
                })
            });
        }
    }

    #[test]
    fn a_job_can_be_cancelled() {
        with_machine(|machine| {
            let is_cancelled = Arc::new(AtomicBool::new(false));
            let end = End::new(HOUR, is_cancelled.clone());
            let hour = number_value(HOUR_IN_MILLISECONDS);
            let task = machine.begin("family", hour, Some(end));
            std::thread::spawn(move || {
                std::thread::sleep(SHORT);
                is_cancelled.store(true, Ordering::Relaxed);
            });
            Box::new(move || {
                let want = "error: it was cancelled\n    at family (t.caja:11)";
                assert_eq!(describe(&task), want);
            })
        });
    }

    #[test]
    fn nothing_goes_on_after_the_task_of_a_job() {
        with_machine(|machine| {
            let hour = number_value(HOUR_IN_MILLISECONDS);
            let task = machine.begin("start", hour, Some(end(HOUR)));
            Box::new(move || assert_eq!(describe(&task), HOUR_IN_MILLISECONDS.to_string()))
        });
    }

    #[test]
    fn nobody_waits_forever_for_a_part_of_a_job() {
        with_machine(|machine| {
            let hour = number_value(HOUR_IN_MILLISECONDS);
            let job = machine.jobs.start(machine.contexts + 1, end(SHORT));
            machine.now.job = Some(job);
            machine.begin("nap", hour.clone(), None);
            let part = machine.begin("nap", hour, None);
            machine.now.job = None;
            let other = machine.begin("wait_for", Value::Task(part), None);
            Box::new(move || {
                let message = "it took longer than the time limit of 0.05 seconds";
                let want = format!("error: {message}\n    at wait_for (t.caja:7)");
                assert_eq!(describe(&other), want);
            })
        });
    }
}
