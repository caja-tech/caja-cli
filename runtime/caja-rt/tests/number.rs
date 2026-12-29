use caja_rt::number::{Number, NumberError};

fn n(text: &str) -> Number {
    Number::parse(text).unwrap_or_else(|| panic!("{text} should parse"))
}

/// Each line is `op a b result`, computed by `number_vectors.py`.
#[test]
fn matches_python_decimal() {
    check_vectors("number_vectors.txt");
}

#[test]
fn short_ways_match_python_decimal() {
    check_vectors("edge_vectors.txt");
}

#[test]
fn functions_match_python_decimal() {
    check_vectors("function_vectors.txt");
}

fn check_vectors(file: &str) {
    let path = std::env::var("CAJA_NUMBER_VECTORS")
        .unwrap_or_else(|_| format!("{}/tests/{file}", env!("CARGO_MANIFEST_DIR")));
    let vectors = std::fs::read_to_string(path).unwrap();
    let mut wrong = Vec::new();
    for line in vectors.lines() {
        let [op, a, b, want] = line.split(' ').collect::<Vec<_>>()[..] else {
            panic!("bad vector: {line}");
        };
        let (a, b) = (n(a), n(b));
        let got = match op {
            "add" => a.checked_add(b),
            "sub" => a.checked_sub(b),
            "mul" => a.checked_mul(b),
            "div" => a.checked_div(b),
            "rem" => a.checked_rem(b),
            "pow" => a.checked_pow(b),
            "cmp" => Ok(n(&(a.cmp(&b) as i8).to_string())),
            "sqrt" => a.sqrt(),
            "log" => a.log(b),
            "floor" => Ok(a.floor()),
            "ceil" => Ok(a.ceil()),
            "round" => Ok(a.round()),
            "fixed" => {
                let (negative, digits) = a.to_fixed(b.to_index().unwrap());
                let got = format!("{}{digits}", if negative { "-" } else { "" });
                if got != want {
                    wrong.push(format!("{line} got {got}"));
                }
                continue;
            }
            _ => panic!("bad operation: {line}"),
        };
        let got = got.map_or_else(|e| e.to_string().replace(' ', "_"), |v| v.to_string());
        let want_text =
            Number::from_text(want).map_or(want.to_string(), |v| v.unwrap().to_string());
        if got != want_text {
            wrong.push(format!("{line} got {got}"));
        }
    }
    assert!(
        wrong.is_empty(),
        "{} wrong:\n{}",
        wrong.len(),
        wrong[..wrong.len().min(20)].join("\n")
    );
}

#[test]
fn prints_the_documented_text_form() {
    for (input, want) in [
        ("0", "0"),
        ("-0", "0"),
        ("1000000", "1000000"),
        ("1.50", "1.5"),
        ("0.05", "0.05"),
        ("-12.034", "-12.034"),
        (
            "9999999999999999999999999999999999",
            "9999999999999999999999999999999999",
        ),
        ("1e33", "1000000000000000000000000000000000"),
        ("1e34", "1e34"),
        ("15e39", "1.5e40"),
        ("0.0000000001", "0.0000000001"),
        ("0.00000000001", "1e-11"),
    ] {
        assert_eq!(n(input).to_string(), want, "{input}");
        assert_eq!(n(want), n(input), "{input} should survive a round trip");
    }
}

#[test]
fn equal_values_are_identical() {
    assert_eq!(n("1.0"), n("1"));
    assert_eq!(n("1e40"), n("10e39"));
    assert_eq!(n("0.1").checked_add(n("0.2")), Ok(n("0.3")));
}

#[test]
fn undefined_results_are_errors() {
    let max = n("9.999999999999999999999999999999999e6144");
    assert_eq!(n("1").checked_div(n("0")), Err(NumberError::DivisionByZero));
    assert_eq!(n("0").checked_div(n("0")), Err(NumberError::DivisionByZero));
    assert_eq!(n("1").checked_rem(n("0")), Err(NumberError::DivisionByZero));
    assert_eq!(
        n("0").checked_pow(n("-1")),
        Err(NumberError::DivisionByZero)
    );
    assert_eq!(n("-8").checked_pow(n("0.5")), Err(NumberError::Undefined));
    assert_eq!(max.checked_add(max), Err(NumberError::TooLarge));
    assert_eq!(n("10").checked_pow(n("1e6000")), Err(NumberError::TooLarge));
    assert_eq!(n("1e-6143").checked_div(n("10")), Ok(n("0")));
    assert_eq!(n("10").checked_pow(n("-1e6000")), Ok(n("0")));
}

#[test]
fn malformed_text_is_rejected() {
    for text in [
        "",
        "-",
        ".5",
        "5.",
        "1.2.3",
        "1e",
        "1e99999",
        "0x1",
        "+1",
        "1 ",
        "é",
        "1e2147483648",
        "12345678901234567890123456789012345",
    ] {
        assert_eq!(Number::parse(text), None, "{text:?}");
    }
}

/// `x^1.5` for a perfect square is exact, and here lies halfway between two
/// 34-digit numbers. No amount of extra precision would settle it.
#[test]
fn exact_ties_round_to_even() {
    for (root, want) in [
        ("300000000005", "2700000000135000000002250000000012e1"),
        ("300000000015", "2700000000405000000020250000000338e1"),
    ] {
        let square = n(root).checked_pow(n("2")).unwrap();
        assert_eq!(square.checked_pow(n("1.5")), Ok(n(want)), "{root}");
    }
}

#[test]
fn reads_numbers_from_text() {
    for (text, want) in [
        ("12", "12"),
        ("+12", "12"),
        ("-0.50", "-0.5"),
        (".5", "0.5"),
        ("5.", "5"),
        ("1.5E+40", "1.5e40"),
        ("007", "7"),
        ("0e99999999999999999999", "0"),
        ("1e-99999999999999999999", "0"),
        ("-0", "0"),
        // 35 digits: ties go to the even digit, unless there is more.
        ("1.0000000000000000000000000000000005", "1"),
        (
            "1.00000000000000000000000000000000050001",
            "1.000000000000000000000000000000001",
        ),
        (
            "1.0000000000000000000000000000000015",
            "1.000000000000000000000000000000002",
        ),
    ] {
        assert_eq!(Number::from_text(text), Some(Ok(n(want))), "{text}");
    }
    for text in [
        "", "-", ".", "e5", "1e", "1e+", " 1", "1 ", "1_000", "0x10", "NaN", "Inf", "1.2.3", "--1",
        "१",
    ] {
        assert_eq!(Number::from_text(text), None, "{text}");
    }
    for text in ["1e6145", "-1e99999999999999999999"] {
        assert_eq!(
            Number::from_text(text),
            Some(Err(NumberError::TooLarge)),
            "{text}"
        );
    }
}
