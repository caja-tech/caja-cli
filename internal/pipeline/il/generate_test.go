package il_test

import (
	"errors"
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
		"let a = 1\nlet b = [a]\n":                                                                     "values of type [Number] (pricing.caja:2)",
		"let f = memo fn(x: Number) -> Number { return x }\n":                                          "memo functions (pricing.caja:1)",
		"import \"math\"\nlet a = math.abs(1)\n":                                                       "math.abs (pricing.caja:2)",
		"let a = 1\nif (a == 1) {\n\treturn 5\n}\nlet b = 2\n":                                         "a value on only some paths (pricing.caja:3)",
		"let a = 1\nif (a == 1) {\n\treturn 5\n}\nreturn \"x\"\n":                                      "values of different types (pricing.caja:5)",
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
