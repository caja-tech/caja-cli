//! Shared memory: a value that all threads of a program see and change
//! together. They have the same one and not copies, so it can be large.
//!
//! Whoever reads gets the value as it is at that moment, and never waits for
//! longer than it takes to note that. Only one task at a time computes a new
//! value. The others wait for their turn, first come, first served, so no
//! change gets lost and none has to be computed twice.

use std::collections::VecDeque;
use std::fmt;
use std::sync::mpsc::Sender;
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};

use crate::http::Event;
use crate::restart::Pending;
use crate::value::Value;

pub struct Memory {
    value: Mutex<Value>,
    turns: Mutex<Turns>,
}

#[derive(Default)]
struct Turns {
    is_taken: bool,
    /// Where to tell that it is their turn, and the number of what waits.
    waiting: VecDeque<(Sender<Event>, u64)>,
}

/// The right to change the value. Dropping it makes it the turn of the next
/// one, whatever happened to the task that had it.
pub struct Update {
    memory: Arc<Memory>,
    /// What to note for the next program once the value has changed.
    pub pending: Pending,
}

/// Nothing can panic while it has the lock.
fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex.lock().unwrap_or_else(PoisonError::into_inner)
}

impl Memory {
    pub fn new(value: Value) -> Arc<Memory> {
        Arc::new(Memory {
            value: Mutex::new(value),
            turns: Mutex::default(),
        })
    }

    pub fn read(&self) -> Value {
        lock(&self.value).clone()
    }

    /// Asks for a turn. If it is another's, the turn arrives later, as an event
    /// with this number.
    pub fn ask(self: &Arc<Memory>, number: u64, events: Sender<Event>) -> Option<Update> {
        let mut turns = lock(&self.turns);
        if turns.is_taken {
            turns.waiting.push_back((events, number));
            return None;
        }
        turns.is_taken = true;
        Some(Update::new(self.clone()))
    }
}

impl fmt::Debug for Memory {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("Memory")
    }
}

impl Update {
    fn new(memory: Arc<Memory>) -> Update {
        let pending = Pending::default();
        Update { memory, pending }
    }

    pub fn is_of(&self, memory: &Arc<Memory>) -> bool {
        Arc::ptr_eq(&self.memory, memory)
    }

    pub fn value(&self) -> Value {
        self.memory.read()
    }

    /// Puts the new value there, and ends the turn.
    pub fn finish(self, value: Value) {
        // The old one can take a while to drop, so that comes after the lock.
        let old = std::mem::replace(&mut *lock(&self.memory.value), value);
        drop(self);
        drop(old);
    }
}

impl Drop for Update {
    fn drop(&mut self) {
        loop {
            let next = {
                let mut turns = lock(&self.memory.turns);
                let next = turns.waiting.pop_front();
                turns.is_taken = next.is_some();
                next
            };
            let Some((events, number)) = next else {
                return;
            };
            let update = Update::new(self.memory.clone());
            let Err(unsent) = events.send(Event::Turn { number, update }) else {
                return;
            };
            // That thread has ended. This one still has the turn.
            if let Event::Turn { update, .. } = unsent.0 {
                std::mem::forget(update);
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use std::sync::mpsc::channel;

    use super::*;
    use crate::number::Number;

    fn number(number: i128) -> Value {
        Value::Number(Number::from(number))
    }

    #[test]
    fn turns_go_to_those_that_wait_in_order() {
        let memory = Memory::new(number(0));
        let (sender, receiver) = channel();
        let first = memory.ask(1, sender.clone()).unwrap();
        assert!(memory.ask(2, sender.clone()).is_none());
        assert!(memory.ask(3, sender.clone()).is_none());
        // Whoever reads doesn't wait.
        assert_eq!(memory.read(), number(0));
        assert!(receiver.try_recv().is_err());
        first.finish(number(5));
        for wanted in [2, 3] {
            let Ok(Event::Turn { number, update }) = receiver.try_recv() else {
                panic!("nobody got the turn");
            };
            assert_eq!(number, wanted);
            assert_eq!(update.value(), self::number(5));
            assert!(receiver.try_recv().is_err());
            // Without a new value, the old one stays.
            drop(update);
        }
        assert!(memory.ask(4, sender).is_some());
    }

    #[test]
    fn a_thread_that_has_ended_loses_its_turns() {
        let memory = Memory::new(number(0));
        let first = memory.ask(1, channel().0).unwrap();
        // One that ends before its turn comes, and one after it got the event.
        assert!(memory.ask(2, channel().0).is_none());
        let (sender, receiver) = channel();
        assert!(memory.ask(3, sender).is_none());
        let (sender, last) = channel();
        assert!(memory.ask(4, sender).is_none());
        drop(first);
        assert!(last.try_recv().is_err());
        drop(receiver);
        assert!(matches!(last.try_recv(), Ok(Event::Turn { number: 4, .. })));
    }

    #[test]
    fn no_change_of_many_threads_is_lost() {
        let memory = Memory::new(Value::array(Vec::new()));
        std::thread::scope(|scope| {
            for thread in 0..8 {
                let memory = &memory;
                scope.spawn(move || {
                    let (sender, receiver) = channel();
                    for count in 0..500 {
                        let update = memory.ask(count, sender.clone()).unwrap_or_else(|| {
                            let Ok(Event::Turn { update, .. }) = receiver.recv() else {
                                panic!("the turn has to come");
                            };
                            update
                        });
                        let Value::Array(array) = update.value() else {
                            unreachable!()
                        };
                        let mut items = array.items.to_vec();
                        items.push(number(i128::from(thread * 1000 + count)));
                        update.finish(Value::array(items));
                    }
                });
            }
        });
        let Value::Array(array) = memory.read() else {
            unreachable!()
        };
        // Each thread's own are all there, in its order.
        for thread in 0..8 {
            let own = array.items.iter().filter(|item| {
                let Value::Number(number) = item else {
                    unreachable!()
                };
                number.to_index().unwrap() / 1000 == thread
            });
            let wanted = (0..500).map(|count| number(thread as i128 * 1000 + count));
            assert!(own.cloned().eq(wanted));
        }
    }
}
