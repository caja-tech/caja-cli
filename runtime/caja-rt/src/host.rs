//! What a program does to the world around it, and learns from it. Everything
//! else in the runtime only depends on the program.

use std::fs::{self, File};
use std::hash::{BuildHasher, RandomState};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::time::{self, SystemTime};

use crate::json;
use crate::number::Number;
use crate::recording::Tape;
use crate::time::Instant;
use crate::value::Value;

const PORT_VARIABLE: &str = "CAJA_HTTP_PORT";

type Result<T> = std::result::Result<T, String>;

pub struct Host<'a> {
    output: &'a mut dyn Write,
    /// Where `log.export` keeps its values as CSV, if anywhere.
    export_path: Option<PathBuf>,
    export_file: Option<File>,
    /// The time when the program first asked for it, on both clocks. Counting
    /// on from there, time never goes back, even if somebody changes the
    /// clock of the machine.
    started: Option<(Instant, time::Instant)>,
    /// The state of the random numbers.
    random: Option<u64>,
    /// Where the program's questions and their answers go to, or come from.
    pub(crate) tape: Option<&'a mut Tape>,
}

impl<'a> Host<'a> {
    pub fn new(output: &'a mut dyn Write) -> Host<'a> {
        Host {
            output,
            export_path: None,
            export_file: None,
            started: None,
            random: None,
            tape: None,
        }
    }

    pub fn with_export(self, path: Option<PathBuf>) -> Host<'a> {
        Host {
            export_path: path,
            ..self
        }
    }

    pub fn with_tape(self, tape: Option<&'a mut Tape>) -> Host<'a> {
        Host { tape, ..self }
    }

    /// Whether everything outside only comes from a recording.
    pub fn is_replay(&self) -> bool {
        matches!(self.tape, Some(Tape::Replay(_)))
    }

    pub fn log(&mut self, level: &str, message: &Value, value: &Value) -> Result<()> {
        writeln!(self.output, "[{level}] {message} {value}").map_err(cannot_print)
    }

    /// Prints a value as JSON, and adds it to the CSV file. Rows are written one
    /// by one, so the file has all of them even if the program fails later.
    pub fn export(&mut self, value: &Value) -> Result<()> {
        let is_replay = self.is_replay();
        let text = json::write(value)?;
        writeln!(self.output, "{text}").map_err(cannot_print)?;
        let Some(path) = self.export_path.as_ref().filter(|_| !is_replay) else {
            return Ok(());
        };
        let write = |file: &mut Option<File>| {
            let file = match file {
                Some(file) => file,
                None => file.insert(File::create(path)?),
            };
            file.write_all(csv_row(value).as_bytes())
        };
        write(&mut self.export_file).map_err(|e| cannot_write(path, &e))
    }

    pub fn now(&mut self) -> Result<Instant> {
        if self.started.is_none() {
            // Before 1970, the error has the distance.
            let since_1970 = match SystemTime::now().duration_since(SystemTime::UNIX_EPOCH) {
                Ok(after) => after.as_nanos() as i128,
                Err(before) => -(before.duration().as_nanos() as i128),
            };
            let now = Instant::from_unix(0, since_1970)?;
            self.started = Some((now, time::Instant::now()));
        }
        let (start, clock) = self.started.expect("it was just set");
        Instant::from_unix(0, start.nanoseconds() + clock.elapsed().as_nanos() as i128)
    }

    /// A number from 0 up to 1, without 1, with 18 decimals.
    pub fn random(&mut self) -> Number {
        const DECIMALS: i32 = 18;
        const COUNT: u64 = 10u64.pow(DECIMALS as u32);
        // The standard library takes its hash keys from the system's own
        // random numbers.
        let state = self
            .random
            .get_or_insert_with(|| RandomState::new().hash_one(0));
        loop {
            let bits = split_mix(state);
            // Beyond the last whole multiple, some numbers would come up more
            // often than others.
            if bits < u64::MAX - u64::MAX % COUNT {
                return Number::from_decimal(bits % COUNT, DECIMALS);
            }
        }
    }

    /// The port to listen on. The variable `CAJA_HTTP_PORT` can choose another
    /// than the program does.
    pub fn port(&self, wanted: Number) -> Result<u16> {
        let chosen = std::env::var(PORT_VARIABLE).unwrap_or_default();
        let text = if chosen.is_empty() {
            wanted.to_string()
        } else {
            chosen
        };
        text.parse()
            .map_err(|_| format!("invalid port {text}: it goes from 0 to 65535"))
    }

    /// Writes a text file, with the folders it needs.
    pub fn write_file(&mut self, path: &str, text: &str) -> Result<()> {
        if self.is_replay() {
            return Ok(());
        }
        let path = Path::new(path);
        let write = || {
            if let Some(folder) = path.parent() {
                fs::create_dir_all(folder)?;
            }
            fs::write(path, text)
        };
        write().map_err(|e| cannot_write(path, &e))
    }
}

fn cannot_print(error: std::io::Error) -> String {
    format!("cannot write output: {error}")
}

fn cannot_write(path: &Path, error: &std::io::Error) -> String {
    format!("cannot write '{}': {error}", path.display())
}

/// The next of a row of random numbers (SplitMix64).
fn split_mix(state: &mut u64) -> u64 {
    *state = state.wrapping_add(0x9E37_79B9_7F4A_7C15);
    let mut bits = *state;
    bits = (bits ^ (bits >> 30)).wrapping_mul(0xBF58_476D_1CE4_E5B9);
    bits = (bits ^ (bits >> 27)).wrapping_mul(0x94D0_49BB_1331_11EB);
    bits ^ (bits >> 31)
}

/// An array gives a cell for each element, and any other value a single one.
fn csv_row(value: &Value) -> String {
    let cells = match value {
        Value::Array(array) => array.items.iter().map(csv_cell).collect(),
        value => vec![csv_cell(value)],
    };
    // A blank line would be no row at all.
    if cells == [""] {
        return "\"\"\n".to_string();
    }
    cells.join(",") + "\n"
}

fn csv_cell(value: &Value) -> String {
    let text = value.to_string();
    let needs_quotes =
        text.starts_with(char::is_whitespace) || text.contains([',', '"', '\n', '\r']);
    if needs_quotes {
        format!("\"{}\"", text.replace('"', "\"\""))
    } else {
        text
    }
}
