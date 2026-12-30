//! Serves the files of a folder.

use std::fs::File;
use std::io::{Read, Seek, SeekFrom};
use std::path::PathBuf;
use std::time::SystemTime;

use super::server::{Answer, Content};
use super::{Headers, header};
use crate::time::Instant;

/// The answer for a path in a folder. The parts of the path are decoded.
pub fn serve(folder: &str, parts: &[String], headers: &Headers) -> Answer {
    find(folder, parts, headers).unwrap_or_else(|| Answer::error(404))
}

fn find(folder: &str, parts: &[String], headers: &Headers) -> Option<Answer> {
    let mut path = PathBuf::from(folder);
    let (last, folders) = parts.split_last()?;
    for part in folders
        .iter()
        .chain(Some(last).filter(|part| !part.is_empty()))
    {
        // This also keeps `..` from leaving the folder. A decoded slash would
        // hide it, and on Windows so would a drive or a backslash.
        if part.is_empty() || part.starts_with('.') || part.contains(['/', '\\', ':', '\0']) {
            return None;
        }
        path.push(part);
    }
    if last.is_empty() {
        path.push("index.html");
    } else if path.is_dir() {
        return path.join("index.html").is_file().then(Answer::with_slash);
    }
    // Opening something else, such as a pipe, could wait forever.
    if !path.is_file() {
        return None;
    }
    let mut file = File::open(&path).ok()?;
    let details = file.metadata().ok()?;
    let size = details.len();

    let mut answer = Answer::new(200);
    let modified = details.modified().ok().and_then(http_date);
    if let Some(modified) = &modified {
        answer.header("Last-Modified", modified);
        if header(headers, "If-Modified-Since") == Some(modified) {
            answer.status = 304;
            return Some(answer);
        }
    }
    answer.header("Accept-Ranges", "bytes");
    let is_current = header(headers, "If-Range").is_none_or(|v| Some(v) == modified.as_deref());
    let range = header(headers, "Range").filter(|_| is_current);
    let (start, length) = match range.map_or(Range::All, |range| read_range(range, size)) {
        Range::All => (0, size),
        Range::Part(start, length) => {
            answer.status = 206;
            let end = start + length - 1;
            answer.header("Content-Range", &format!("bytes {start}-{end}/{size}"));
            (start, length)
        }
        Range::Outside => {
            let mut answer = Answer::error(416);
            answer.header("Content-Range", &format!("bytes */{size}"));
            return Some(answer);
        }
    };
    let kind = match path
        .extension()
        .and_then(|e| e.to_str())
        .and_then(content_type)
    {
        Some(kind) => kind,
        None if is_text(&mut file) => "text/plain; charset=utf-8",
        None => "application/octet-stream",
    };
    answer.header("Content-Type", kind);
    file.seek(SeekFrom::Start(start)).ok()?;
    answer.content = Content::File(file, length);
    Some(answer)
}

#[derive(Debug, PartialEq, Eq)]
enum Range {
    All,
    /// The start and the length, which is never zero.
    Part(u64, u64),
    Outside,
}

/// Reads `bytes=0-99`. For more than one range, or something it doesn't know,
/// the answer may be the whole file.
fn read_range(text: &str, size: u64) -> Range {
    let read = || {
        let (first, last) = text.strip_prefix("bytes=")?.trim().split_once('-')?;
        let number = |text: &str| {
            let is_number = !text.is_empty() && text.bytes().all(|b| b.is_ascii_digit());
            is_number.then(|| text.parse().unwrap_or(u64::MAX))
        };
        if first.is_empty() {
            let length = number(last)?.min(size);
            return Some((size - length, length));
        }
        let first = number(first)?;
        let last = if last.is_empty() {
            u64::MAX
        } else {
            number(last)?
        };
        if last < first {
            return None;
        }
        Some((
            first,
            last.min(size.saturating_sub(1))
                .saturating_add(1)
                .saturating_sub(first),
        ))
    };
    match read() {
        None => Range::All,
        Some((start, length)) if start >= size || length == 0 => Range::Outside,
        Some((start, length)) => Range::Part(start, length),
    }
}

fn is_text(file: &mut File) -> bool {
    let mut start = Vec::new();
    if file.take(512).read_to_end(&mut start).is_err() || start.contains(&0) {
        return false;
    }
    // The last character may be cut.
    std::str::from_utf8(&start).map_or_else(|e| e.error_len().is_none(), |_| true)
}

/// Like `Mon, 28 Dec 2026 13:40:00 GMT`.
pub fn http_date(time: SystemTime) -> Option<String> {
    const DAYS: [&str; 7] = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
    const MONTHS: [&str; 12] = [
        "Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec",
    ];
    let seconds = time.duration_since(SystemTime::UNIX_EPOCH).ok()?.as_secs();
    let date = Instant::from_unix(i128::from(seconds), 0).ok()?.date();
    let (year, month, day) = date.parts();
    Some(format!(
        "{}, {day:02} {} {year:04} {:02}:{:02}:{:02} GMT",
        DAYS[date.weekday() as usize % 7],
        MONTHS[month as usize - 1],
        seconds / 3600 % 24,
        seconds / 60 % 60,
        seconds % 60,
    ))
}

fn content_type(extension: &str) -> Option<&'static str> {
    Some(match extension.to_ascii_lowercase().as_str() {
        "html" | "htm" => "text/html; charset=utf-8",
        "css" => "text/css; charset=utf-8",
        "js" | "mjs" => "text/javascript; charset=utf-8",
        "json" | "map" => "application/json",
        "webmanifest" => "application/manifest+json",
        "txt" => "text/plain; charset=utf-8",
        "md" => "text/markdown; charset=utf-8",
        "csv" => "text/csv; charset=utf-8",
        "xml" => "text/xml; charset=utf-8",
        "svg" => "image/svg+xml",
        "png" => "image/png",
        "jpg" | "jpeg" => "image/jpeg",
        "gif" => "image/gif",
        "webp" => "image/webp",
        "avif" => "image/avif",
        "ico" => "image/x-icon",
        "woff" => "font/woff",
        "woff2" => "font/woff2",
        "ttf" => "font/ttf",
        "otf" => "font/otf",
        "mp3" => "audio/mpeg",
        "wav" => "audio/wav",
        "mp4" => "video/mp4",
        "webm" => "video/webm",
        "pdf" => "application/pdf",
        "zip" => "application/zip",
        "wasm" => "application/wasm",
        _ => return None,
    })
}

#[cfg(test)]
mod tests {
    use std::time::Duration;

    use super::*;

    #[test]
    fn writes_dates() {
        let date = |seconds| http_date(SystemTime::UNIX_EPOCH + Duration::from_secs(seconds));
        assert_eq!(date(0).unwrap(), "Thu, 01 Jan 1970 00:00:00 GMT");
        assert_eq!(date(784_111_777).unwrap(), "Sun, 06 Nov 1994 08:49:37 GMT");
        assert_eq!(
            date(1_709_210_096).unwrap(),
            "Thu, 29 Feb 2024 12:34:56 GMT"
        );
    }

    #[test]
    fn reads_ranges() {
        for (text, want) in [
            ("bytes=0-0", Range::Part(0, 1)),
            ("bytes=2-4", Range::Part(2, 3)),
            ("bytes=2-", Range::Part(2, 8)),
            ("bytes=2-99", Range::Part(2, 8)),
            ("bytes=-3", Range::Part(7, 3)),
            ("bytes=-99", Range::Part(0, 10)),
            ("bytes=-0", Range::Outside),
            ("bytes=10-", Range::Outside),
            ("bytes=99999999999999999999-", Range::Outside),
            ("bytes=4-2", Range::All),
            ("bytes=0-1,3-4", Range::All),
            ("bytes=-", Range::All),
            ("lines=1-2", Range::All),
        ] {
            assert_eq!(read_range(text, 10), want, "{text}");
        }
        assert_eq!(read_range("bytes=0-", 0), Range::Outside);
    }
}
