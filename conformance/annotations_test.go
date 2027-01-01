package conformance

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"caja-cli/internal/file"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/script"
)

var (
	declaration = regexp.MustCompile(`^(private )?(type|const|define|union|enum) |^(private )?let \w+(: .+)? = fn\b`)
	structStart = regexp.MustCompile(`^(private )?type .*struct \{`)
	importLine  = regexp.MustCompile(`^import `)
)

// annotate puts an annotation on everything in a program that can have one.
func annotate(source string) string {
	const annotation = `@noteOfThisTest("note") `
	lines := strings.Split(source, "\n")
	start, isInStruct := 0, false
	for i, line := range lines {
		switch {
		case importLine.MatchString(line):
			start = i + 1
		case isInStruct && strings.HasPrefix(line, "}"):
			isInStruct = false
		case isInStruct && len(line) > 1 && line[0] == '\t' && line[1] != '#' && line[1] != '@':
			lines[i] = "\t" + annotation + line[1:]
		}
		if structStart.MatchString(line) {
			open := structStart.FindString(line)
			fields := strings.TrimSpace(line[len(open):])
			isInStruct = fields == ""
			if !isInStruct && !strings.HasPrefix(fields, "}") {
				lines[i] = open + " " + annotation + fields
			}
		}
		if declaration.MatchString(line) {
			lines[i] = annotation + lines[i]
		}
	}
	const declared = "type NoteOfThisTest struct { text String }\n" +
		"const noteOfThisTest = fn(text: String) -> NoteOfThisTest { return NoteOfThisTest { text: text } }"
	return strings.Join(append(append(append([]string{}, lines[:start]...), declared), lines[start:]...), "\n")
}

// TestAnnotationsChangeNothing runs the programs again with annotations on
// everything.
func TestAnnotationsChangeNothing(t *testing.T) {
	annotated := 0
	for _, base := range programs(t) {
		want, _ := readExpectation(t, base)
		source, err := os.ReadFile(base + file.EXTENSION)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(source), "\n@") {
			continue
		}
		changed := annotate(string(source))
		annotated += strings.Count(changed, "@noteOfThisTest(")
		t.Run(base, func(t *testing.T) {
			t.Parallel()
			root, folder := t.TempDir(), filepath.Dir(base)
			for _, needed := range []string{folder, filepath.Join("modules", helperDir)} {
				if _, err := os.Stat(filepath.Join(root, needed)); err == nil {
					continue
				}
				if err := os.CopyFS(filepath.Join(root, needed), os.DirFS(needed)); err != nil {
					t.Fatal(err)
				}
			}
			stdout, stderr, err := runSource(t, filepath.Join(root, folder), changed)
			// The identity of a type has the name of its file.
			stdout = regexp.MustCompile(`\bmain\.([A-Z])`).ReplaceAllString(stdout, filepath.Base(base)+".$1")
			if stdout != want.stdout {
				t.Errorf("got\n%s\nwant\n%s\n%s", stdout, want.stdout, stderr)
			}
			if hasFailed := err != nil; hasFailed != (len(want.trap) > 0) {
				t.Errorf("failed: %v\n%s", hasFailed, stderr)
			}
		})
	}
	if annotated < 400 {
		t.Errorf("only %d annotations were added", annotated)
	}
}

// TestRefusedAnnotations checks what an annotation can't be, and where it
// can't be.
func TestRefusedAnnotations(t *testing.T) {
	const start = "import \"reflection\"\nimport \"math\"\nimport \"./shop\"\ntype D struct { text String }\nconst d = fn(text: String) -> D { return D { text: text } }\ntype A struct { x Number }\n"
	const misplaced = "syntax error: an annotation must be above a type, a field of a struct, a function or a constant"
	const fixed = "semantic error: the arguments of an annotation must be fixed: text, numbers, booleans, dates, values of an enum, or arrays of these"
	for name, test := range map[string]struct{ source, want string }{
		"no parentheses":            {"@d\ntype B struct { x Number }", "[Line 7, Column 1] syntax error: an annotation needs parentheses, as in @d()"},
		"no parentheses in a field": {"type B struct {\n\t@shop.d\n\tx Number\n}", "[Line 8, Column 2] syntax error: an annotation needs parentheses, as in @shop.d()"},
		"no name":                   {"@(\"a\")\ntype B struct { x Number }", "[Line 7, Column 2] syntax error: expected the name of a function after '@'"},
		"above a call":              {"@d(\"a\")\nd(\"b\")", "[Line 7, Column 1] " + misplaced},
		"above an import":           {"@d(\"a\")\nimport \"log\"", "[Line 7, Column 1] " + misplaced},
		"above nothing":             {"@d(\"a\")", "[Line 7, Column 1] " + misplaced},
		"at the end of a struct":    {"type B struct {\n\tx Number\n\t@d(\"a\")\n}", "[Line 9, Column 2] " + misplaced},
		"on a parameter":            {"const f = fn(@d(\"a\") x: Number) { }", "[Line 7, Column 14] " + misplaced},
		"on a member of an enum":    {"enum E { @d(\"a\") X = \"x\" }", "[Line 7, Column 10] " + misplaced},
		"as a value":                {"const x = @d(\"a\")", "[Line 7, Column 11] " + misplaced},
		"on a variable":             {"@d(\"a\")\nlet x = 5", "[Line 7, Column 1] semantic error: a variable can't have annotations, because its value can change. Suggestion: declare 'x' with 'const'"},
		"inside a function":         {"const f = fn() {\n\t@d(\"a\")\n\tconst x = 5\n}", "[Line 8, Column 2] semantic error: annotations are only allowed at the top level of a module"},
		"an unknown name":           {"@nope(\"a\")\ntype B struct { x Number }", "[Line 7, Column 2] semantic error: undeclared variable 'nope'"},
		"declared later":            {"@e()\ntype B struct { x Number }\nconst e = fn() -> D { return d(\"\") }", "[Line 7, Column 2] semantic error: undeclared variable 'e'"},
		"an unknown name in shop":   {"@shop.nope(\"a\")\ntype B struct { x Number }", "'nope'"},
		"private in its module":     {"@shop.secret(\"a\")\ntype B struct { x Number }", "'secret'"},
		"another type of argument":  {"@d(5)\ntype B struct { x Number }", "type error: argument 1 expected String, got Number"},
		"no argument":               {"@d()\ntype B struct { x Number }", "arity error: expected 1 arguments, got 0"},
		"a calculation":             {"@d(\"a\" + \"b\")\ntype B struct { x Number }", "[Line 7, Column 4] " + fixed},
		"a constant":                {"const a = \"a\"\n@d(a)\ntype B struct { x Number }", "[Line 8, Column 4] " + fixed},
		"a value in a text":         {"@d(\"a ${1}\")\ntype B struct { x Number }", "[Line 7, Column 4] " + fixed},
		"a call in an array":        {"const e = fn(l: [D]) -> D { return l[0] }\n@e([d(\"a\")])\ntype B struct { x Number }", fixed},
		"the same type twice":       {"@d(\"a\")\n@d(\"b\")\ntype B struct { x Number }", "[Line 8, Column 1] semantic error: there is already an annotation of type D here, and each type can only be there once"},
		"a text":                    {"const e = fn() -> String { return \"\" }\n@e()\ntype B struct { x Number }", "[Line 8, Column 2] semantic error: 'e' can't be an annotation, because it returns String. An annotation must return a struct, whose type is used to find it"},
		"nothing":                   {"const e = fn() { }\n@e()\ntype B struct { x Number }", "'e' can't be an annotation, because it returns nothing"},
		"perhaps nil":               {"const e = fn() -> D? { return nil }\n@e()\ntype B struct { x Number }", "'e' can't be an annotation, because it returns D?"},
		"a type with parameters":    {"type G<T> struct { v T }\nconst e = fn() -> G<Number> { return G::<Number> { v: 1 } }\n@e()\ntype B struct { x Number }", "'e' can't be an annotation, because G<Number> has type parameters"},
		"a copy of a function":      {"const e = d\n@e(\"a\")\ntype B struct { x Number }", "'e' can't be an annotation, because it isn't a function that is declared with its name"},
		"a built-in function":       {"@math.abs(1)\ntype B struct { x Number }", "'math.abs' can't be an annotation, because it isn't a function that is declared with its name"},
		"finding no type":           {"const x = reflection.annotation(::A)", "type error: 'annotation' needs the type of the annotation. Suggestion: write it as in reflection.annotation::<Description>(shape)"},
		"finding an unknown type":   {"const x = reflection.annotation::<Nope>(::A)", "type error: cannot resolve type name for Nope"},
		"finding a text":            {"const x = reflection.annotation::<String>(::A)", "type error: an annotation is always a struct without type parameters, so there is none of type String"},
		"finding a parameter":       {"const f = fn<T>(s: reflection.Shape<T>) -> T? { return reflection.annotation::<T>(s) }", "type error: 'T' is a type parameter, so the type of the annotation isn't known here"},
		"of a number":               {"const x = reflection.annotation::<D>(5)", "type error: 'annotation' expects a shape, a field of one or a constant, got Number"},
		"of nothing":                {"const x = reflection.annotation::<D>()", "arity error: expected 1 arguments for 'annotation', got 0"},
		"of something nil":          {"const f = fn(s: reflection.Field?) -> D? { return reflection.annotation::<D>(s) }", "type error: 'annotation' requires a value that can't be nil"},
		"without a check for nil":   {"const x = reflection.annotation::<D>(::A).text", "property access on nullable type requires safe navigation operator '?.'"},
		"constants without a type":  {"const x = reflection.constants()", "type error: 'constants' needs the type of the constants. Suggestion: write it as in reflection.constants::<Route>()"},
		"constants of no type":      {"const x = reflection.constants::<Nope>()", "type error: cannot resolve type name for Nope"},
		"constants with an input":   {"const x = reflection.constants::<A>(1)", "arity error: expected 0 arguments for 'constants', got 1"},
		"constants of a parameter":  {"const f = fn<T>(x: T) -> Nothing { let y = reflection.constants::<T>() }", "type error: 'T' is a type parameter, so the type of the constants isn't known here"},
		"constants with numbers":    {"const x = reflection.constants::<Number>()", "type error: 'constants' only finds structs without type parameters, and not Number"},
		"the hidden field":          {"const x = (::A).annotations", "property 'annotations' not found on struct 'Shape'"},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"main.caja": start + test.source + "\n", "shop.caja": "type D struct { text String }\nconst d = fn(text: String) -> D { return D { text: text } }\nprivate const secret = d\n"}
			if got := refusal(t, files); !strings.Contains(got, test.want) {
				t.Errorf("got\n%s\nwant\n%s", got, test.want)
			}
		})
	}
}

// TestAnnotationsArePure checks that an annotation can only calculate, also if
// nothing reads it.
func TestAnnotationsArePure(t *testing.T) {
	const start = "import \"log\"\nimport \"time\"\nimport \"math\"\nimport \"./clock\"\ntype D struct { text String }\n"
	const clock = "import \"time\"\ntype At struct { when time.Instant }\nconst at = fn() -> At {\n\treturn At { when: time.now() }\n}\n"
	for name, test := range map[string]struct{ source, want string }{
		"logging":            {"const d = fn() -> D {\n\tlog.info(\"a\", 1)\n\treturn D { text: \"\" }\n}\n@d()\ntype A struct { x Number }", "the annotations of 'A' must only calculate, but they need 'log' at main.caja:7 (main.caja:10)"},
		"above a constant":   {"const d = fn() -> D { return D { text: \"${math.rand()}\" } }\n@d()\nconst x = 5", "the annotations of 'x' must only calculate, but they need 'rand' at main.caja:6 (main.caja:7)"},
		"on a field":         {"const d = fn() -> D { return D { text: \"${math.rand()}\" } }\ntype A struct {\n\t@d()\n\tx Number\n}", "the annotations of 'A.x' must only calculate, but they need 'rand' at main.caja:6 (main.caja:8)"},
		"in another module":  {"@clock.at()\ntype A struct { x Number }", "the annotations of 'A' must only calculate, but they need 'time' at clock.caja:4 (main.caja:6)"},
		"in a default value": {"const d = fn(n: Number = math.rand()) -> D { return D { text: \"${n}\" } }\n@d()\ntype A struct { x Number }", "but they need 'rand' at main.caja:6 (main.caja:7)"},
		"through a call":     {"const n = fn() -> Number {\n\treturn math.rand()\n}\nconst d = fn() -> D { return D { text: \"${n()}\" } }\n@d()\ntype A struct { x Number }", "but they need 'rand' at main.caja:7 (main.caja:10)"},
		"through a constant": {"type H struct { n fn() -> Number }\nconst h = H { n: fn() -> Number { return math.rand() } }\nconst d = fn() -> D { return D { text: \"${h.n()}\" } }\n@d()\ntype A struct { x Number }", "but they need 'rand' at main.caja:7 (main.caja:9)"},
		// The program itself may do anything.
		"nothing else": {"const h = { \"a\": 1 }\nconst d = fn() -> D { return D { text: \"${h}\" } }\nconst say = fn() { log.info(\"now\", time.now()) }\n@d()\ntype A struct { x Number }\nsay()", ""},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			if err := os.WriteFile(filepath.Join(folder, "clock.caja"), []byte(clock), 0644); err != nil {
				t.Fatal(err)
			}
			program, _, analyzed, err := script.ParseWithDir(start+test.source, folder, filepath.Join(folder, "main.caja"))
			if err != nil {
				t.Fatal(err)
			}
			_, err = il.Generate(program, analyzed)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if !strings.Contains(got, test.want) || test.want == "" && got != "" {
				t.Errorf("got\n%s\nwant\n%s", got, test.want)
			}
		})
	}
}

// TestAnnotationsRunWhenRead checks that a failing annotation only matters to
// a program that reads it.
func TestAnnotationsRunWhenRead(t *testing.T) {
	const source = "import \"log\"\nimport \"reflection\"\ntype N struct { n Number }\nconst n = fn(n: Number) -> N { return N { n: 1 / n } }\n@n(0)\ntype A struct { x Number }\nlog.info(\"name\", (::A).name)\n"
	expectOutput(t, source, "[INFO] name A\n")
	expectFailure(t, source+"log.info(\"found\", reflection.annotation::<N>(::A))\n", "division by zero\n    at main.n (main.caja:4)\n    at main.A.annotations (main.caja:5)\n    at main (main.caja:8)")
}
