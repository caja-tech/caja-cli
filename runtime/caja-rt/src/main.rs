use std::path::PathBuf;
use std::process::ExitCode;

use caja_rt::bundle;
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
    match bundle::program() {
        // An executable from `caja build`. All arguments are the program's.
        Ok(Some(text)) => return run("this program", &text),
        Ok(None) => {}
        Err(error) => {
            eprintln!("error: this program is damaged: {error}");
            return ExitCode::from(EXIT_NOT_RUN);
        }
    }
    // Arguments after the file belong to the program. Nothing reads them yet.
    let Some(first) = std::env::args_os().nth(1) else {
        eprintln!("usage: caja-rt <file.cajail> | --version");
        return ExitCode::from(EXIT_NOT_RUN);
    };
    if first == "--version" {
        // The release sets the version that caja has.
        let version = option_env!("CAJA_VERSION").unwrap_or("dev");
        println!("caja-rt {version} (IL {IL_VERSION})");
        return ExitCode::SUCCESS;
    }
    match std::fs::read_to_string(&first) {
        Ok(text) => run(&first.display().to_string(), &text),
        Err(error) => {
            eprintln!("error: cannot read {}: {error}", first.display());
            ExitCode::from(EXIT_NOT_RUN)
        }
    }
}

/// Runs the text of a program. The name is for errors in the text itself.
fn run(name: &str, text: &str) -> ExitCode {
    let program = match verify::load(text) {
        Ok(program) => program,
        Err(error) => {
            eprintln!("error: {name}: {error}");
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
