//! Finds the program inside the runtime's own file, if `caja build` has put
//! one there.

use std::fs::File;
use std::hint::black_box;
use std::io::{self, ErrorKind, Read, Seek, SeekFrom};

const MARKER: usize = 16;

/// `internal/bundle` looks for the text, and writes after it where the program
/// starts in the file, and how long it is. No other constant may contain the
/// text, or it would find two.
#[used]
static SLOT: [u8; 32] = *b"caja program at\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0";

/// The text of the program, or `None` if this is only the runtime.
pub fn program() -> io::Result<Option<String>> {
    // The compiler must not take the numbers for the ones above.
    let slot = black_box(&SLOT);
    let number = |start: usize| {
        let bytes = slot[start..start + 8].try_into();
        u64::from_le_bytes(bytes.expect("it has 8 bytes"))
    };
    let (start, length) = (number(MARKER), number(MARKER + 8));
    if start == 0 {
        return Ok(None);
    }
    let mut file = File::open(std::env::current_exe()?)?;
    file.seek(SeekFrom::Start(start))?;
    let mut text = String::new();
    file.take(length).read_to_string(&mut text)?;
    if text.len() as u64 != length {
        return Err(ErrorKind::UnexpectedEof.into());
    }
    Ok(Some(text))
}
