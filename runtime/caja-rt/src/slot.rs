//! A place for a value that can change, although several have it.

use std::fmt;
use std::sync::{RwLock, RwLockReadGuard, RwLockWriteGuard, TryLockError, TryLockResult};

/// Works like a `RefCell`, but threads can have it together. The runtime only
/// ever uses one from one thread at a time, so nobody waits for it.
#[derive(Default)]
pub struct Slot<T>(RwLock<T>);

impl<T> Slot<T> {
    pub fn new(value: T) -> Slot<T> {
        Slot(RwLock::new(value))
    }

    pub fn borrow(&self) -> RwLockReadGuard<'_, T> {
        unlocked(self.0.try_read())
    }

    pub fn borrow_mut(&self) -> RwLockWriteGuard<'_, T> {
        unlocked(self.0.try_write())
    }

    pub fn replace(&self, value: T) -> T {
        std::mem::replace(&mut *self.borrow_mut(), value)
    }

    pub fn get_mut(&mut self) -> &mut T {
        self.0.get_mut().expect("a panic ends the program")
    }
}

impl<T: Default> Slot<T> {
    pub fn take(&self) -> T {
        self.replace(T::default())
    }
}

impl<T: fmt::Debug> fmt::Debug for Slot<T> {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        self.0.fmt(f)
    }
}

fn unlocked<T>(result: TryLockResult<T>) -> T {
    match result {
        Ok(guard) => guard,
        Err(TryLockError::Poisoned(_)) => panic!("a panic ends the program"),
        Err(TryLockError::WouldBlock) => panic!("something else uses this value right now"),
    }
}
