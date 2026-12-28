package il_test

import (
	"errors"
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
		"let f = memo fn(x: Number) -> Number { return x }\n":                                          "memo functions (pricing.caja:1)",
		"import \"math\"\nlet a = math.abs(1)\n":                                                       "math.abs (pricing.caja:2)",
		"type Box<T> struct {\n\titem T\n}\n":                                                          "generic structs (pricing.caja:1)",
		"type Dog struct {\n\tbark fn() -> String\n}\n":                                                "functions as values (pricing.caja:2)",
		"let f = fn(x: Number) -> Number { return x }\nf = fn(x: Number) -> Number { return x + 1 }\n": "the function variable 'f', which is reassigned (pricing.caja:1)",
	} {
		_, err := generate(t, source)
		var unsupported *il.UnsupportedError
		if !errors.As(err, &unsupported) || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", source, err, want)
		}
	}
}

func TestTextEscapes(t *testing.T) {
	if got, want := il.Text("a\"b\\\n\t\x00é😀"), il.Operand(`"a\"b\\\n\t\u{0}é😀"`); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
