//! The Caja runtime. It runs Caja IL, described in `docs/runtime/IL.md`.
//!
//! `verify::load` turns the text of a `.cajail` file into a checked program,
//! and `interpreter::run` runs it.

pub mod ask;
pub mod builtins;
pub mod bundle;
mod errands;
mod explain;
mod fuse;
mod hash;
pub mod host;
pub mod http;
mod http_values;
pub mod interpreter;
pub mod items;
pub mod json;
pub mod number;
mod parcel;
pub mod program;
pub mod recording;
mod scheduler;
pub mod syntax;
pub mod time;
pub mod trace;
pub mod trap;
pub mod value;
pub mod verify;
pub mod workers;
