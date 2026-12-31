//! The Caja runtime. It runs Caja IL, described in `docs/runtime/IL.md`.
//!
//! `verify::load` turns the text of a `.cajail` file into a checked program,
//! and `interpreter::run` runs it.

/// The release sets the version that caja has.
pub const VERSION: &str = match option_env!("CAJA_VERSION") {
    Some(version) => version,
    None => "dev",
};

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
pub mod jobs;
pub mod json;
pub mod mcp;
mod memory;
pub mod number;
mod parcel;
pub mod program;
pub mod recording;
pub mod restart;
mod scheduler;
mod slot;
pub mod syntax;
pub mod time;
pub mod trace;
pub mod trap;
pub mod value;
pub mod verify;
pub mod workers;
