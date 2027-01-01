//! Built-ins, called directly. What programs see is covered by the
//! conformance suite; these check many values against slower code.

use std::sync::Arc;

use std::collections::HashMap;

use caja_rt::builtins::{native, signatures};
use caja_rt::json;
use caja_rt::number::Number;
use caja_rt::syntax::Type;
use caja_rt::value::{Key, Value};

fn call(name: &str, mut arguments: Vec<Value>) -> Result<Value, String> {
    native(name).unwrap()(&mut arguments)
}

fn number(value: i128) -> Value {
    Value::Number(Number::from(value))
}

fn text(value: &str) -> Value {
    Value::String(value.into())
}

fn shown(name: &str, arguments: Vec<Value>) -> String {
    match call(name, arguments) {
        Ok(value) => value.to_string(),
        Err(message) => message,
    }
}

/// Walks every day there is, with a calendar that only knows how to count.
#[test]
fn dates_match_a_simple_calendar() {
    let mut date = call("date.new", vec![number(0), number(1), number(1)]).unwrap();
    // January 1 of year 0 was a Saturday.
    let mut weekday = 6;
    let first = date.clone();
    let mut count = 0;
    for year in 0..10_000 {
        let is_leap = year % 4 == 0 && (year % 100 != 0 || year % 400 == 0);
        let february = if is_leap { 29 } else { 28 };
        for (month, days) in [31, february, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]
            .into_iter()
            .enumerate()
        {
            for day in 1..=days {
                let month = month as i128 + 1;
                let written = format!("{year:04}-{month:02}-{day:02}");
                assert_eq!(date.to_string(), written);
                assert_eq!(
                    call("date.new", vec![number(year), number(month), number(day)]),
                    Ok(date.clone())
                );
                assert_eq!(call("date.parse", vec![text(&written)]), Ok(date.clone()));
                assert_eq!(
                    call("date.weekday", vec![date.clone()]),
                    Ok(number(weekday))
                );
                weekday = (weekday + 1) % 7;
                let next = call("date.addDays", vec![date.clone(), number(1)]);
                if written == "9999-12-31" {
                    assert_eq!(next, Err("date out of range".to_string()));
                    let days = call("date.diffDays", vec![first.clone(), date]);
                    assert_eq!(days, Ok(number(count)));
                    return;
                }
                date = next.unwrap();
                count += 1;
            }
        }
    }
}

#[test]
fn far_dates_are_out_of_range() {
    let huge = 9_999_999_999_999_999_999_999_999_999_999_999;
    let new = |y, m, d| shown("date.new", vec![number(y), number(m), number(d)]);
    for n in [huge, -huge] {
        assert_eq!(new(n, 1, 1), "date out of range");
        assert_eq!(new(2026, n, 1), "date out of range");
        assert_eq!(new(2026, 1, n), "date out of range");
    }
    assert_eq!(new(2026, 13, 1), "2027-01-01");
    assert_eq!(new(2026, 3, 0), "2026-02-28");
    assert_eq!(new(2026, 0, 31), "2025-12-31");
    assert_eq!(new(2026, -11, 1), "2025-01-01");
    assert_eq!(new(12_026, -119_999, 1), "2026-01-01");
}

#[test]
fn instants_and_durations_keep_every_nanosecond() {
    let instant = |s, n| call("time.unix", vec![number(s), number(n)]);
    assert_eq!(
        instant(0, -1).unwrap().to_string(),
        "1969-12-31 23:59:59.999999999"
    );
    assert_eq!(
        instant(0, 10).unwrap().to_string(),
        "1970-01-01 00:00:00.00000001"
    );
    assert_eq!(
        instant(-62_167_219_200, 0).unwrap().to_string(),
        "0000-01-01 00:00:00"
    );
    assert_eq!(
        instant(-62_167_219_200, -1),
        Err("date out of range".into())
    );
    assert_eq!(
        instant(253_402_300_799, 999_999_999).unwrap().to_string(),
        "9999-12-31 23:59:59.999999999"
    );
    assert_eq!(instant(253_402_300_800, 0), Err("date out of range".into()));
    assert_eq!(
        instant(9_999_999_999_999_999_999_999_999_999_999_999, 0),
        Err("date out of range".into())
    );
    for (written, shown) in [
        ("0", "0s"),
        ("-0", "0s"),
        ("1ns", "1ns"),
        ("1us", "1µs"),
        ("1µs", "1µs"),
        ("1μs", "1µs"),
        ("1500ns", "1.5µs"),
        ("999999999ns", "999.999999ms"),
        ("1000ms", "1s"),
        ("1.5h", "1h30m0s"),
        ("-1h", "-1h0m0s"),
        ("+90m", "1h30m0s"),
        ("1m1.05s", "1m1.05s"),
        (".5s", "500ms"),
        ("1.s", "1s"),
        ("1s1s", "2s"),
        ("0.9999999999s", "999.999999ms"),
        ("87658200h", "87658200h0m0s"),
    ] {
        let duration = call("time.parseDuration", vec![text(written)]).unwrap();
        assert_eq!(duration.to_string(), shown, "{written}");
        let again = call("time.parseDuration", vec![text(shown)]);
        assert_eq!(again, Ok(duration), "{written}");
    }
    for wrong in [
        "",
        "-",
        "1",
        "h",
        "1 h",
        "1h ",
        "1d",
        ".s",
        "1..5s",
        "1h-5m",
        "--1s",
        "1H",
        "87658201h",
        "99999999999999999999999999999999999999999999h",
    ] {
        assert_eq!(
            call("time.parseDuration", vec![text(wrong)]),
            Ok(Value::Nil),
            "{wrong}"
        );
    }
}

#[test]
fn formats() {
    let half = || Value::Number(Number::parse("2.5").unwrap());
    for (format, value, want) in [
        ("%s", text("é"), "é"),
        ("%4s|", text("é"), "   é|"),
        ("%-4v|", text("é"), "é   |"),
        ("100%% %d%%", number(5), "100% 5%"),
        ("%05d", number(-42), "-0042"),
        ("%+d", number(42), "+42"),
        ("%+05d", number(42), "+0042"),
        ("%-05d|", number(42), "42   |"),
        (
            "%d",
            number(10i128.pow(33)),
            "1000000000000000000000000000000000",
        ),
        ("%f", half(), "2.500000"),
        ("%.0f", half(), "2"),
        (
            "%.f",
            half(),
            "invalid format '%.f': it needs exactly one of %s, %v, %d, %f and %t",
        ),
        ("%8.2f|", half(), "    2.50|"),
        ("%t", Value::Boolean(true), "true"),
        ("%d", half(), "expected a whole number, found 2.5"),
        ("%d", text("a"), "expected Number, found a String"),
        ("%t", Value::Nil, "expected Boolean, found nil"),
    ] {
        assert_eq!(
            shown("string.format", vec![text(format), value]),
            want,
            "{format}"
        );
    }
    for wrong in [
        "",
        "a",
        "%",
        "%%",
        "%5",
        "%x",
        "%d%d",
        "% d",
        "%1001d",
        "%.1001f",
        "%.2d",
        "%+s",
        "%0s",
        "%é",
        "%99999999999999999999d",
    ] {
        let got = shown("string.format", vec![text(wrong), number(1)]);
        assert!(got.starts_with("invalid format"), "{wrong}: {got}");
    }
}

#[test]
fn json_survives_a_round_trip() {
    let source = r#" {"a" : [1, -0.5, 1.50e2, [], {}, "\"\\\/\b\f\n\r\t\u00e9\ud83d\ude00\ud83d"],
        "n": null, "b": {"t": true, "f": false}, "a": 12345678901234567890.12345 } "#;
    let value = json::parse(source).unwrap();
    let written = json::write(&value).unwrap();
    assert_eq!(
        written,
        r#"{"a":12345678901234567890.12345,"b":{"f":false,"t":true},"n":null}"#
    );
    assert_eq!(json::parse(&written), Ok(value));
    let strings = "{\"a\":[\"\\\"\\\\/\\b\\f\\n\\r\\t\u{e9}\u{1f600}\u{fffd}\\u0001\u{7f}\\u003c\\u003e\\u0026\\u2028\"]}";
    let value = json::parse(strings).unwrap();
    assert_eq!(json::write(&value).unwrap(), strings);
}

#[test]
fn json_errors_say_where() {
    for (source, want) in [
        ("", "expected an object at line 1, column 1"),
        ("[1]", "expected an object at line 1, column 1"),
        ("null", "expected an object at line 1, column 1"),
        ("{", "expected a key in quotes at line 1, column 2"),
        ("{a: 1}", "expected a key in quotes at line 1, column 2"),
        ("{\"é\" 1}", "expected ':' at line 1, column 6"),
        ("{\"a\":\n }", "expected a value at line 2, column 2"),
        (
            "{\"a\": 1,}",
            "expected a key in quotes at line 1, column 9",
        ),
        ("{\"a\": [1,]}", "expected a value at line 1, column 10"),
        ("{\"a\": [1}", "expected ',' or ']' at line 1, column 9"),
        ("{\"a\": 1]", "expected ',' or '}' at line 1, column 8"),
        (
            "{\"a\": 1} 2",
            "expected the end of the text at line 1, column 10",
        ),
        (
            "{\"a\": \"",
            "a string has no closing quote at line 1, column 8",
        ),
        ("{\"a\": \"\\x\"}", "invalid escape at line 1, column 9"),
        ("{\"a\": \"\\u12\"}", "invalid escape at line 1, column 10"),
        (
            "{\"a\": \"\n\"}",
            "a string has a control character at line 1, column 8",
        ),
        ("{\"a\": nul}", "expected a value at line 1, column 7"),
    ] {
        assert_eq!(
            json::parse(source),
            Err(format!("invalid JSON: {want}")),
            "{source}"
        );
    }
    for wrong in [
        "01", "1.", ".5", "+1", "-", "1e", "--1", "1.e5", "-.5", "1-2",
    ] {
        let got = json::parse(&format!("{{\"a\": {wrong}}}")).unwrap_err();
        assert!(got.starts_with("invalid JSON"), "{wrong}: {got}");
    }
    assert_eq!(
        json::parse("{\"a\": 1e9999}"),
        Err("number too large".into())
    );
}

#[test]
fn deep_json_does_not_overflow_the_stack() {
    let depth = 300_000;
    let source = format!("{{\"a\":{}{}}}", "[".repeat(depth), "]".repeat(depth));
    let value = json::parse(&source).unwrap();
    assert_eq!(json::write(&value).unwrap(), source);
}

#[test]
fn changing_an_array_leaves_other_uses_alone() {
    let array = Value::array(vec![number(1), number(2)]);
    for (name, arguments) in [
        ("array.push", vec![array.clone(), number(3)]),
        ("array.pop", vec![array.clone()]),
        ("array.join", vec![array.clone(), array.clone()]),
        ("array.copy", vec![array.clone()]),
    ] {
        let result = call(name, arguments).unwrap();
        assert_eq!(array.to_string(), "[1, 2]", "{name} gave {result}");
    }
    // With a single owner, the same storage is used again.
    let array = Value::array(vec![number(1), number(2)]);
    let Value::Array(storage) = &array else {
        unreachable!()
    };
    let before = Arc::as_ptr(storage);
    let Value::Array(result) = call("array.push", vec![array, number(3)]).unwrap() else {
        unreachable!()
    };
    assert_eq!(Arc::as_ptr(&result), before);
}

/// Calls every built-in with many unusual arguments. They may fail, but not
/// panic, and what they give has the type the table says.
#[test]
fn strange_arguments_never_panic() {
    let numbers = [
        "0",
        "1",
        "-1",
        "2.5",
        "-0.5",
        "1e-6143",
        "1e34",
        "9.999999999999999999999999999999999e6144",
        "-9.999999999999999999999999999999999e6144",
        "9999999999999999999999999999999999",
        "-9999999999999999999999999999999999",
        "253402300799",
    ]
    .map(|n| Value::Number(Number::parse(n).unwrap()));
    let texts = [
        "",
        "é",
        "%.1000f",
        "YYYY-MM-DD[",
        "DD",
        "1h",
        "{\"a\":[]}",
        "2028-02-29",
    ]
    .map(text);
    let made = |name: &str, arguments: &[&[Value]]| -> Vec<Value> {
        let combinations = arguments.iter().fold(vec![vec![]], |all, values| {
            all.iter()
                .flat_map(|start: &Vec<Value>| {
                    values
                        .iter()
                        .map(|v| [&start[..], std::slice::from_ref(v)].concat())
                })
                .collect()
        });
        let results = combinations.into_iter().map(|c| call(name, c));
        results.filter_map(Result::ok).collect()
    };
    let array = |items: &[Value]| Value::array(items.to_vec());
    let mut values: HashMap<String, Vec<Value>> = HashMap::from([
        ("Number".to_string(), numbers.to_vec()),
        ("String".to_string(), texts.to_vec()),
        ("Boolean".to_string(), vec![Value::Boolean(true)]),
        ("[T]".to_string(), vec![array(&[]), array(&numbers)]),
        ("[String]".to_string(), vec![array(&[]), array(&texts)]),
    ]);
    values.insert("T".to_string(), numbers.to_vec());
    values.insert("K".to_string(), texts.to_vec());
    let map = texts
        .iter()
        .map(|t| (Key::new(t).unwrap(), numbers[1].clone()));
    values.insert(
        "map[K]V".to_string(),
        vec![Value::map(map.collect()), Value::map(Default::default())],
    );
    let mut dates = made("date.new", &[&numbers[..3], &numbers[..3], &numbers[..3]]);
    dates.push(call("date.parse", vec![text("9999-12-31")]).unwrap());
    let instants = made("time.unix", &[&numbers, &numbers[..3]]);
    let durations = made("time.hours", &[&numbers]);
    values.insert("Date".to_string(), dates);
    values.insert("Instant".to_string(), instants);
    values.insert("Duration".to_string(), durations);
    let any = values
        .values()
        .flatten()
        .cloned()
        .chain([Value::Nil])
        .collect();
    values.insert("Any".to_string(), any);

    for (name, signatures) in signatures() {
        for signature in signatures.iter().filter(|s| s.effects.is_empty()) {
            let arguments: Vec<&[Value]> = (signature.parameters.iter())
                .map(|ty| &values[&ty.to_string()][..])
                .collect();
            for result in made(&name, &arguments) {
                let kind = match &signature.result {
                    Type::Nullable(_) if result == Value::Nil => continue,
                    Type::Nullable(inner) => (**inner).clone(),
                    ty => ty.clone(),
                };
                let wanted = match kind {
                    Type::Number => "a Number",
                    Type::String => "a String",
                    Type::Boolean => "a Boolean",
                    Type::Date => "a Date",
                    Type::Instant => "an Instant",
                    Type::Duration => "a Duration",
                    Type::Array(_) => "an array",
                    Type::Map(..) => "a map",
                    _ => continue,
                };
                assert_eq!(result.kind(), wanted, "{name}");
                // Its text form must not panic either.
                let _ = result.to_string().len();
            }
        }
    }
}

#[test]
fn strict_json_refuses_what_would_get_lost() {
    for (source, problem) in [
        (
            "{\"a\":1,\"a\":1}",
            "'a' appears a second time at line 1, column 8",
        ),
        (
            "[{\"a\":{\"b\":1, \"b\" : 2}}]",
            "'b' appears a second time at line 1, column 15",
        ),
        (
            "-12345678901234567890123456789012345e-3",
            "a number with more than 34 digits at line 1, column 1",
        ),
        ("01", "invalid number at line 1, column 1"),
        ("1,", "expected the end of the text at line 1, column 2"),
    ] {
        assert_eq!(
            json::parse_strictly(source),
            Err(format!("invalid JSON: {problem}")),
            "{source}"
        );
    }
    // The same key in two objects, and zeros at the ends of a number.
    for source in [
        "[{\"a\":1},{\"a\":1}]",
        "{\"a\":{\"a\":1}}",
        "0.00000000000000000000000000000000000000100",
        "1234567890123456789012345678901234000e-3",
    ] {
        assert!(json::parse_strictly(source).is_ok(), "{source}");
    }
}

#[test]
fn json_as_deep_as_the_text_is_long() {
    let source = "[".repeat(200_000) + &"]".repeat(200_000);
    assert!(json::parse_strictly(&source).is_ok());
}
