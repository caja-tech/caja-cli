//! Runtime errors, and the calls that led to them.

use std::collections::VecDeque;
use std::fmt;

/// A runtime error, with the calls that led to it, innermost first.
#[derive(Debug, PartialEq, Eq)]
pub struct Trap {
    pub message: String,
    pub calls: Vec<String>,
}

impl fmt::Display for Trap {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "error: {}", self.message)?;
        self.calls
            .iter()
            .try_for_each(|call| write!(f, "\n    {call}"))
    }
}

/// A trap that may still go through other tasks, which add their calls.
#[derive(Clone, Debug)]
pub struct Failure {
    pub message: String,
    pub calls: Calls,
}

impl Failure {
    pub fn into_trap(self) -> Trap {
        Trap {
            message: self.message,
            calls: self.calls.into_lines(),
        }
    }
}

const SHOWN_AT_EACH_END: usize = 10;
/// Hiding a single call would take as much room as showing it.
const SHOWN_AT_MOST: usize = 2 * SHOWN_AT_EACH_END + 1;

/// A list of calls that loses its middle when it is very long.
#[derive(Clone, Debug, Default)]
pub struct Calls {
    first: Vec<String>,
    last: VecDeque<String>,
    total: usize,
}

impl Calls {
    /// Adds calls, and only describes the ones that can be shown.
    pub fn extend<T>(
        &mut self,
        calls: impl Iterator<Item = T> + Clone,
        describe: impl Fn(T) -> String,
    ) {
        let count = calls.clone().count();
        for (index, call) in calls.enumerate() {
            let is_first = self.first.len() < SHOWN_AT_MOST;
            let is_last = index + SHOWN_AT_EACH_END >= count;
            if !is_first && !is_last {
                continue;
            }
            let line = describe(call);
            if is_last {
                self.last.push_back(line.clone());
                if self.last.len() > SHOWN_AT_EACH_END {
                    self.last.pop_front();
                }
            }
            if is_first {
                self.first.push(line);
            }
        }
        self.total += count;
    }

    fn into_lines(mut self) -> Vec<String> {
        if self.total > SHOWN_AT_MOST {
            let hidden = self.total - 2 * SHOWN_AT_EACH_END;
            self.first.truncate(SHOWN_AT_EACH_END);
            self.first.push(format!("... {hidden} more calls"));
            self.first.extend(self.last);
        }
        self.first
    }
}
