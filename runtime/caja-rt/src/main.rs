use std::ffi::OsString;
use std::fs::File;
use std::io::Write;
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::sync::Arc;

use caja_rt::VERSION;
use caja_rt::ask;
use caja_rt::bundle;
use caja_rt::host::{Host, read_options, standard_output};
use caja_rt::interpreter::{self, Limits};
use caja_rt::mcp;
use caja_rt::program::Program;
use caja_rt::recording::{Recorder, Replayer, Tape};
use caja_rt::restart::{Notes, SharedNotes};
use caja_rt::syntax::IL_VERSION;
use caja_rt::trace::{Format, Tracer};
use caja_rt::verify;
use caja_rt::workers::{self, Threads};

/// Exit code when no program ran: wrong usage, or a file that is missing or
/// invalid. Code 1 is for programs that trap.
const EXIT_NOT_RUN: u8 = 2;

/// Exit code when a replay was different, or a recording isn't complete.
const EXIT_DIFFERENT: u8 = 3;

/// Names the CSV file for `log.export`. `caja run --export` sets it.
const EXPORT_VARIABLE: &str = "CAJA_EXPORT_PATH";

const USAGE: &str = "usage: caja-rt [options] <file.cajail> | --version
options:
  --trace, --trace=json   write down what the program does
  --explain, --explain=json
                          only what led to each logged value and to a failure
  --trace-file=<path>     where to, instead of standard error
  --trace-only=<name>     only what happens in this function
  --trace-limit=<count>   how many events at most
  --record=<path>         keep what the program learns from outside
  --replay=<path>         run with what was recorded instead
  --watched               tell agents that the tools of the program can change
  --keep=<path>           take what the program before this one kept in this file,
                          and keep more there for the next one
  --problem               the file only has a text, which says why there is no
                          program. Give it to every agent that asks";

/// What the options ask for.
#[derive(Default)]
struct Options {
    /// And whether to explain instead of writing everything.
    format: Option<(Format, bool)>,
    file: Option<PathBuf>,
    only: Option<String>,
    limit: Option<u64>,
    record: Option<PathBuf>,
    replay: Option<PathBuf>,
    watched: bool,
    problem: bool,
    keep: Option<PathBuf>,
}

impl Options {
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
            ("--record", path) if !path.is_empty() => self.record = Some(path.into()),
            ("--replay", path) if !path.is_empty() => self.replay = Some(path.into()),
            ("--keep", path) if !path.is_empty() => self.keep = Some(path.into()),
            ("--watched", "") => self.watched = true,
            ("--problem", "") => self.problem = true,
            ("--trace-limit", count) => match count.parse() {
                Ok(limit) => self.limit = Some(limit),
                Err(_) => return Err(format!("--trace-limit is no whole number: '{count}'")),
            },
            _ => return Err(format!("unknown option '{option}'\n{USAGE}")),
        }
        Ok(())
    }

    /// Opens the notes of the program before this one. A recording doesn't have
    /// them, so there can't be both.
    fn notes(&self) -> Result<SharedNotes, String> {
        let Some(path) = &self.keep else {
            return Ok(None);
        };
        if self.record.is_some() || self.replay.is_some() {
            return Err("--keep doesn't work with --record or --replay".to_string());
        }
        Notes::open(path).map(|notes| Some(Arc::new(notes)))
    }

    /// Opens the recording, if there is one for this text of a program.
    fn tape(&self, text: &str) -> Result<Option<Tape>, String> {
        match (&self.record, &self.replay) {
            (Some(_), Some(_)) => Err("use either --record or --replay".to_string()),
            (Some(path), None) => {
                Recorder::create(path, text, VERSION).map(|r| Some(Tape::Record(r)))
            }
            (None, Some(path)) => {
                let replayer = Replayer::open(path, text, VERSION)?;
                Ok(Some(Tape::Replay(Box::new(replayer))))
            }
            (None, None) => Ok(None),
        }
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

fn threads(text: &str) -> Result<Option<Threads>, String> {
    let count = workers::thread_count()?;
    let text = || Threads {
        count,
        text: text.into(),
    };
    Ok((count > 1).then(text))
}

fn main() -> ExitCode {
    match bundle::program() {
        // An executable from `caja build`. All arguments are the program's.
        Ok(Some(text)) => {
            let arguments = std::env::args_os().skip(1).collect();
            return start("this program", &text, &Options::default(), arguments);
        }
        Ok(None) => {}
        Err(error) => {
            eprintln!("error: this program is damaged: {error}");
            return ExitCode::from(EXIT_NOT_RUN);
        }
    }
    // The options of the runtime come before the file. The arguments after it
    // belong to the program.
    let mut options = Options::default();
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
        println!("caja-rt {VERSION} (IL {IL_VERSION})");
        return ExitCode::SUCCESS;
    }
    match std::fs::read_to_string(&first) {
        Ok(text) if options.problem => {
            mcp::explain(mcp::name_of(Some(Path::new(&first))), text.trim_end());
            ExitCode::SUCCESS
        }
        Ok(text) => {
            let name = first.display().to_string();
            start(&name, &text, &options, arguments.collect())
        }
        Err(error) => {
            eprintln!("error: cannot read {}: {error}", first.display());
            ExitCode::from(EXIT_NOT_RUN)
        }
    }
}

/// Runs a program, or asks it if the arguments are a question. The name is for errors in the text itself.
fn start(name: &str, text: &str, options: &Options, arguments: Vec<OsString>) -> ExitCode {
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
    if ask::is_question(&program, &arguments) {
        let arguments = arguments.iter().map(|a| a.to_string_lossy().into_owned());
        return ExitCode::from(ask::answer_command(&program, arguments.collect()));
    }
    // One without options or domains does nothing with its arguments.
    let arguments: Vec<_> = arguments
        .iter()
        .map(|a| a.to_string_lossy().into_owned())
        .filter(|_| !program.options.is_empty() || program.oracle.is_some())
        .collect();
    let given = match read_options(&program.options, &arguments) {
        Ok(given) => given,
        Err(error) => {
            eprintln!("error: {error}");
            return ExitCode::from(EXIT_NOT_RUN);
        }
    };
    let opened = options.tracer(&program).and_then(|tracer| {
        Ok((
            tracer,
            threads(text)?,
            options.notes()?,
            options.tape(text)?,
        ))
    });
    let (tracer, threads, notes, mut tape) = match opened {
        Ok(opened) => opened,
        Err(error) => {
            eprintln!("error: {error}");
            return ExitCode::from(EXIT_NOT_RUN);
        }
    };
    // Without a lock, since other threads may print too.
    let mut output = standard_output(&program);
    let export = std::env::var_os(EXPORT_VARIABLE).filter(|path| !path.is_empty());
    let host = Host::new(&mut output)
        .with_export(export.map(PathBuf::from))
        .with_tape(tape.as_mut())
        .with_threads(threads)
        .with_watch(options.watched)
        .with_options(given)
        .with_notes(notes);
    let result = interpreter::run_traced(&program, host, Limits::default(), tracer);
    let failure = result.err();
    if let Some(trap) = &failure {
        eprintln!("{trap}");
    }
    let message = failure.as_ref().map(|trap| trap.message.as_str());
    match tape.map(|mut tape| tape.finish(message)) {
        Some(false) => ExitCode::from(EXIT_DIFFERENT),
        _ if failure.is_some() => ExitCode::FAILURE,
        _ => ExitCode::SUCCESS,
    }
}
