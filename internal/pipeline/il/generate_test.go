package il_test

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/script"
)

func generate(t *testing.T, source string) (string, error) {
	t.Helper()
	program, _, analyzed, err := script.ParseWithDir(source, t.TempDir(), "/x/pricing.caja")
	if err != nil {
		t.Fatalf("analysis failed: %v", err)
	}
	module, err := il.Generate(program, analyzed)
	if err != nil {
		return "", err
	}
	return module.String(), nil
}

// TestGenerate pins the text form of a small program. What programs do is
// covered by the conformance suite.
func TestGenerate(t *testing.T) {
	got, err := generate(t, `import "log"
const limit = 100
let discount = fn(total: Number) -> Number {
	if (total > limit and total != 7) {
		return total * 0.90
	}
	return total
}
log.info("total: ${discount(-5)}", true)
`)
	if err != nil {
		t.Fatal(err)
	}
	want := `.il 1
.file 0 "pricing.caja"
.needs log
.entry @main

.global @pricing.limit: Number

.func @main() -> Nothing
  .reg %limit: Number
  .reg %1: String
  .reg %2: Number
  .reg %3: Number
  .reg %4: String
  .reg %5: String
  .reg %6: Boolean
  .loc 0 2
  const %limit, 100
  gstore @pricing.limit, %limit
  .loc 0 9
  const %1, "total: "
  const %2, -5
  call %3, @pricing.discount(%2)
  text %4, %3
  concat %5, %1, %4
  const %6, true
  sys _, log.info(%5, %6)
  ret
.end

.func @pricing.discount(%total: Number) -> Number
  .reg %1: Boolean
  .reg %2: Number
  .reg %3: Number
  .reg %4: Number
  .reg %5: Number
  .loc 0 4
  gload %2, @pricing.limit
  gt %1, %total, %2
  brfalse %1, and1
  const %3, 7
  ne %1, %total, %3
and1:
  brfalse %1, end2
  .loc 0 5
  const %4, 0.90
  mul %5, %total, %4
  ret %5
end2:
  .loc 0 7
  ret %total
.end
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// TestGenerateData pins how data, nil and constraints are written.
func TestGenerateData(t *testing.T) {
	got, err := generate(t, `import "array"
type Item struct {
	price Number
	next Item?
}
type Note struct {
	text String
}
union Entry = Item | Note
enum Size {
	Small = "small",
}
define Cheap constraints Item with: fn(i: Item) -> Boolean { return i.price < 5 }
let item = Item { price: 1, next: nil }
let cheap: Cheap? = item
item.next?.price = 2
let entries: [Entry] = [item]
let note = entries[0] is Note
let sizes = {"a": Size.Small}
let all = array.push(move entries, item)
`)
	if err != nil {
		t.Fatal(err)
	}
	want := `.il 1
.file 0 "pricing.caja"
.entry @main

.type struct pricing.Item { price: Number, next: pricing.Item? }
.type struct pricing.Note { text: String }
.type union pricing.Entry = pricing.Item | pricing.Note

.func @main() -> Nothing
  .reg %item: pricing.Item
  .reg %1: Number
  .reg %2: pricing.Item?
  .reg %cheap: pricing.Item?
  .reg %3: Boolean
  .reg %4: pricing.Item?
  .reg %5: Number
  .reg %entries: [pricing.Entry]
  .reg %note: pricing.Note?
  .reg %6: Number
  .reg %7: pricing.Entry
  .reg %8: Boolean
  .reg %sizes: map[String]String
  .reg %9: String
  .reg %10: String
  .reg %all: [pricing.Entry]
  .loc 0 14
  const %1, 1
  const %2, nil
  struct %item, pricing.Item { price: %1, next: %2 }
  .loc 0 15
  call %3, @pricing.Cheap(%item)
  brfalse %3, rejected1
  copy %cheap, %item
  jmp end2
rejected1:
  const %cheap, nil
end2:
  .loc 0 16
  get %4, %item.next
  brnil %4, end3
  const %5, 2
  set %item.next.price, %5
end3:
  .loc 0 17
  array %entries, [%item]
  .loc 0 18
  const %6, 0
  get %7, %entries[%6]
  is %8, %7, pricing.Note
  brfalse %8, nil6
  check %note, %7, pricing.Note
  jmp end7
nil6:
  const %note, nil
end7:
  .loc 0 19
  const %9, "a"
  const %10, "small" ; Size.Small
  map %sizes, { %9: %10 }
  .loc 0 20
  native %all, array.push(%entries, %item)
  ret
.end

.func @pricing.Cheap(%i: pricing.Item) -> Boolean
  .reg %1: Number
  .reg %2: Number
  .reg %3: Boolean
  .loc 0 13
  get %1, %i.price
  const %2, 5
  lt %3, %1, %2
  ret %3
.end
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// The parser keeps fields and pairs in Go maps, so a generator that ignored
// the source order would fail this only now and then.
func TestLiteralsAreEvaluatedInSourceOrder(t *testing.T) {
	const source = `type T struct {
	a Number
	b Number
	c Number
	d Number
}
let t = T { d: 1, b: 2,
	a: 3, c: 4 }
let m = {5: 6, 3: 4,
	8: 7, 1: 2}
`
	const want = "const 1, const 2, const 3, const 4, struct d b a c, " +
		"const 5, const 6, const 3, const 4, const 8, const 7, const 1, const 2, "
	constant := regexp.MustCompile(`const %\d+, (\d)|struct %.*\{ (\w): .* (\w): .* (\w): .* (\w): `)
	for range 20 {
		text, err := generate(t, source)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, match := range constant.FindAllStringSubmatch(text, -1) {
			if match[1] != "" {
				got += "const " + match[1] + ", "
			} else {
				got += "struct " + strings.Join(match[2:], " ") + ", "
			}
		}
		if got != want {
			t.Fatalf("got  %s\nwant %s", got, want)
		}
	}
}

func TestTypesAreWrittenAsTheyAreRead(t *testing.T) {
	numbers := il.Map{Key: il.String, Value: il.OrNil(il.Number)}
	for want, typ := range map[string]il.Type{
		"[[Number]?]":           il.Array{Item: il.OrNil(il.Array{Item: il.Number})},
		"map[String]Number?":    numbers,
		"(map[String]Number?)?": il.OrNil(il.OrNil(numbers)),
		"Any":                   il.OrNil(il.Any),
	} {
		if typ.String() != want {
			t.Errorf("got %s, want %s", typ, want)
		}
	}
}

func TestGenerateKeepsEveryDigit(t *testing.T) {
	got, err := generate(t, "return 1234567890.123456789012345678901234\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "const %1, 1234567890.123456789012345678901234\n") {
		t.Errorf("the literal changed:\n%s", got)
	}

	_, err = generate(t, "let a = 1\nreturn a + 0.12345678901234567890123456789012345\n")
	var problem *il.SourceError
	if !errors.As(err, &problem) || problem.Line != 2 {
		t.Errorf("a 35-digit literal: got %v, want an error on line 2", err)
	}
}

func TestGenerateRejectsWhatItCannotCompile(t *testing.T) {
	for source, want := range map[string]string{
		"import \"date\"\nlet a = date.year\n":                 "year as a value (pricing.caja:2)",
		"let xs = [Nothing {}]\n":                              "using the result of a function that returns nothing (pricing.caja:1)",
		"let f = fn() -> Nothing { return }\nlet xs = [f()]\n": "using the result of a function that returns nothing (pricing.caja:2)",
	} {
		_, err := generate(t, source)
		var unsupported *il.UnsupportedError
		if !errors.As(err, &unsupported) || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", source, err, want)
		}
	}
	for source, want := range map[string]string{
		"import \"string\"\nlet a = string.format(\"%x\", 1)\n":                                                                                   "invalid format '%x': it needs exactly one of %s, %v, %d, %f and %t (pricing.caja:2)",
		"import \"http\"\nlet j = http.parseJSON(\"{}\")\nlet a = j[\"x\"] + j[\"y\"]\n":                                                          "can't add these values: whether they are numbers or text isn't known here (pricing.caja:3)",
		"import \"map\"\ntype K struct {\n\tkey fn() -> String\n}\nlet k = K { key: fn() -> String { return \"\" } }\nlet a = map.keys({k: 1})\n": "map.keys can't return the keys of this map: it only keeps the text that each pricing.K gives as its key (pricing.caja:6)",
	} {
		_, err := generate(t, source)
		var problem *il.SourceError
		if !errors.As(err, &problem) || err.Error() != want {
			t.Errorf("%q: got %v, want %q", source, err, want)
		}
	}
}

// functions returns the text of a program's functions, without the entry and
// without source locations.
func functions(t *testing.T, source string) string {
	t.Helper()
	text, err := generate(t, source)
	if err != nil {
		t.Fatal(err)
	}
	text = regexp.MustCompile(`(?m)^  \.(loc|reg) .*\n`).ReplaceAllString(text, "")
	_, text, _ = strings.Cut(text, ".func @main")
	_, text, _ = strings.Cut(text, ".end\n\n")
	return text
}

func TestClosuresOnlyCaptureWhatTheyNeed(t *testing.T) {
	got := functions(t, `const rate = 2
let twice = fn(n: Number) -> Number { return n * rate }
let run = fn(k: Number) -> Number {
	let plain = fn(n: Number) -> Number { return twice(n) }
	let count = fn(n: Number) -> Number {
		let again = fn() -> Number { return count(plain(n)) }
		if (n > k) { return k }
		return count(n + 1)
	}
	return count(1)
}
`)
	want := `.func @pricing.twice(%n: Number) -> Number
  gload %1, @pricing.rate
  mul %2, %n, %1
  ret %2
.end

.func @pricing.run(%k: Number) -> Number
  closure %count, @pricing.run.count [self, %k]
  const %1, 1
  callv %2, %count(%1)
  ret %2
.end

.func @pricing.run.plain(%n: Number) -> Number
  call %1, @pricing.twice(%n)
  ret %1
.end

.func @pricing.run.count [%count: fn(Number) -> Number, %k: Number] (%n: Number) -> Number
  closure %again, @pricing.run.count.again [%count, %n]
  gt %1, %n, %k
  brfalse %1, end1
  ret %k
end1:
  const %2, 1
  add %3, %n, %2
  tailcall @pricing.run.count(%3)
.end

.func @pricing.run.count.again [%count: fn(Number) -> Number, %n: Number] () -> Number
  call %1, @pricing.run.plain(%n)
  callv %2, %count(%1)
  ret %2
.end
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// A function that goes into something generic is wrapped, because it can't
// take any value; one whose type already fits isn't.
func TestFunctionsAreAdaptedToGenericOnes(t *testing.T) {
	got := functions(t, `let apply = fn<T, U>(x: T, f: fn(T) -> U) -> U { return f(x) }
let next = fn(n: Number) -> Number { return n + 1 }
let same = fn<T>(n: T) -> T { return n }
let a = apply(1, next)
let b = apply(1, same)
`)
	const adapted = `.func @pricing.adapted [%f: fn(Number) -> Number] (%a1: Any) -> Any
  check %1, %a1, Number
  callv %2, %f(%1)
  ret %2
.end
`
	if !strings.Contains(got, adapted) || strings.Count(got, "@pricing.adapted") != 1 {
		t.Errorf("got\n%s\nwant once\n%s", got, adapted)
	}
}

func TestReactiveCalls(t *testing.T) {
	got, err := generate(t, `let sum = fn(a: Number, b: Number) -> Number { return a + b }
let extra = 1
let active x = 1
let active y = sum(react x, react x)
let active z = sum(react y, extra)
x = 2
`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"react %y, %2 [%x, %x]\n",
		"react %z, %3 [%y]\n",
		"aset %x, ",
		".func @pricing.z(%y: Number) -> Number\n",
		"gload %1, @pricing.extra\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing:\n%s", want, got)
		}
	}
}

func TestModulesAreLinked(t *testing.T) {
	folder := t.TempDir()
	write := func(name, text string) {
		path := filepath.Join(folder, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(source string) (string, error) {
		program, _, analyzed, err := script.ParseWithDir(source, folder, filepath.Join(folder, "tool.caja"))
		if err != nil {
			t.Fatal(err)
		}
		module, err := il.Generate(program, analyzed)
		if err != nil {
			return "", err
		}
		return module.String(), nil
	}
	write("lib/tool.caja", "type T struct {\n\tn Number\n}\nlet f = fn() -> T { return T { n: 1 } }\n")

	got, err := link("import \"./lib/tool\" as other\ntype T struct {\n\tn Number\n}\nlet f = fn() -> Number { return other.f().n }\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		".file 0 \"tool.caja\"\n.file 1 \"lib/tool.caja\"\n",
		".type struct tool.T {", ".type struct tool.2.T {",
		".func @tool.f() -> Number\n", ".func @tool.2.f() -> tool.2.T\n  .reg %1: Number\n  .reg %2: tool.2.T\n  .loc 1 4\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing:\n%s", want, got)
		}
	}

	// Two files that are imported by the same text are still two.
	write("a/main.caja", "import \"./helper\" as h\nlet n = h.n\n")
	write("b/main.caja", "import \"./helper\" as h\nlet n = h.n\n")
	write("a/helper.caja", "let n = 1\n")
	write("b/helper.caja", "let n = 2\n")
	got, err = link("import \"./a/main\" as a\nimport \"./b/main\" as b\nlet sum = a.n + b.n\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\"a/helper.caja\"\n", "\"b/helper.caja\"\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing:\n%s", want, got)
		}
	}
}

func TestTextEscapes(t *testing.T) {
	if got, want := il.Text("a\"b\\\n\t\x00é😀"), il.Operand(`"a\"b\\\n\t\u{0}é😀"`); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// TestDerivedVariablesShareWhatChanges has the only functions that see later
// changes of a variable: the ones that the compiler makes itself.
func TestDerivedVariablesShareWhatChanges(t *testing.T) {
	got := functions(t, `let sum = fn(a: Number, b: Number) -> Number { return a + b }
let run = fn(n: Number) -> Number {
	let active x = n
	let more = n
	let active y = sum(react x, more)
	more = 10
	return y + 0
}
`)
	for _, want := range []string{"  cell %more, %n\n", "  cellset %more, ", "%more: Cell<Number>]"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in\n%s", want, got)
		}
	}
}
