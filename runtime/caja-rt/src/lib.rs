//! The Caja runtime. It runs Caja IL, described in `docs/runtime/IL.md`.
//!
//! `verify::load` turns the text of a `.cajail` file into a checked program,
//! and `interpreter::run` runs it.

pub mod interpreter;
pub mod number;
pub mod program;
pub mod syntax;
pub mod value;
pub mod verify;
