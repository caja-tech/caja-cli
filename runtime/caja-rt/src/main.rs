use std::path::PathBuf;
use std::process::ExitCode;

use caja_rt::host::Host;
use caja_rt::interpreter::{self, Limits};
use caja_rt::syntax::IL_VERSION;
use caja_rt::verify;

/// Exit code when no program ran: wrong usage, or a file that is missing or
/// invalid. Code 1 is for programs that trap.
const EXIT_NOT_RUN: u8 = 2;

/// Names the CSV file for `log.export`. `caja run --export` sets it.
const EXPORT_VARIABLE: &str = "CAJA_EXPORT_PATH";

fn main() -> ExitCode {
    // Arguments after the file belong to the program. Nothing reads them yet.
    let Some(first) = std::env::args_os().nth(1) else {
        eprintln!("usage: caja-rt <file.cajail> | --version");
        return ExitCode::from(EXIT_NOT_RUN);
    };
    if first == "--version" {
        println!("caja-rt {} (IL {IL_VERSION})", env!("CARGO_PKG_VERSION"));
        return ExitCode::SUCCESS;
    }
    let text = match std::fs::read_to_string(&first) {
        Ok(text) => text,
        Err(error) => {
            eprintln!("error: cannot read {}: {error}", first.display());
            return ExitCode::from(EXIT_NOT_RUN);
        }
    };
    let program = match verify::load(&text) {
        Ok(program) => program,
        Err(error) => {
            eprintln!("error: {}: {error}", first.display());
            return ExitCode::from(EXIT_NOT_RUN);
        }
    };
    let mut output = std::io::stdout().lock();
    let export = std::env::var_os(EXPORT_VARIABLE).filter(|path| !path.is_empty());
    let host = Host::new(&mut output).with_export(export.map(PathBuf::from));
    match interpreter::run_on(&program, host, Limits::default()) {
        Ok(_) => ExitCode::SUCCESS,
        Err(trap) => {
            eprintln!("{trap}");
            ExitCode::FAILURE
        }
    }
}
