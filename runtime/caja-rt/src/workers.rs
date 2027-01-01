//! The threads that answer the requests of a server. Each has the whole
//! program for itself, with a copy of everything that a request can reach. The
//! first thread keeps the rest: what the program does besides, and after the
//! server.

use std::sync::Arc;
use std::sync::mpsc::Sender;
use std::thread::{Builder, JoinHandle};

use crate::host::{Host, Shared, standard_output};
use crate::http::{Event, Network};
use crate::interpreter::{self, Limits};
use crate::parcel::{Packer, Parcel, Place};
use crate::program::{Op, Program, SystemCall};
use crate::trap::Failure;
use crate::value::Value;
use crate::verify;

/// How many threads a program may use, and what they run.
#[derive(Clone)]
pub struct Threads {
    pub count: usize,
    /// The program's text. Each thread loads it again.
    pub text: Arc<str>,
}

/// How many threads a server may use for its requests. Without it, as many as
/// the machine can run at the same time.
const THREADS_VARIABLE: &str = "CAJA_THREADS";
const MOST_THREADS: usize = 256;

/// How many threads a server gets.
pub fn thread_count() -> Result<usize, String> {
    match std::env::var(THREADS_VARIABLE) {
        Ok(chosen) if !chosen.is_empty() => {
            let count = chosen.parse().ok();
            count
                .filter(|count| (1..=MOST_THREADS).contains(count))
                .ok_or_else(|| {
                    format!("{THREADS_VARIABLE} has to be from 1 to {MOST_THREADS}: '{chosen}'")
                })
        }
        _ => {
            let count = std::thread::available_parallelism();
            Ok(count.map_or(1, |count| count.get().min(MOST_THREADS)))
        }
    }
}

/// What a thread needs to answer requests.
pub struct Order {
    parcel: Parcel,
    handlers: Vec<Place>,
    /// The variables that a request can read, by position.
    globals: Vec<(usize, Place)>,
}

impl Order {
    /// Finds everything that these handlers can reach. `None` if they can't
    /// run at the same time, because they could change it or see it change.
    ///
    /// If another task than the first one starts the server, the first one goes
    /// on. Then a variable has to be one that gets its value only once.
    pub fn new(
        program: &Program,
        globals: &[Value],
        handlers: &[Value],
        is_main: bool,
    ) -> Option<Order> {
        if stores_later(program) {
            return None;
        }
        let mut packer = Packer::new(program);
        let handlers = handlers.iter().map(|h| packer.add(h));
        let handlers = handlers.collect::<Option<_>>()?;
        let mut places = vec![None; globals.len()];
        let mut next = 0;
        while let Some(&function) = packer.functions().get(next) {
            next += 1;
            for op in &program.functions[function].code {
                match op {
                    Op::LoadGlobal(_, global) if places[*global].is_none() => {
                        if !is_main && !is_final(program, globals, *global) {
                            return None;
                        }
                        places[*global] = Some(packer.add(&globals[*global])?);
                    }
                    Op::StoreGlobal(..)
                    | Op::System(_, SystemCall::Serve | SystemCall::Offer, _) => {
                        return None;
                    }
                    op => op
                        .function()
                        .into_iter()
                        .for_each(|f| packer.note_function(f)),
                }
            }
        }
        let globals = places.into_iter().enumerate();
        Some(Order {
            parcel: packer.finish(),
            handlers,
            globals: globals.filter_map(|(i, p)| Some((i, p?))).collect(),
        })
    }

    /// Builds the program's variables and the handlers for this thread.
    pub fn open(&self, program: &Program) -> (Vec<Value>, Vec<Value>) {
        let values = self.parcel.open(program);
        let mut globals = vec![Value::Unset; program.globals.len()];
        for (global, place) in &self.globals {
            globals[*global] = values[*place].clone();
        }
        let handlers = self.handlers.iter().map(|place| values[*place].clone());
        (globals, handlers.collect())
    }
}

/// Whether a variable has its value, and nothing gives it another one.
fn is_final(program: &Program, globals: &[Value], global: usize) -> bool {
    let code = program.functions.iter().flat_map(|f| &f.code);
    let stores = code.filter(|op| matches!(op, Op::StoreGlobal(g, _) if *g == global));
    !matches!(globals[global], Value::Unset) && stores.count() == 1
}

/// Whether anything could give a variable of the program a value while its
/// first task waits. The compiler only lets that task do it.
fn stores_later(program: &Program) -> bool {
    let mut is_found = vec![false; program.functions.len()];
    let mut pending = Vec::new();
    let mut find = |function: Option<usize>, pending: &mut Vec<usize>| {
        if let Some(function) = function
            && !std::mem::replace(&mut is_found[function], true)
        {
            pending.push(function);
        }
    };
    // Whatever runs in another task starts as one of these.
    for op in program.functions.iter().flat_map(|f| &f.code) {
        if let Op::Spawn(..) | Op::Closure(..) = op {
            find(op.function(), &mut pending);
        }
    }
    while let Some(function) = pending.pop() {
        for op in &program.functions[function].code {
            if let Op::StoreGlobal(..) = op {
                return true;
            }
            find(op.function(), &mut pending);
        }
    }
    false
}

/// The threads of a server, until this is dropped.
pub struct Workers(Vec<Worker>);

struct Worker {
    events: Sender<Event>,
    thread: JoinHandle<Option<Failure>>,
}

impl Workers {
    /// Starts a thread for each network. Requests can already be on their way.
    pub fn start(
        text: &Arc<str>,
        order: Order,
        networks: Vec<Network>,
        shared: &Shared,
        limits: Limits,
    ) -> std::io::Result<Workers> {
        let order = Arc::new(order);
        let mut workers = Workers(Vec::new());
        for network in networks {
            let events = network.sender();
            let (text, order, shared) = (text.clone(), order.clone(), shared.clone());
            let work = move || {
                let _exit = ExitOnPanic;
                let program = verify::load(&text).expect("it was loaded before");
                let mut output = standard_output(&program);
                let host = Host::with_shared(&mut output, shared);
                interpreter::answer_requests(&program, host, limits, &order, network)
            };
            let thread = Builder::new().spawn(work)?;
            workers.0.push(Worker { events, thread });
        }
        Ok(workers)
    }

    /// Ends the threads. Returns a failure of a task that nobody waited for.
    pub fn finish(&mut self) -> Option<Failure> {
        for worker in &self.0 {
            // It only fails if the thread has ended.
            let _ = worker.events.send(Event::Ended);
        }
        let ends = self.0.drain(..).map(|worker| worker.thread.join());
        // All of them, not only up to the first failure.
        let failures: Vec<_> = ends.filter_map(|end| end.ok().flatten()).collect();
        failures.into_iter().next()
    }
}

impl Drop for Workers {
    fn drop(&mut self) {
        self.finish();
    }
}

/// A mistake in the runtime ends the program, on whatever thread it happens.
/// Otherwise its requests would wait forever.
pub(crate) struct ExitOnPanic;

impl Drop for ExitOnPanic {
    fn drop(&mut self) {
        if std::thread::panicking() {
            std::process::exit(101);
        }
    }
}
