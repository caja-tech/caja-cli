//! Ends a part of a program: a task that runs for too long or that nobody
//! wants any more, with everything it has started. The rest goes on.

use std::rc::Rc;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

/// How long a program sleeps before it looks again whether something has to
/// end.
pub const STEP: Duration = Duration::from_millis(10);

/// Tasks can be very short, and looking at the clock takes time.
const LOOK_EVERY: Duration = Duration::from_millis(1);

/// What ends a job.
#[derive(Clone, Debug)]
pub struct End {
    started: Instant,
    limit: Duration,
    is_cancelled: Arc<AtomicBool>,
}

impl End {
    /// The time starts now.
    pub fn new(limit: Duration, is_cancelled: Arc<AtomicBool>) -> End {
        End {
            started: Instant::now(),
            limit,
            is_cancelled,
        }
    }

    /// Why the job has to end, if it has to.
    fn reason(&self) -> Option<String> {
        if self.is_cancelled.load(Ordering::Relaxed) {
            return Some("it was cancelled".to_string());
        }
        (self.started.elapsed() >= self.limit).then(|| {
            let seconds = self.limit.as_secs_f64();
            let plural = if seconds == 1.0 { "" } else { "s" };
            format!("it took longer than the time limit of {seconds} second{plural}")
        })
    }
}

/// A task with an end of its own. What it starts belongs to it too.
pub struct Job {
    /// The number of the task.
    pub root: u64,
    end: End,
}

#[derive(Default)]
pub struct Jobs {
    running: Vec<Rc<Job>>,
    /// Those that have to end, and why.
    ended: Vec<(Rc<Job>, String)>,
    looked: Option<Instant>,
}

impl Jobs {
    pub fn start(&mut self, root: u64, end: End) -> Rc<Job> {
        let job = Rc::new(Job { root, end });
        self.running.push(job.clone());
        job
    }

    /// Forgets a job whose task is done.
    pub fn remove(&mut self, job: &Rc<Job>) {
        self.running.retain(|other| !Rc::ptr_eq(other, job));
        self.ended.retain(|(other, _)| !Rc::ptr_eq(other, job));
    }

    pub fn is_empty(&self) -> bool {
        self.running.is_empty()
    }

    /// Whether any job has to end now.
    pub fn look(&mut self) -> bool {
        let is_early = |looked: Instant| looked.elapsed() < LOOK_EVERY;
        if self.running.is_empty() || self.looked.is_some_and(is_early) {
            return !self.ended.is_empty();
        }
        self.looked = Some(Instant::now());
        let ended = &mut self.ended;
        self.running.retain(|job| match job.end.reason() {
            Some(reason) => {
                ended.push((job.clone(), reason));
                false
            }
            None => true,
        });
        !self.ended.is_empty()
    }

    /// Takes one that has to end.
    pub fn next_ended(&mut self) -> Option<(Rc<Job>, String)> {
        self.ended.pop()
    }

    pub fn has_ended(&self, job: &Rc<Job>) -> bool {
        self.ended.iter().any(|(other, _)| Rc::ptr_eq(other, job))
    }
}
