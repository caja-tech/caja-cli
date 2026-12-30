//! What programs do outside: files, exports, the clock and random numbers.

use std::collections::HashSet;
use std::fs;
use std::path::PathBuf;

use caja_rt::host::Host;
use caja_rt::interpreter::{self, Limits};
use caja_rt::verify::load;

/// Runs a program that exports to this file, and returns what it prints, or the
/// error.
fn run(body: &str, export: Option<PathBuf>) -> Result<String, String> {
    let text = format!(
        ".il 1\n.needs log, fs.write\n.entry @main\n.func @main() -> Nothing\n{body}\n.end\n"
    );
    let program = load(&text).map_err(|e| e.to_string())?;
    let mut output = Vec::new();
    let host = Host::new(&mut output).with_export(export);
    interpreter::run_on(&program, host, Limits::default()).map_err(|trap| trap.message)?;
    Ok(String::from_utf8(output).unwrap())
}

/// An empty folder for one test.
fn folder(name: &str) -> PathBuf {
    let path = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join(name);
    let _ = fs::remove_dir_all(&path);
    fs::create_dir_all(&path).unwrap();
    path
}

const EXPORTS: &str = "
  .reg %a: String
  .reg %b: String
  .reg %n: Number
  .reg %row: [String]
  .reg %rows: [[String]]
  .reg %z: Number
  const %a, \"a,b\"
  const %b, \"say \\\"hi\\\"\"
  const %n, 0.10
  array %row, [%a, %b]
  array %rows, [%row, %row]
  sys _, log.export(%row)
  sys _, log.export(%n)
  sys _, log.export(%rows)
  const %a, \" x\"
  const %b, \"\"
  array %row, [%a, %b]
  sys _, log.export(%row)
  sys _, log.export(%b)
";

#[test]
fn exports_go_to_the_output_and_the_file() {
    let path = folder("exports").join("data.csv");
    let printed = run(&format!("{EXPORTS}  ret"), Some(path.clone())).unwrap();
    let row = r#"["a,b","say \"hi\""]"#;
    assert_eq!(
        printed,
        format!("{row}\n0.1\n[{row},{row}]\n[\" x\",\"\"]\n\"\"\n")
    );
    let row = r#""[a,b, say ""hi""]""#;
    let want = format!("\"a,b\",\"say \"\"hi\"\"\"\n0.1\n{row},{row}\n\" x\",\n\"\"\n");
    assert_eq!(fs::read_to_string(&path).unwrap(), want);

    // An older file is replaced, and what came before an error stays.
    let failed = run(
        "  .reg %n: Number\n  .reg %z: Number\n  const %n, 7\n  const %z, 0\n  sys _, log.export(%n)\n  div %n, %n, %z\n  ret",
        Some(path.clone()),
    );
    assert_eq!(failed.unwrap_err(), "division by zero");
    assert_eq!(fs::read_to_string(&path).unwrap(), "7\n");
}

#[test]
fn no_file_without_an_export() {
    let path = folder("no_exports").join("data.csv");
    run("  ret", Some(path.clone())).unwrap();
    assert!(!path.exists());
    run(&format!("{EXPORTS}  ret"), None).unwrap();

    let error = run(&format!("{EXPORTS}  ret"), Some(path.join("missing"))).unwrap_err();
    assert!(
        error.starts_with("cannot write '") && error.contains("data.csv"),
        "{error}"
    );
}

#[test]
fn writes_files() {
    let folder = folder("files");
    let write = |name: &str, text: &str| {
        let path = folder.join(name);
        run(
            &format!(
                "  .reg %p: String\n  .reg %t: String\n  const %p, {:?}\n  const %t, {text:?}\n  sys _, doc.write(%p, %t)\n  ret",
                path.to_str().unwrap()
            ),
            None,
        )
    };
    write("new/deep/a.txt", "first and long").unwrap();
    write("new/deep/a.txt", "é").unwrap();
    assert_eq!(
        fs::read_to_string(folder.join("new/deep/a.txt")).unwrap(),
        "é"
    );
    let error = write("new", "a folder").unwrap_err();
    assert!(error.starts_with("cannot write '"), "{error}");
}

#[test]
fn time_never_goes_back() {
    let mut output = Vec::new();
    let mut host = Host::new(&mut output);
    let mut last = host.now().unwrap();
    assert!(last.unix_seconds() > 1_700_000_000);
    for _ in 0..1000 {
        let now = host.now().unwrap();
        assert!(now >= last);
        last = now;
    }
}

#[test]
fn random_numbers_are_spread_out() {
    let mut output = Vec::new();
    let mut host = Host::new(&mut output);
    let mut seen = HashSet::new();
    let mut tenths = [0; 10];
    for _ in 0..10_000 {
        let number = host.random();
        let text = number.to_string();
        let tenth = match text.strip_prefix("0.") {
            Some(decimals) => decimals[..1].parse::<usize>().unwrap(),
            None => panic!("{text} isn't between 0 and 1"),
        };
        tenths[tenth] += 1;
        seen.insert(text);
    }
    assert!(seen.len() > 9_990);
    // 1000 each, give or take ten standard deviations.
    assert!(
        tenths.iter().all(|count| (700..1300).contains(count)),
        "{tenths:?}"
    );

    let mut others = Vec::new();
    let mut other = Host::new(&mut others);
    assert!((0..10).all(|_| !seen.contains(&other.random().to_string())));
}

/// The runtime reads the tools of a program, so their types must be right.
#[test]
fn types_of_tools() {
    let load = |types: &str| {
        let source = format!(
            ".il 1\n.needs mcp\n.entry @main\n{types}.func @main() -> Nothing\n  ret\n.end\n"
        );
        caja_rt::verify::load(&source)
            .map(|program| program.offers_tools)
            .map_err(|error| error.to_string())
    };
    let answer = ".type struct mcp.Answer { text: String, data: String?, isError: Boolean }\n";
    let tool = ".type struct mcp.Tool { name: String, description: String, schema: String, isReadOnly: Boolean, call: fn(String) -> mcp.Answer }\n";
    assert_eq!(load(&format!("{answer}{tool}")), Ok(true));
    let missing = "'.needs mcp' needs the types mcp.Tool and mcp.Answer";
    for types in ["", answer] {
        assert!(load(types).unwrap_err().ends_with(missing));
    }
    let other = tool.replace("schema: String, ", "");
    let error = load(&format!("{answer}{other}")).unwrap_err();
    assert!(error.ends_with("mcp.Tool doesn't have the fields it should"));
}
