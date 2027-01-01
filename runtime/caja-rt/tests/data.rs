//! Structs, arrays and maps, in programs written directly in IL.

use std::collections::BTreeMap;
use std::fmt::Write;

use caja_rt::interpreter::{self, Limits};
use caja_rt::value::{Key, Value};
use caja_rt::verify::load;

const TYPES: &str = ".il 1
.entry @main
.type struct t.Node { value: Number, next: t.Node? }
.type struct t.Cat { name: String }
.type struct t.Box { items: [Number], byName: map[String]t.Cat, pet: t.Pet? }
.type union t.Pet = t.Cat | t.Node
";

/// A program whose entry function returns `Any` and has these registers.
fn program(body: &str) -> String {
    format!(
        "{TYPES}.func @main() -> Any
  .reg %n: Number
  .reg %s: String
  .reg %b: Boolean
  .reg %a: Any
  .reg %cat: t.Cat
  .reg %cat.2: t.Cat?
  .reg %pet: t.Pet
  .reg %node: t.Node
  .reg %box: t.Box
  .reg %box.2: t.Box
  .reg %ns: [Number]
  .reg %as: [Any]
  .reg %m: map[String]Number
  .reg %am: map[Any]Any
  .reg %cats: map[String]t.Cat
{body}
.end
"
    )
}

fn run(body: &str) -> Result<String, String> {
    let source = program(body);
    let program = load(&source).unwrap_or_else(|e| panic!("{e}\n{source}"));
    match interpreter::run(&program, &mut Vec::new(), Limits::default()) {
        Ok(value) => Ok(value.unwrap().to_string()),
        Err(trap) => Err(trap.message),
    }
}

const BOX: &str = "  const %n, 1
  array %ns, [%n, %n]
  const %s, \"Tom\"
  struct %cat, t.Cat { name: %s }
  map %cats, { %s: %cat }
  const %cat.2, nil
  struct %box, t.Box { byName: %cats, items: %ns, pet: %cat.2 }
";

#[test]
fn writes_only_change_their_own_copy() {
    let text = run(&format!(
        "{BOX}  copy %box.2, %box
  const %n, 0
  set %box.items[%n], %n
  const %s, \"Tom\"
  set %box.byName[%s].name, %s
  const %s, \"Rex\"
  set %box.byName[%s], %cat
  set %box.pet, %cat
  array %as, [%box, %box.2]
  ret %as"
    ));
    assert_eq!(
        text.unwrap(),
        "[Box { items: [0, 1], byName: {Rex: Cat { name: Tom }, Tom: Cat { name: Tom }}, \
         pet: Cat { name: Tom } }, \
         Box { items: [1, 1], byName: {Tom: Cat { name: Tom }}, pet: nil }]"
    );
}

#[test]
fn a_value_can_be_written_into_itself() {
    let text = run("  const %n, 0
  array %as, [%n, %n]
  set %as[%n], %as
  set %as[%n], %as
  ret %as");
    assert_eq!(text.unwrap(), "[[[0, 0], 0], 0]");
}

#[test]
fn types_are_checked_while_running() {
    for (body, wanted) in [
        ("  const %a, 1\n  check %n, %a, Number\n  ret %n", Ok("1")),
        (
            "  const %a, \"x\"\n  check %n, %a, Number\n  ret %n",
            Err("expected Number, found a String"),
        ),
        (
            "  const %cat.2, nil\n  check %cat, %cat.2, t.Cat\n  ret %cat",
            Err("value is nil"),
        ),
        (
            "  const %n, 1\n  const %s, \"x\"\n  array %as, [%n, %s]\n  check %ns, %as, [Number]\n  ret %ns",
            Err("expected [Number], found an array"),
        ),
        (
            "  const %n, 1\n  array %as, [%n]\n  check %ns, %as, [Number]\n  ret %ns",
            Ok("[1]"),
        ),
        (
            "  const %n, 1\n  map %am, { %n: %n }\n  check %m, %am, map[String]Number\n  ret %m",
            Err("expected map[String]Number, found a map"),
        ),
        (
            "  const %s, \"x\"\n  struct %cat, t.Cat { name: %s }\n  copy %pet, %cat\n  \
             is %b, %pet, t.Cat\n  ret %b",
            Ok("true"),
        ),
        (
            "  const %s, \"x\"\n  struct %cat, t.Cat { name: %s }\n  copy %pet, %cat\n  \
             check %node, %pet, t.Node\n  ret %node",
            Err("expected t.Node, found Cat"),
        ),
        (
            "  const %cat.2, nil\n  get %s, %cat.2.name\n  ret %s",
            Err("value is nil"),
        ),
        (
            "  const %s, \"\"\n  const %cat.2, nil\n  set %cat.2.name, %s\n  ret %s",
            Err("value is nil"),
        ),
        (
            "  const %b, true\n  map %am, { %b: %b }\n  ret %am",
            Err("a map key must be a Number or a String, found a Boolean"),
        ),
        (
            "  const %n, 1\n  array %ns, [%n]\n  const %n, -1\n  get %n, %ns[%n]\n  ret %n",
            Err("index out of range: -1 of 1 item"),
        ),
        (
            "  const %n, 1\n  array %ns, [%n]\n  const %n, 1000000000000000000000\n  get %n, %ns[%n]\n  ret %n",
            Err("index out of range: 1000000000000000000000 of 1 item"),
        ),
        (
            "  const %n, 0.5\n  array %ns, [%n]\n  set %ns[%n], %n\n  ret %n",
            Err("index must be a whole number"),
        ),
        (
            "  map %m, {}\n  const %s, \"k\"\n  get %n, %m[%s]\n  ret %n",
            Err("key not found: \"k\""),
        ),
        (
            "  map %cats, {}\n  const %s, \"k\"\n  set %cats[%s].name, %s\n  ret %s",
            Err("key not found: \"k\""),
        ),
        // The last of two equal keys wins, and keys are sorted.
        (
            "  const %n, 1\n  const %s, \"a\"\n  const %a, 10\n  map %am, { %a: %n, %s: %n, %n: %n, %s: %s }\n  ret %am",
            Ok("{1: 1, 10: 1, a: a}"),
        ),
    ] {
        let got = run(body);
        let got = got.as_deref().map_err(String::as_str);
        assert_eq!(got, wanted, "{body}");
    }
}

#[test]
fn verifier_rejects_wrong_uses_of_data() {
    let first_line = program("").lines().count() - 1;
    for (body, wanted) in [
        ("  array %n, [%n]", "expected Number, found an array"),
        ("  const %n, nil", "expected Number, found nil"),
        ("  array %ns, [%s]", "expected Number, found String"),
        ("  map %m, { %n: %n }", "expected String, found Number"),
        ("  struct %cat, t.Cat {}", "needs each of its fields once"),
        ("  struct %cat, t.Cat { nam: %s }", "needs the field 'name'"),
        (
            "  struct %cat, t.Pet { name: %s }",
            "unknown struct 't.Pet'",
        ),
        (
            "  struct %node, t.Cat { name: %s }",
            "expected t.Node, found t.Cat",
        ),
        ("  copy %cat, %pet", "expected t.Cat, found t.Pet"),
        ("  copy %cat, %cat.2", "expected t.Cat, found t.Cat?"),
        ("  copy %ns, %as", "expected [Number], found [Any]"),
        ("  get %s, %cat.nam", "t.Cat has no field 'nam'"),
        ("  get %s, %pet.name", "the union t.Pet has no fields"),
        ("  get %s, %ns.len", "[Number] has no field 'len'"),
        ("  get %n, %n[%n]", "Number has no elements"),
        ("  get %a, %a[%n]", "Any has no elements"),
        ("  get %n, %ns[%s]", "expected Number, found String"),
        ("  get %n, %ns", "expected a field or an index after %ns"),
        ("  get %s, %cat..name", "expected a field name after '.'"),
        ("  set %cat.name, %n", "expected String, found Number"),
        ("  is %b, %cat, t.Node", "t.Cat is never t.Node"),
        ("  is %b, %cat, t.Dog", "unknown type 't.Dog'"),
        ("  check %s, %n, String", "Number is never String"),
        (
            "  native %n, array.size(%ns)",
            "unknown built-in 'array.size'",
        ),
        (
            "  native %n, array.len(%m)",
            "wrong arguments for 'array.len'",
        ),
        ("  native %ns, array.push(%ns, %s)", "wrong arguments"),
        (
            "  native %s, array.len(%ns)",
            "expected String, found Number",
        ),
        ("  native _, array.len(%ns)", "expected a register"),
        ("  brnil %ns, nowhere", "unknown label 'nowhere'"),
        ("  .reg %x.name: Number", "invalid register name %x.name"),
        ("  .reg %x: t.Dog", "unknown type 't.Dog'"),
        (
            "  .reg %x: map[Boolean]Number",
            "Boolean can't be a map key",
        ),
        ("  .reg %x: [Nothing]", "only valid as a return type"),
    ] {
        let source = program(&format!("{body}\n  ret %n"));
        let error = load(&source).expect_err(&source);
        assert!(error.message.contains(wanted), "{error}, wanted {wanted}");
        assert_eq!(error.line, first_line, "{error}");
    }

    let deep = format!("  .reg %x: {}Number{}", "[".repeat(9999), "]".repeat(9999));
    assert!(
        load(&program(&deep))
            .unwrap_err()
            .message
            .contains("too deeply")
    );

    for (types, wanted) in [
        (
            ".type struct t.A {}\n.type union t.A = t.A",
            "declared twice",
        ),
        (
            ".type struct t.A { x: Number, x: Number }",
            "declared twice",
        ),
        (
            ".type struct t.A { x: Number, hidden x: Number }",
            "declared twice",
        ),
        (
            ".type struct t.A { hidden x: Number, y: Number }",
            "a hidden field must come after the others",
        ),
        (".type struct t.A { x: t.B }", "unknown type 't.B'"),
        (".type union t.U = t.B", "unknown struct 't.B'"),
        (".type list t.U", "expected 'struct' or 'union'"),
    ] {
        let error = load(&format!(".il 1\n{types}\n")).unwrap_err();
        assert!(error.message.contains(wanted), "{error}, wanted {wanted}");
    }
}

/// Builds a list a million nodes long, then compares, prints and frees it.
#[test]
fn long_lists_need_no_stack() {
    let source = format!(
        "{TYPES}.func @build(%n: Number, %rest: t.Node?) -> t.Node?
  .reg %1: Number
  .reg %done: Boolean
  const %1, 0
  eq %done, %n, %1
  brtrue %done, end
  struct %rest, t.Node {{ value: %n, next: %rest }}
  const %1, 1
  sub %n, %n, %1
  tailcall @build(%n, %rest)
end:
  ret %rest
.end
.func @main() -> String
  .reg %n: Number
  .reg %a: t.Node?
  .reg %b: t.Node?
  .reg %same: Boolean
  .reg %text: String
  const %n, 1000000
  const %a, nil
  call %b, @build(%n, %a)
  call %a, @build(%n, %a)
  eq %same, %a, %b
  brfalse %same, end
  text %text, %a
  ret %text
end:
  trap \"different\"
.end
"
    );
    let program = load(&source).unwrap();
    let text = interpreter::run(&program, &mut Vec::new(), Limits::default());
    let text = text.unwrap().unwrap().to_string();
    assert!(text.starts_with("Node { value: 1, next: Node { value: 2, next: "));
    let end = format!("value: 1000000, next: nil{}", " }".repeat(1_000_000));
    assert!(text.ends_with(&end));
    #[cfg(debug_assertions)]
    assert_eq!(caja_rt::value::live_containers(), 0);
}

/// A program that owns an array only has to copy it if something else still
/// uses it: pushing 200,000 items one by one is quadratic otherwise.
#[test]
fn values_with_one_owner_change_in_place() {
    let source = format!(
        "{TYPES}.func @fill(%xs: [Number], %n: Number) -> [Number]
  .reg %own: [Number]
  .reg %zero: Number
  .reg %done: Boolean
  const %zero, 0
  eq %done, %n, %zero
  brtrue %done, end
  copy %own, %xs
  native %own, array.push(%own, %n)
  set %own[%zero], %n
  const %zero, 1
  sub %n, %n, %zero
  tailcall @fill(%own, %n)
end:
  ret %xs
.end
.func @main() -> Number
  .reg %xs: [Number]
  .reg %n: Number
  const %n, 200000
  array %xs, []
  call %xs, @fill(%xs, %n)
  native %n, array.len(%xs)
  ret %n
.end
"
    );
    let program = load(&source).unwrap();
    let start = std::time::Instant::now();
    let result = interpreter::run(&program, &mut Vec::new(), Limits::default());
    assert_eq!(result.unwrap().unwrap().to_string(), "200000");
    // Copying each time would move 640 GB.
    assert!(start.elapsed().as_secs() < 20);
}

/// What a value would be without any sharing.
#[derive(Clone, Debug)]
enum Model {
    Number(u32),
    Array(Vec<Model>),
    Map(BTreeMap<u32, Model>),
}

impl Model {
    fn value(&self) -> Value {
        match self {
            Model::Number(n) => Value::Number((*n as usize).into()),
            Model::Array(items) => Value::array(items.iter().map(Model::value).collect()),
            Model::Map(entries) => {
                let key = |k: &u32| Key::Number((*k as usize).into());
                Value::map(entries.iter().map(|(k, v)| (key(k), v.value())).collect())
            }
        }
    }
}

/// Random programs that copy, nest, read and write three levels of data must
/// give what plain deep copies would. This covers sharing, last reads and
/// in-place writes together.
#[test]
fn sharing_is_never_visible() {
    let mut state = 0x2545_F491_4F6C_DD1D_u64;
    let mut random = |limit: usize| {
        state ^= state << 13;
        state ^= state >> 7;
        state ^= state << 17;
        (state % limit as u64) as usize
    };
    const EACH: usize = 3;
    for _ in 0..3_000 {
        // %n: Number, %x: [Number], %y: [[Number]], %z: map[Number][[Number]]
        let mut numbers = vec![Model::Number(0); EACH];
        let mut rows = vec![Model::Array(vec![Model::Number(0); 2]); EACH];
        let mut grids = vec![Model::Array(vec![rows[0].clone(); 2]); EACH];
        let mut maps = vec![Model::Map(BTreeMap::from([(0, grids[0].clone())])); EACH];
        let mut body = String::new();
        for i in 0..EACH {
            for (name, ty) in [
                ("n", "Number"),
                ("x", "[Number]"),
                ("y", "[[Number]]"),
                ("z", "map[Number][[Number]]"),
            ] {
                writeln!(body, "  .reg %{name}{i}: {ty}").unwrap();
            }
        }
        body += "  .reg %i0: Number\n  .reg %i1: Number\n  .reg %all: [Any]\n";
        body += "  const %i0, 0\n  const %i1, 1\n";
        for i in 0..EACH {
            writeln!(body, "  const %n{i}, 0\n  array %x{i}, [%n{i}, %n{i}]").unwrap();
            writeln!(
                body,
                "  array %y{i}, [%x{i}, %x{i}]\n  map %z{i}, {{ %i0: %y{i} }}"
            )
            .unwrap();
        }
        fn items(model: &mut Model) -> &mut Vec<Model> {
            match model {
                Model::Array(items) => items,
                _ => unreachable!(),
            }
        }
        fn entries(model: &mut Model) -> &mut BTreeMap<u32, Model> {
            match model {
                Model::Map(entries) => entries,
                _ => unreachable!(),
            }
        }
        for step in 0..40 {
            let (d, a, b) = (random(EACH), random(EACH), random(EACH));
            let (i, j) = (random(2), random(2));
            let line = match random(14) {
                0 => {
                    numbers[d] = Model::Number(step);
                    format!("const %n{d}, {step}")
                }
                1 => {
                    rows[d] = rows[a].clone();
                    format!("copy %x{d}, %x{a}")
                }
                2 => {
                    grids[d] = grids[a].clone();
                    format!("copy %y{d}, %y{a}")
                }
                3 => {
                    maps[d] = maps[a].clone();
                    format!("copy %z{d}, %z{a}")
                }
                4 => {
                    rows[d] = Model::Array(vec![numbers[a].clone(), numbers[b].clone()]);
                    format!("array %x{d}, [%n{a}, %n{b}]")
                }
                5 => {
                    grids[d] = Model::Array(vec![rows[a].clone(), rows[b].clone()]);
                    format!("array %y{d}, [%x{a}, %x{b}]")
                }
                6 => {
                    items(&mut rows[d])[i] = numbers[a].clone();
                    format!("set %x{d}[%i{i}], %n{a}")
                }
                7 => {
                    items(&mut grids[d])[i] = rows[a].clone();
                    format!("set %y{d}[%i{i}], %x{a}")
                }
                8 => {
                    items(&mut items(&mut grids[d])[i])[j] = numbers[a].clone();
                    format!("set %y{d}[%i{i}][%i{j}], %n{a}")
                }
                9 => {
                    entries(&mut maps[d]).insert(i as u32, grids[a].clone());
                    format!("set %z{d}[%i{i}], %y{a}")
                }
                10 => {
                    let grid = entries(&mut maps[d]).get_mut(&0).unwrap();
                    items(&mut items(grid)[i])[j] = numbers[a].clone();
                    format!("set %z{d}[%i0][%i{i}][%i{j}], %n{a}")
                }
                11 => {
                    rows[d] = items(&mut grids[a])[i].clone();
                    format!("get %x{d}, %y{a}[%i{i}]")
                }
                12 => {
                    grids[d] = entries(&mut maps[a])[&0].clone();
                    format!("get %y{d}, %z{a}[%i0]")
                }
                _ => {
                    let mut pushed = rows[a].clone();
                    items(&mut pushed).push(numbers[b].clone());
                    rows[d] = pushed;
                    format!("native %x{d}, array.push(%x{a}, %n{b})")
                }
            };
            writeln!(body, "  {line}").unwrap();
        }
        // Only some of them, so that the others have earlier last reads.
        let mut names = Vec::new();
        let mut wanted = Vec::new();
        for _ in 0..4 {
            let i = random(EACH);
            let (name, model) = match random(3) {
                0 => ("x", &rows[i]),
                1 => ("y", &grids[i]),
                _ => ("z", &maps[i]),
            };
            names.push(format!("%{name}{i}"));
            wanted.push(model.value());
        }
        writeln!(body, "  array %all, [{}]\n  ret %all", names.join(", ")).unwrap();
        let source = format!(".il 1\n.entry @main\n.func @main() -> Any\n{body}.end\n");
        let program = load(&source).unwrap_or_else(|e| panic!("{e}\n{source}"));
        let got = interpreter::run(&program, &mut Vec::new(), Limits::default());
        let got = got.unwrap().unwrap();
        let wanted = Value::array(wanted);
        assert!(got == wanted, "got {got}\nwanted {wanted}\n{source}");
        assert_eq!(got.to_string(), wanted.to_string());
    }
    #[cfg(debug_assertions)]
    assert_eq!(caja_rt::value::live_containers(), 0);
}

#[test]
fn hidden_fields_are_not_shown() {
    let of = |types: &str, body: &str, result: &str| {
        let source = format!(
            ".il 1\n.entry @main\n{types}\n.func @main() -> {result}\n  .reg %n: Number\n  .reg %m: Number\n  .reg %a: t.A\n  .reg %b: t.A\n  .reg %s: String\n  .reg %same: Boolean\n  const %n, 1\n  const %m, 2\n  struct %a, t.A {{ x: %n, y: %n }}\n  struct %b, t.A {{ x: %n, y: %m }}\n{body}\n.end\n"
        );
        let program = load(&source).unwrap_or_else(|e| panic!("{e}\n{source}"));
        let result = interpreter::run(&program, &mut Vec::new(), Limits::default());
        result.unwrap().unwrap().to_string()
    };
    let hidden = ".type struct t.A { x: Number, hidden y: Number }";
    assert_eq!(
        of(hidden, "  text %s, %b\n  ret %s", "String"),
        "A { x: 1 }"
    );
    assert_eq!(
        of(hidden, "  native %s, http.toJSON(%b)\n  ret %s", "String"),
        r#"{"x":1}"#
    );
    // They can be read, and tell two values apart.
    assert_eq!(of(hidden, "  get %n, %b.y\n  ret %n", "Number"), "2");
    assert_eq!(
        of(hidden, "  eq %same, %a, %b\n  ret %same", "Boolean"),
        "false"
    );
    // Without a second word, it's only a name.
    let named = ".type struct t.A { x: Number, y: Number }\n.type struct t.B { hidden: Number }";
    assert_eq!(
        of(named, "  text %s, %b\n  ret %s", "String"),
        "A { x: 1, y: 2 }"
    );
}
