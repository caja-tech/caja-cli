use std::fs::File;
use std::io::Write;
use std::path::PathBuf;
use std::process::ExitCode;

use caja_rt::bundle;
use caja_rt::host::Host;
use caja_rt::interpreter::{self, Limits};
use caja_rt::program::Program;
use caja_rt::syntax::IL_VERSION;
use caja_rt::trace::{Format, Tracer};
use caja_rt::verify;

/// Exit code when no program ran: wrong usage, or a file that is missing or
/// invalid. Code 1 is for programs that trap.
const EXIT_NOT_RUN: u8 = 2;

/// Names the CSV file for `log.export`. `caja run --export` sets it.
const EXPORT_VARIABLE: &str = "CAJA_EXPORT_PATH";

const USAGE: &str = "usage: caja-rt [options] <file.cajail> | --version
options:
  --trace, --trace=json   write down what the program does
  --explain, --explain=json
                          only what led to each logged value and to a failure
  --trace-file=<path>     where to, instead of standard error
  --trace-only=<name>     only what happens in this function
  --trace-limit=<count>   how many events at most";

/// What the options about traces ask for.
#[derive(Default)]
struct TraceOptions {
    /// And whether to explain instead of writing everything.
    format: Option<(Format, bool)>,
    file: Option<PathBuf>,
    only: Option<String>,
    limit: Option<u64>,
}

impl TraceOptions {
    fn read(&mut self, option: &str) -> Result<(), String> {
        match option.split_once('=').unwrap_or((option, "")) {
            (name @ ("--trace" | "--explain"), format) => {
                let is_explained = name == "--explain";
                let format = match format {
                    "" | "text" => Format::Text,
                    "json" => Format::Json,
                    _ => {
                        let message = "use text or json";
                        return Err(format!("unknown trace format '{format}': {message}"));
                    }
                };
                if self
                    .format
                    .is_some_and(|(_, before)| before != is_explained)
                {
                    return Err("use either --trace or --explain".to_string());
                }
                self.format = Some((format, is_explained));
            }
            ("--trace-file", path) if !path.is_empty() => self.file = Some(path.into()),
            ("--trace-only", name) if !name.is_empty() => self.only = Some(name.into()),
            ("--trace-limit", count) => match count.parse() {
                Ok(limit) => self.limit = Some(limit),
                Err(_) => return Err(format!("--trace-limit is no whole number: '{count}'")),
            },
            _ => return Err(format!("unknown option '{option}'\n{USAGE}")),
        }
        Ok(())
    }

    fn tracer<'a>(&self, program: &'a Program) -> Result<Option<Tracer<'a>>, String> {
        let Some((format, is_explained)) = self.format else {
            if self.file.is_some() || self.only.is_some() || self.limit.is_some() {
                return Err("the other options about traces need --trace or --explain".to_string());
            }
            return Ok(None);
        };
        // Checks everything else before it touches a file.
        let check = |output: Box<dyn Write>| {
            let tracer = Tracer::new(program, output, format);
            let tracer = match is_explained {
                true => tracer.with_explanations(),
                false => tracer,
            };
            let tracer = match self.limit {
                Some(limit) => tracer.with_limit(limit),
                None => tracer,
            };
            match &self.only {
                Some(name) => tracer.with_only(name),
                None => Ok(tracer),
            }
        };
        let tracer = check(Box::new(std::io::stderr()))?;
        let Some(path) = &self.file else {
            return Ok(Some(tracer));
        };
        let file = File::create(path)
            .map_err(|error| format!("cannot write '{}': {error}", path.display()))?;
        check(Box::new(file)).map(Some)
    }
}

fn main() -> ExitCode {
    match bundle::program() {
        // An executable from `caja build`. All arguments are the program's.
        Ok(Some(text)) => return run("this program", &text, &TraceOptions::default()),
        Ok(None) => {}
        Err(error) => {
            eprintln!("error: this program is damaged: {error}");
            return ExitCode::from(EXIT_NOT_RUN);
        }
    }
    // The options of the runtime come before the file. The arguments after it
    // belong to the program, and nothing reads them yet.
    let mut options = TraceOptions::default();
    let mut arguments = std::env::args_os().skip(1);
    let first = loop {
        let Some(argument) = arguments.next() else {
            eprintln!("{USAGE}");
            return ExitCode::from(EXIT_NOT_RUN);
        };
        let Some(option) = argument
            .to_str()
            .filter(|a| a.starts_with("--") && *a != "--version")
        else {
            break argument;
        };
        if let Err(error) = options.read(option) {
            eprintln!("error: {error}");
            return ExitCode::from(EXIT_NOT_RUN);
        }
    };
    if first == "--version" {
        // The release sets the version that caja has.
        let version = option_env!("CAJA_VERSION").unwrap_or("dev");
        println!("caja-rt {version} (IL {IL_VERSION})");
        return ExitCode::SUCCESS;
    }
    match std::fs::read_to_string(&first) {
        Ok(text) => run(&first.display().to_string(), &text, &options),
        Err(error) => {
            eprintln!("error: cannot read {}: {error}", first.display());
            ExitCode::from(EXIT_NOT_RUN)
        }
    }
}

/// Runs the text of a program. The name is for errors in the text itself.
fn run(name: &str, text: &str, options: &TraceOptions) -> ExitCode {
    let loaded = match options.format {
        Some(_) => verify::load_for_trace(text),
        None => verify::load(text),
    };
    let program = match loaded {
        Ok(program) => program,
        Err(error) => {
            eprintln!("error: {name}: {error}");
            return ExitCode::from(EXIT_NOT_RUN);
        }
    };
    let tracer = match options.tracer(&program) {
        Ok(tracer) => tracer,
        Err(error) => {
            eprintln!("error: {error}");
            return ExitCode::from(EXIT_NOT_RUN);
        }
    };
    let mut output = std::io::stdout().lock();
    let export = std::env::var_os(EXPORT_VARIABLE).filter(|path| !path.is_empty());
    let host = Host::new(&mut output).with_export(export.map(PathBuf::from));
    match interpreter::run_traced(&program, host, Limits::default(), tracer) {
        Ok(_) => ExitCode::SUCCESS,
        Err(trap) => {
            eprintln!("{trap}");
            ExitCode::FAILURE
        }
    }
}
