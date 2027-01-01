//! What a program leaves for the one that takes over when its source changes,
//! with `caja run --watch`. It writes that down at once, so it doesn't matter
//! how it ends.
//!
//! The file has a line of JSON for each change: `["name","text"]` adds a text,
//! and `["name",["text","text"]]` replaces all with this name.

use std::collections::HashMap;
use std::fs::{File, OpenOptions};
use std::io::{Read, Write};
use std::path::Path;
use std::sync::{Arc, Mutex, PoisonError};

use crate::json;
use crate::value::Value;

pub struct Notes {
    file: Mutex<File>,
    /// What the programs before this one left.
    kept: HashMap<String, Vec<Value>>,
}

/// What a function of `shared.update` wants to note. It only counts once the
/// shared value has changed too.
#[derive(Default)]
pub struct Pending {
    lines: String,
    messages: Vec<String>,
}

impl Notes {
    pub fn open(path: &Path) -> Result<Notes, String> {
        let shown = path.display();
        let mut text = String::new();
        let mut options = OpenOptions::new();
        let mut file = options
            .read(true)
            .append(true)
            .create(true)
            .open(path)
            .map_err(|e| format!("cannot open '{shown}': {e}"))?;
        file.read_to_string(&mut text)
            .map_err(|e| format!("cannot read '{shown}': {e}"))?;
        // A line without its end was being written when something stopped it.
        let end = text.rfind('\n').map_or(0, |end| end + 1);
        if end < text.len() {
            file.set_len(end as u64)
                .map_err(|e| format!("cannot write '{shown}': {e}"))?;
        }
        let mut kept: HashMap<String, Vec<Value>> = HashMap::new();
        for line in text[..end].lines() {
            let (name, texts) = read_line(line).ok_or_else(|| format!("'{shown}' is damaged"))?;
            match texts {
                Value::Array(texts) => {
                    kept.insert(name, texts.items.to_vec());
                }
                text => kept.entry(name).or_default().push(text),
            }
        }
        let file = Mutex::new(file);
        Ok(Notes { file, kept })
    }

    pub fn kept(&self, name: &str) -> Vec<Value> {
        self.kept.get(name).cloned().unwrap_or_default()
    }

    /// Does what was noted, and says what there is to say.
    pub fn write(&self, pending: &Pending) -> Result<(), String> {
        if !pending.lines.is_empty() {
            let mut file = self.file.lock().unwrap_or_else(PoisonError::into_inner);
            file.write_all(pending.lines.as_bytes())
                .map_err(|e| format!("cannot keep anything for the next program: {e}"))?;
        }
        for message in &pending.messages {
            eprintln!("[watch] {message}");
        }
        Ok(())
    }
}

fn read_line(line: &str) -> Option<(String, Value)> {
    let Value::Array(parts) = json::parse_any(line).ok()? else {
        return None;
    };
    let [Value::String(name), texts] = parts.items.as_ref() else {
        return None;
    };
    Some((name.to_string(), texts.clone()))
}

impl Pending {
    pub fn is_empty(&self) -> bool {
        self.lines.is_empty() && self.messages.is_empty()
    }

    /// Notes a text, or an array that replaces all texts.
    pub fn note(&mut self, name: &Value, texts: &Value) -> Result<(), String> {
        self.lines += &json::write(&Value::array(vec![name.clone(), texts.clone()]))?;
        self.lines.push('\n');
        Ok(())
    }

    pub fn tell(&mut self, message: &Value) {
        self.messages.push(message.to_string());
    }
}

/// A shared value for all threads of a program, if it is watched.
pub type SharedNotes = Option<Arc<Notes>>;

#[cfg(test)]
mod tests {
    use super::*;

    fn text(text: &str) -> Value {
        Value::String(text.into())
    }

    #[test]
    fn the_next_program_gets_what_was_kept() {
        let path = std::env::temp_dir().join(format!("caja-restart-{}", std::process::id()));
        let _ = std::fs::remove_file(&path);
        let write = |changes: &[(&str, Value)]| {
            let mut pending = Pending::default();
            for (name, texts) in changes {
                pending.note(&text(name), texts).unwrap();
            }
            let notes = Notes::open(&path).unwrap();
            notes.write(&pending).unwrap();
            // Only the next one sees it.
            notes.kept("a")
        };
        assert!(write(&[("a", text("1\n\"é")), ("b", text("x"))]).is_empty());
        assert_eq!(write(&[("a", text("2"))]), [text("1\n\"é")]);
        assert_eq!(write(&[]), [text("1\n\"é"), text("2")]);
        // Something stopped a program while it was writing.
        let mut file = OpenOptions::new().append(true).open(&path).unwrap();
        file.write_all(b"[\"a\",\"3").unwrap();
        write(&[
            ("a", Value::array(vec![text("4"), text("5")])),
            ("a", text("6")),
        ]);
        assert_eq!(
            write(&[("a", Value::array(vec![]))]),
            [text("4"), text("5"), text("6")]
        );
        assert!(write(&[]).is_empty());
        assert_eq!(Notes::open(&path).unwrap().kept("b"), [text("x")]);
        std::fs::write(&path, "nonsense\n").unwrap();
        assert!(Notes::open(&path).is_err());
        std::fs::remove_file(&path).unwrap();
    }
}
