//! Notices when somebody asks the program to stop, with Ctrl+C or `kill`.
//!
//! Without a server, nothing here runs, and the system ends the program.

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, OnceLock};
use std::time::Duration;

use signal_hook::consts::{SIGINT, SIGTERM};
use signal_hook::flag;

/// How often to look for a signal. A handler can do little more than to set a
/// flag.
const INTERVAL: Duration = Duration::from_millis(50);

/// From when on a second signal ends the program at once. `caja` passes on the
/// signals it gets, so Ctrl+C can arrive twice.
const PATIENCE: Duration = Duration::from_secs(1);

struct Flags {
    is_asked: Arc<AtomicBool>,
    is_impatient: Arc<AtomicBool>,
}

static FLAGS: OnceLock<Result<Flags, String>> = OnceLock::new();

/// Starts to look out for signals, instead of ending when one comes.
pub fn prepare() -> Result<(), String> {
    let flags = FLAGS.get_or_init(|| {
        let flags = Flags {
            is_asked: Arc::default(),
            is_impatient: Arc::default(),
        };
        for signal in [SIGINT, SIGTERM] {
            // What a shell reports for a program that a signal ended.
            let status = 128 + signal;
            flag::register_conditional_shutdown(signal, status, flags.is_impatient.clone())
                .and_then(|_| flag::register(signal, flags.is_asked.clone()))
                .map_err(|error| format!("cannot listen for signals: {error}"))?;
        }
        Ok(flags)
    });
    flags.as_ref().map(|_| ()).map_err(Clone::clone)
}

/// Waits until the program is asked to stop.
pub fn wait() {
    let Some(Ok(flags)) = FLAGS.get() else {
        unreachable!("a server prepares before it waits");
    };
    while !flags.is_asked.load(Ordering::Relaxed) {
        std::thread::sleep(INTERVAL);
    }
    let is_impatient = flags.is_impatient.clone();
    std::thread::spawn(move || {
        std::thread::sleep(PATIENCE);
        is_impatient.store(true, Ordering::Relaxed);
    });
}
