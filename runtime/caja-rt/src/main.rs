//! The Caja runtime. It runs Caja IL, described in `docs/runtime/IL.md`.

use std::process::ExitCode;

/// The IL version this runtime reads: the number on a file's `.il` line.
const IL_VERSION: u32 = 1;

/// Exit code for wrong usage. Code 1 is reserved for programs that trap.
const EXIT_USAGE: u8 = 2;

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match args.as_slice() {
        [flag] if flag == "--version" => {
            println!("caja-rt {} (IL {IL_VERSION})", env!("CARGO_PKG_VERSION"));
            ExitCode::SUCCESS
        }
        [_file] => {
            eprintln!("error: running IL files is not supported yet");
            ExitCode::from(EXIT_USAGE)
        }
        _ => {
            eprintln!("usage: caja-rt <file.cajail> | --version");
            ExitCode::from(EXIT_USAGE)
        }
    }
}
