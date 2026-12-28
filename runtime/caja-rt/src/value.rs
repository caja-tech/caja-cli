//! Values a program works with while it runs.

use std::fmt;
use std::rc::Rc;

use crate::number::Number;

/// Equality compares content.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Value {
    /// An unassigned register. The verifier makes sure no program reads one.
    Unset,
    Number(Number),
    Boolean(bool),
    String(Rc<str>),
}

/// The text form in section 12 of `docs/runtime/IL.md`.
impl fmt::Display for Value {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Value::Unset => f.write_str("<unset>"),
            Value::Number(number) => number.fmt(f),
            Value::Boolean(boolean) => boolean.fmt(f),
            Value::String(string) => f.write_str(string),
        }
    }
}
