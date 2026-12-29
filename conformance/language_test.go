package conformance

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime/runtimetest"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/script"
)

// The tests here and in fixes_test.go are written in Go because they check
// something that a program with one expected output can't, or many small cases.

// run runs a program in its folder. The error is about analyzing it, about
// generating IL, or the exit of the runtime.
func run(t *testing.T, path string) (stdout, stderr string, err error) {
	t.Helper()
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	folder, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	program, _, analyzed, err := script.ParseWithDir(string(source), folder, path)
	if err != nil {
		t.Fatalf("analysis failed: %v", err)
	}
	module, err := il.Generate(program, analyzed)
	if err != nil {
		return "", "", err
	}
	ilFile := filepath.Join(t.TempDir(), "main"+file.IL_EXTENSION)
	if err := os.WriteFile(ilFile, []byte(module.String()), 0644); err != nil {
		t.Fatal(err)
	}
	var out, failure strings.Builder
	command := exec.Command(runtimetest.Build(t), ilFile)
	command.Dir, command.Stdout, command.Stderr = folder, &out, &failure
	err = command.Run()
	return out.String(), failure.String(), err
}

// runSource runs a program that is in no file yet.
func runSource(t *testing.T, folder, source string) (stdout, stderr string, err error) {
	t.Helper()
	path := filepath.Join(folder, file.MAIN_FILE)
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	return run(t, path)
}

// resultLabel is what resultOf prints before the result.
const resultLabel = "[INFO] result "

// resultOf returns what a program prints, and then the value of its last line.
func resultOf(t *testing.T, folder, source string) string {
	t.Helper()
	source = strings.TrimRight(source, "\n")
	start := strings.LastIndex(source, "\n") + 1
	if last := source[start:]; !strings.HasPrefix(last, "log.") && !strings.HasPrefix(last, "}") {
		source = "import \"log\" as resultLog\n" + source[:start] +
			"resultLog.info(\"result\", " + strings.TrimPrefix(last, "return ") + ")\n"
	}
	stdout, stderr, err := runSource(t, folder, source)
	if err != nil {
		t.Fatalf("it failed: %v\n%s\nsource:\n%s", err, stderr, source)
	}
	return strings.Replace(stdout, resultLabel, "", 1)
}

func samplePath(name string) string { return filepath.Join(samplesDir, name, name+file.EXTENSION) }

func runSample(t *testing.T, name string) string {
	t.Helper()
	stdout, stderr, err := run(t, samplePath(name))
	if err != nil {
		t.Fatalf("it failed: %v\n%s", err, stderr)
	}
	return stdout
}

// TestSamplesCompile only runs the samples that need no server. Other tests
// check what some of them print.
func TestSamplesCompile(t *testing.T) {
	folders, err := os.ReadDir(samplesDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range folders {
		t.Run(folder.Name(), func(t *testing.T) {
			t.Parallel()
			if strings.HasPrefix(folder.Name(), "http") {
				if _, err := il.Generate(parse(t, samplePath(folder.Name()))); err != nil {
					t.Error(err)
				}
				return
			}
			if _, stderr, err := run(t, samplePath(folder.Name())); err != nil {
				t.Errorf("%v\n%s", err, stderr)
			}
		})
	}
}

// TestSamplesThatCheckThemselves runs samples that return the number of their
// checks that failed.
func TestSamplesThatCheckThemselves(t *testing.T) {
	for _, name := range []string{"named_arguments", "wildcard_imports", "wildcard_imports_custom"} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			copyFolder(t, filepath.Join(samplesDir, name), folder)
			source, err := os.ReadFile(samplePath(name))
			if err != nil {
				t.Fatal(err)
			}
			if got := resultOf(t, folder, string(source)); got != "0\n" {
				t.Errorf("got %q", got)
			}
		})
	}
}

// TestCrossModuleParameterShadowingSiblingGlobal has a parameter with the name
// of a function in the same imported module.
func TestCrossModuleParameterShadowingSiblingGlobal(t *testing.T) {
	expectOutputOfFiles(t, map[string]string{"lib.caja": `import string
const text = fn(content: String) -> String { return content }
const escapeHTML = fn(text: String) -> String { return string.replace(text, "&", "&amp;") }
`}, `import "lib"
import log
log.info("result:", lib.escapeHTML("a & b"))
`, "[INFO] result: a &amp; b")
}

// TestUFCSSampleRuns runs the ufcs sample end to end (TestSamplesCompilation
// only compiles it) and pins its exact output. Compilation alone proves the
// emitted Go is well-formed and names a real callee; only running it proves
// the receiver is actually passed as argument 0 — a receiver spliced into the
// wrong position, or dropped, still compiles for same-typed parameters and
// would silently produce different values here.
//
// The values cover every codegen branch of transpileUFCSCall at once: a
// builtin module's function (a1/a2 vs. the qualified a3), an explicit `move`
// receiver mutated in place, a same-file top-level function (doubled), a real
// module's function (tripled vs. the qualified tripledQualified), and a UFCS
// call made from inside a non-entry module (boosted).
func TestUFCSSampleRuns(t *testing.T) {
	stdout := runSample(t, "ufcs")

	want := strings.Join([]string{
		"[INFO] a1: [1, 2, 3, 4]",
		"[INFO] a2: [10, 20, 30]",
		"[INFO] a3: [1, 2, 3, 4]",
		"[INFO] moved: [1, 2, 3, 4]",
		"[INFO] greeting: HI",
		"[INFO] absN: 5",
		"[INFO] doubled: 10",
		"[INFO] tripled: 15",
		"[INFO] tripledQualified: 15",
		"[INFO] boosted: 15",
		// mag reads two different fields (x*10 + y), so a receiver spliced
		// into the wrong argument slot changes this number rather than
		// silently still compiling.
		"[INFO] magnitude: 34",
		"[INFO] magAnnotated: 34",
		// Same name, picked by argument count: the struct's own field
		// (f * 100) vs. the free function (p.x * f + o).
		"[INFO] viaField: 200",
		"[INFO] viaFunction: 11",
		"",
	}, "\n")
	if stdout != want {
		t.Errorf("expected UFCS sample output:\n%s\ngot:\n%s", want, stdout)
	}
}

// TestJsScriptSampleRuns runs samples/js_script end to end (TestSamplesCompilation
// only compiles it) to confirm a Script behaves as the string it erases to
// at RUNTIME, not merely at type-check time: measured by string.len,
// searched by string.contains, interpolated into a larger string, and
// printed — with every quoting style, the embedded newline and tab, and an
// escaped JS template literal all surviving verbatim through two layers of
// escaping (Caja's, then Go's).
func TestJsScriptSampleRuns(t *testing.T) {
	stdout := runSample(t, "js_script")

	out := stdout
	wants := []string{
		// len("document.title = 'set by caja'") == 30: the Script is
		// measured as the string it is, not as an opaque handle.
		"script length: 30",
		"contains document: true",
		"simple: document.title = 'set by caja'",
		// The `${1 + 1}` must reach the browser unevaluated — Caja's own
		// interpolation escaped it, so the JS template literal survives.
		"templated: console.log(`1 + 1 = ${1 + 1}`)",
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("expected output to contain %q, got:\n%s", want, out)
		}
	}
}

// TestTimeParseReturnsNilOnFailureAtRuntime verifies time.parse's nil/non-nil
// Nullable behavior for real, not just at the codegen-substring level: a
// value matching layout must round-trip to a non-nil *time.Time.
func TestTimeParseReturnsNilOnFailureAtRuntime(t *testing.T) {
	got := resultOf(t, t.TempDir(), "import \"time\" as time\nlet ok = time.parse(\"YYYY-MM-DD\", \"2024-03-05\")\nreturn ok != nil\n")
	if strings.TrimSpace(got) != "true" {
		t.Errorf("time.parse of a valid date: got %q, want %q", got, "true")
	}
}

// TestTimeParseReturnsNilOnInvalidInputAtRuntime is
// TestTimeParseReturnsNilOnFailureAtRuntime's counterpart: a value that
// doesn't match layout must round-trip to nil, not a zero-value time.Time.
func TestTimeParseReturnsNilOnInvalidInputAtRuntime(t *testing.T) {
	got := resultOf(t, t.TempDir(), "import \"time\" as time\nlet bad = time.parse(\"YYYY-MM-DD\", \"not-a-date\")\nreturn bad != nil\n")
	if strings.TrimSpace(got) != "false" {
		t.Errorf("time.parse of an invalid date: got %q, want %q", got, "false")
	}
}

// TestTimeParseDurationReturnsNilOnFailureAtRuntime is
// TestTimeParseReturnsNilOnFailureAtRuntime's counterpart for
// time.parseDuration: a well-formed duration string must round-trip to a
// non-nil *time.Duration.
func TestTimeParseDurationReturnsNilOnFailureAtRuntime(t *testing.T) {
	got := resultOf(t, t.TempDir(), "import \"time\" as time\nlet ok = time.parseDuration(\"1h30m\")\nreturn ok != nil\n")
	if strings.TrimSpace(got) != "true" {
		t.Errorf("time.parseDuration of a valid duration: got %q, want %q", got, "true")
	}
}

// TestTimeParseDurationReturnsNilOnInvalidInputAtRuntime verifies
// time.parseDuration returns nil (not a zero-value time.Duration) for a
// string Go's time.ParseDuration can't parse.
func TestTimeParseDurationReturnsNilOnInvalidInputAtRuntime(t *testing.T) {
	got := resultOf(t, t.TempDir(), "import \"time\" as time\nlet bad = time.parseDuration(\"not-a-duration\")\nreturn bad != nil\n")
	if strings.TrimSpace(got) != "false" {
		t.Errorf("time.parseDuration of an invalid duration: got %q, want %q", got, "false")
	}
}

// TestTimeUnixRoundTripsThroughUnixSecondsUnixMilliAndNanosecond verifies
// time.unix's actual epoch round-tripping at runtime, not just its codegen
// substring: unixSeconds/unixMilli must recover the same second/millisecond
// count that was passed in. nanosecond (unlike hour/minute/second) is
// checked because it's location-independent — Go's time.Unix returns a
// Local-zone Time, so hour/minute/second's real values would depend on the
// test machine's timezone. Each assertion is its own subtest/program rather
// than combined with "and"; that split was once forced (the compiler did not
// lower the and/or/xor keywords to Go) and is now simply how it is written —
// one failing assertion still names itself. See
// TestBooleanKeywordOperatorsLowerToGo for the lowering.
func TestTimeUnixRoundTripsThroughUnixSecondsUnixMilliAndNanosecond(t *testing.T) {
	for name, source := range map[string]string{
		"unixSeconds recovers the seconds passed to unix": `import "time" as time
let t = time.unix(1700000000, 123456789)
return time.unixSeconds(t) == 1700000000
`,
		"unixMilli recovers seconds*1000 + nsec/1e6": `import "time" as time
let t = time.unix(1700000000, 123456789)
return time.unixMilli(t) == 1700000000123
`,
		"nanosecond recovers the nsec passed to unix": `import "time" as time
let t = time.unix(1700000000, 123456789)
return time.nanosecond(t) == 123456789
`,
	} {
		t.Run(name, func(t *testing.T) {
			got := resultOf(t, t.TempDir(), source)
			if strings.TrimSpace(got) != "true" {
				t.Errorf("got %q, want %q", got, "true")
			}
		})
	}
}

// TestTimeBeforeAfterEqualComparisonSemantics verifies before/after/equal's
// actual boolean comparison semantics at runtime, not just that they
// transpile to the right Go method call: an earlier Instant must compare as
// before a later one (and not after or equal to it), and an Instant must
// compare equal to itself. Each assertion is its own subtest/program, the
// same way TestTimeUnixRoundTripsThroughUnixSecondsUnixMilliAndNanosecond
// splits its own.
func TestTimeBeforeAfterEqualComparisonSemantics(t *testing.T) {
	const setup = `import "time" as time
let earlier = time.unix(0, 0)
let later = time.unix(100, 0)
`
	for name, expr := range map[string]string{
		"earlier is before later":         "time.before(earlier, later) == true",
		"later is not before earlier":     "time.before(later, earlier) == false",
		"later is after earlier":          "time.after(later, earlier) == true",
		"earlier is not after later":      "time.after(earlier, later) == false",
		"an Instant is equal to itself":   "time.equal(earlier, earlier) == true",
		"distinct Instants are not equal": "time.equal(earlier, later) == false",
	} {
		t.Run(name, func(t *testing.T) {
			got := resultOf(t, t.TempDir(), setup+"return "+expr+"\n")
			if strings.TrimSpace(got) != "true" {
				t.Errorf("got %q, want %q", got, "true")
			}
		})
	}
}

// TestTimeDurationConstructorsAndAccessorsRoundTrip verifies the
// minutes/hours constructors and the toMilliseconds/toSeconds/toMinutes/
// toHours accessors against each other's actual numeric output at runtime,
// not just their codegen substrings. See the subtest-splitting note
// on TestTimeUnixRoundTripsThroughUnixSecondsUnixMilliAndNanosecond for why
// each assertion is its own subtest/program.
func TestTimeDurationConstructorsAndAccessorsRoundTrip(t *testing.T) {
	for name, source := range map[string]string{
		"toMilliseconds(minutes(2)) == 120000": `import "time" as time
return time.toMilliseconds(time.minutes(2)) == 120000
`,
		"toSeconds(minutes(2)) == 120": `import "time" as time
return time.toSeconds(time.minutes(2)) == 120
`,
		"toMinutes(hours(1)) == 60": `import "time" as time
return time.toMinutes(time.hours(1)) == 60
`,
		"toHours(hours(1)) == 1": `import "time" as time
return time.toHours(time.hours(1)) == 1
`,
	} {
		t.Run(name, func(t *testing.T) {
			got := resultOf(t, t.TempDir(), source)
			if strings.TrimSpace(got) != "true" {
				t.Errorf("got %q, want %q", got, "true")
			}
		})
	}
}

// TestCOWStructAssignmentDoesNotAlias is the core behavior this whole change
// exists for: `let b = a` used to alias the same struct pointer, so
// mutating a.x through the original binding was also visible through b.
// With copy-on-write, b must see the value as it was at the time of
// assignment, unaffected by a's later mutation.
func TestCOWStructAssignmentDoesNotAlias(t *testing.T) {
	source := "type Point struct {\n\tx Number\n\ty Number\n}\n" +
		"let a = Point{x: 1, y: 2}\n" +
		"let b = a\n" +
		"a.x = 99\n" +
		"let result = [a.x, b.x]\n" +
		"result\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[99, 1]") {
		t.Errorf("expected [99, 1] (a mutated, b unaffected), got: %s", out)
	}
}

// TestCOWStructFunctionArgumentDoesNotAlias exercises a second aliasing
// site: passing an existing struct as a function argument. Function
// parameters are constant in caja (can't be mutated directly), so the
// function rebinds it via a local `let` first — mutating that local must
// not be visible to the caller's original binding, cascading the shared
// bit through two aliasing hops (call argument, then let) before the
// property assignment that finally triggers the copy.
func TestCOWStructFunctionArgumentDoesNotAlias(t *testing.T) {
	source := "type Point struct {\n\tx Number\n\ty Number\n}\n" +
		"let mutateIt = fn(p: Point) -> Number {\n\tlet local = p\n\tlocal.x = 100\n\treturn local.x\n}\n" +
		"let a = Point{x: 1, y: 2}\n" +
		"let r = mutateIt(a)\n" +
		"let result = [a.x, r]\n" +
		"result\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[1, 100]") {
		t.Errorf("expected [1, 100] (caller's a untouched, function saw the mutation), got: %s", out)
	}
}

// TestCOWStructMoveStillWorks confirms `move` — now meaningful under
// copy-on-write, since isOwned treats a moved expression as already
// uniquely owned — still produces a normal, usable value. Note: the
// analyzer already statically forbids reusing a moved-from variable (`use
// of moved variable` — internal/pipeline/analyzer/analyzer.go:1087-1089),
// so unlike a hand-rolled convention, there's no legal caja program left
// that could observe a is still shared after `let b = move a` to compare
// against; this just checks the move path itself still works.
func TestCOWStructMoveStillWorks(t *testing.T) {
	source := "type Point struct {\n\tx Number\n\ty Number\n}\n" +
		"let a = Point{x: 1, y: 2}\n" +
		"let b = move a\n" +
		"b.x = 99\n" +
		"b.x\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "99") {
		t.Errorf("expected 99, got: %s", out)
	}
}

// TestRunLastStatementVoidBuiltinCallDoesNotCrash is a regression test for a
// bug found while verifying copy-on-write against the real move_semantics
// sample: log.info/warn/error/export were analyzer-typed as STRING_OBJ/
// ANY_OBJ instead of NULL_OBJ (contradicting their own "-> Nil" label in
// symbol.go and their real void behavior in the compiler), so `caja run`'s
// print-last-statement feature wrongly wrapped a trailing void builtin call
// as if it returned a value, generating Go that failed to compile ("...
// (no value) used as value"). Fixed in
// internal/pipeline/analyzer/builtin.go's analyzeLogFunction/
// analyzeLogExportFunction.
func TestRunLastStatementVoidBuiltinCallDoesNotCrash(t *testing.T) {
	for _, source := range []string{
		"import \"log\" as log\nlog.info(\"msg\", 1)\n",
		"import \"log\" as log\nlog.warn(\"msg\", 1)\n",
		"import \"log\" as log\nlog.error(\"msg\", 1)\n",
		"import \"log\" as log\nlog.export(1)\n",
	} {
		resultOf(t, t.TempDir(), source)
	}
}

// TestNothingReturnTypeCompiles is a regression test for a bug where a
// function explicitly declared "-> Nothing" (Caja's void return type, a
// synthetic zero-field struct the analyzer injects globally — see
// isNothingReturnType in transpiler.go) failed to compile: mapSymbolToGoType
// treated it like any other struct and emitted "*Nothing", but no `type
// Nothing struct{}` is ever generated (Nothing is analyzer-only, not a real
// user-declared struct), producing "undefined: Nothing"; separately, Go
// still required a return value for that bogus non-void signature, producing
// "missing return" for a function with no explicit return statement. Covers
// all three ways a "-> Nothing" function's body can end: implicit fallthrough,
// a bare `return`, and an explicit `return Nothing {}`.
func TestNothingReturnTypeCompiles(t *testing.T) {
	for name, source := range map[string]string{
		"implicit return": "import \"log\" as log\n" +
			"let f = fn(msg: String) -> Nothing {\n\tlog.info(msg, 1)\n}\n" +
			"f(\"hi\")\n",
		"bare return": "let f = fn() -> Nothing {\n\treturn\n}\n" +
			"f()\n",
		"explicit return Nothing {}": "let f = fn() -> Nothing {\n\treturn Nothing {}\n}\n" +
			"f()\n",
	} {
		t.Run(name, func(t *testing.T) {
			expectOutput(t, source, map[string]string{"implicit return": "[INFO] hi 1"}[name])
		})
	}
}

// TestCOWMemoizedFunctionCacheNotCorrupted is a regression test for a real
// bug found while hardening copy-on-write: transpileMemoBinding's cache
// wrapper is hand-generated Go text (transpiler.go's `result := impl(args);
// cache.Store(key, result); return result`) that bypasses the normal
// transpileStatement dispatch maybeShareStruct hooks into at the five
// designed aliasing sites. A memoized function returning a fresh struct
// literal directly (trusted as "owned", so not marked shared by its own
// return statement) used to store that same unshared pointer in the cache
// AND hand it to the caller — mutating the caller's copy corrupted the
// cached entry for every future call with the same key.
func TestCOWMemoizedFunctionCacheNotCorrupted(t *testing.T) {
	source := "type Point struct {\n\tx Number\n\ty Number\n}\n" +
		"let makePoint = memo fn(seed: Number) -> Point {\n\treturn Point{x: seed, y: seed}\n}\n" +
		"let a = makePoint(1)\n" +
		"a.x = 999\n" +
		"let b = makePoint(1)\n" +
		"b.x\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "1") || strings.Contains(out, "999") {
		t.Errorf("expected the second identical memoized call to return the original cached value 1 (unaffected by mutating a), got: %s", out)
	}
}

// TestCOWStructArgumentToBuiltinCall (point 4 from the survey of remaining
// gaps): a struct passed as an argument to a builtin module call
// (log.info's second argument here) goes through transpileBuiltinCall's own
// argument loop, entirely bypassing maybeShareStruct. This confirms that
// doesn't interfere with — or substitute for — the sharing already
// established by an earlier aliasing site (the plain `let b = a` here):
// mutating the original afterward must still leave the earlier alias
// unaffected.
func TestCOWStructArgumentToBuiltinCall(t *testing.T) {
	source := "import \"log\" as log\n" +
		"type Point struct {\n\tx Number\n\ty Number\n}\n" +
		"let a = Point{x: 1, y: 2}\n" +
		"let b = a\n" +
		"log.info(\"point\", b)\n" +
		"a.x = 99\n" +
		"b.x\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "1") {
		t.Errorf("expected b.x to remain 1 (unaffected by mutating a after the builtin call), got: %s", out)
	}
}

// TestCOWStructThroughGenericFunction (point 5 from the survey): a struct
// passed through a generic function parameter. maybeShareStruct checks the
// argument expression's own resolved type (Point, from `a`'s declaration),
// never the callee's declared — possibly generic — parameter type, so this
// is expected to behave identically to the non-generic function-argument
// case regardless of genericity.
func TestCOWStructThroughGenericFunction(t *testing.T) {
	source := "type Point struct {\n\tx Number\n\ty Number\n}\n" +
		"let identity = fn<T>(x: T) -> T {\n\treturn x\n}\n" +
		"let a = Point{x: 1, y: 2}\n" +
		"let b = identity(a)\n" +
		"a.x = 99\n" +
		"b.x\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "1") {
		t.Errorf("expected b.x to remain 1 (unaffected by mutating a after passing through a generic function), got: %s", out)
	}
}

// TestCOWStructArrayFieldIsProtected (point 6 from the original struct-COW
// survey, now closed by arrays/maps COW + the unified ensureUnshared
// chain-cascading mechanism): mutating an array-typed struct field
// (lib.books[0] = x) now correctly clones the array — and, if the struct
// itself is shared, cascades through it too — so a second alias of the
// struct no longer observes the mutation. This used to be a documented,
// accepted limitation (mutating an array/map-typed struct field was a plain
// index-assignment that never triggered any clone); it's real, correct
// behavior now.
func TestCOWStructArrayFieldIsProtected(t *testing.T) {
	source := "type Library struct {\n\tbooks [String]\n}\n" +
		"let lib = Library{books: [\"a\"]}\n" +
		"let lib2 = lib\n" +
		"lib.books[0] = \"b\"\n" +
		"lib2.books[0]\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "a") {
		t.Errorf("expected lib2.books[0] to still read \"a\" (unaffected by mutating lib), got: %s", out)
	}
	if strings.Contains(out, "b") {
		t.Errorf("expected lib2.books[0] to be unaffected by lib.books[0] = \"b\", got: %s", out)
	}
}

// TestCOWArrayIndexAssignmentDoesNotAlias is the array counterpart of
// TestCOWStructAssignmentDoesNotAlias: `let b = a` used to alias the same
// backing slice, so mutating a[0] through the original binding was also
// visible through b. Arrays now get the same copy-on-write treatment as
// structs, via the *cajaArray[T] wrapper and the same ensureUnshared check
// IndexAssignmentStatement now runs.
func TestCOWArrayIndexAssignmentDoesNotAlias(t *testing.T) {
	source := "let a = [1, 2, 3]\n" +
		"let b = a\n" +
		"a[0] = 99\n" +
		"let result = [a[0], b[0]]\n" +
		"result\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[99, 1]") {
		t.Errorf("expected [99, 1] (a mutated, b unaffected), got: %s", out)
	}
}

// TestCOWMapIndexAssignmentDoesNotAlias is the map counterpart.
func TestCOWMapIndexAssignmentDoesNotAlias(t *testing.T) {
	source := "let a = {\"x\": 1}\n" +
		"let b = a\n" +
		"a[\"x\"] = 99\n" +
		"let result = [a[\"x\"], b[\"x\"]]\n" +
		"result\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[99, 1]") {
		t.Errorf("expected [99, 1] (a mutated, b unaffected), got: %s", out)
	}
}

// TestCOWChainedPropertyAssignmentCascades confirms copy-on-write now
// cascades through an arbitrarily deep chain (a.b.field = x), not just a
// single-level p.field = x — the scope boundary the original struct-COW
// plan deliberately deferred, closed here by the same ensureUnshared
// mechanism arrays/maps needed anyway.
func TestCOWChainedPropertyAssignmentCascades(t *testing.T) {
	source := "type Inner struct {\n\tval Number\n}\n" +
		"type Outer struct {\n\tinner Inner\n}\n" +
		"let i1 = Inner{val: 1}\n" +
		"let o1 = Outer{inner: i1}\n" +
		"let o2 = o1\n" +
		"o1.inner.val = 99\n" +
		"let result = [o1.inner.val, o2.inner.val, i1.val]\n" +
		"result\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[99, 1, 1]") {
		t.Errorf("expected [99, 1, 1] (o1 mutated, o2 and the original i1 unaffected), got: %s", out)
	}
}

// TestCOWMatrixIndexAssignmentDoesNotAlias confirms nested-array (matrix)
// copy-on-write composes correctly: mutating one row through one alias must
// not be visible through another alias of the whole matrix.
func TestCOWMatrixIndexAssignmentDoesNotAlias(t *testing.T) {
	source := "let m = [[1, 2], [3, 4]]\n" +
		"let m2 = m\n" +
		"m[0][0] = 99\n" +
		"let result = [m[0][0], m2[0][0]]\n" +
		"result\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[99, 1]") {
		t.Errorf("expected [99, 1] (m mutated, m2 unaffected), got: %s", out)
	}
}

// TestCOWMoveArrayStillWorks is the array counterpart of
// TestCOWStructMoveStillWorks: move skips the shared-mark for arrays too
// (isOwned already treated a `move`d expression this way generally), so a
// moved array can still be mutated/extended normally.
func TestCOWMoveArrayStillWorks(t *testing.T) {
	source := "import \"array\" as array\n" +
		"let a = [1, 2, 3]\n" +
		"let b = move a\n" +
		"let c = array.push(move b, 4)\n" +
		"c\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[1, 2, 3, 4]") {
		t.Errorf("expected [1, 2, 3, 4], got: %s", out)
	}
}

// TestCOWPipelineBuiltinChainStillZeroCopy confirms copy-on-write didn't
// reintroduce a full-array copy at each stage of a builtin-chained pipeline.
// `|>` has no dedicated codegen case at all — it desugars into a plain
// CallExpression at parse time, and a piped call into a *builtin* module
// function (array.push here) is intercepted by transpileBuiltinCall before
// the general call-argument loop maybeShareValue hooks into, so isOwned's
// existing owned/non-owned split (caja_array_push_owned mutating .Data in
// place vs. caja_array_push copying) is completely unaffected by COW — it
// just now operates through the wrapper's .Data field instead of a bare
// slice. This only re-checks end-to-end correctness of that chain; the
// actual "still the owned fast path" claim is pinned precisely at the
// codegen level by TestTranspile's "Move in pipeline" and "Pipeline
// temporary values are implicitly moved" cases (they assert
// caja_array_push_owned appears, not caja_array_push).
func TestCOWPipelineBuiltinChainStillZeroCopy(t *testing.T) {
	source := "import \"array\" as array\n" +
		"let numbers = [10, 20, 30]\n" +
		"let result = numbers |> array.push(40) |> array.push(50) |> array.push(60)\n" +
		"let original = numbers[0]\n" +
		"let combined = [original, result[0], result[1], result[2], result[3], result[4], result[5]]\n" +
		"combined\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[10, 10, 20, 30, 40, 50, 60]") {
		t.Errorf("expected [10, 10, 20, 30, 40, 50, 60] (numbers untouched, result correctly extended), got: %s", out)
	}
}

// TestCOWPipedIntoUserFunctionProtectsCaller confirms a real, new
// correctness guarantee: `a |> mutateIt` desugars into the exact same
// CallExpression shape as `mutateIt(a)` (see the package comment on
// TestCOWPipelineBuiltinChainStillZeroCopy), so it goes through
// maybeShareValue like any other function call — meaning a function that
// mutates its array parameter (or a local rebinding of it) no longer
// corrupts the caller's array, whether it's called directly or through a
// pipe. This was never part of the pipeline zero-copy guarantee (that one
// is specifically about builtin-to-builtin temporaries); it closes a
// pre-existing aliasing bug for the pipe-syntax call form too.
func TestCOWPipedIntoUserFunctionProtectsCaller(t *testing.T) {
	source := "let mutateIt = fn(arr: [Number]) -> Number {\n" +
		"\tlet local = arr\n" +
		"\tlocal[0] = 999\n" +
		"\treturn local[0]\n" +
		"}\n" +
		"let a = [1, 2, 3]\n" +
		"let r = a |> mutateIt\n" +
		"let result = [a[0], r]\n" +
		"result\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[1, 999]") {
		t.Errorf("expected [1, 999] (a untouched, mutateIt saw the mutation), got: %s", out)
	}
}

// TestCOWMemoizedFunctionArrayCacheNotCorrupted is the array counterpart of
// TestCOWMemoizedFunctionCacheNotCorrupted: the memo-cache-store fix
// (isSharableSymbol(fnSym.ReturnType()) in transpileMemoBinding) generalized
// automatically to arrays/maps when isStructSymbol was renamed to
// isSharableSymbol for the arrays/maps work, but that was never confirmed
// with its own test — this is exactly the class of bug that was real for
// structs, so it's worth pinning down explicitly rather than assuming the
// rename alone was sufficient.
func TestCOWMemoizedFunctionArrayCacheNotCorrupted(t *testing.T) {
	source := "let makeArr = memo fn(seed: Number) -> [Number] {\n\treturn [seed, seed]\n}\n" +
		"let a = makeArr(1)\n" +
		"a[0] = 999\n" +
		"let b = makeArr(1)\n" +
		"b[0]\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "1") || strings.Contains(out, "999") {
		t.Errorf("expected the second identical memoized call to return the original cached value 1 (unaffected by mutating a), got: %s", out)
	}
}

// TestCOWArrayReturnedFromFunctionDoesNotAlias mirrors the struct version
// (aliasing on return) for arrays: two separate calls to a function
// returning a freshly-built array must not alias each other.
func TestCOWArrayReturnedFromFunctionDoesNotAlias(t *testing.T) {
	source := "let makeArr = fn() -> [Number] {\n\tlet data = [1, 2, 3]\n\treturn data\n}\n" +
		"let a = makeArr()\n" +
		"let b = makeArr()\n" +
		"a[0] = 99\n" +
		"let result = [a[0], b[0]]\n" +
		"result\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[99, 1]") {
		t.Errorf("expected [99, 1] (a mutated, b from a separate call unaffected), got: %s", out)
	}
}

// TestCOWArrayAsStructLiteralFieldDoesNotAlias confirms the same array
// value placed into two different struct literals' fields is correctly
// marked shared at each placement, so mutating through one struct's field
// doesn't affect the other struct's field or the original array binding.
func TestCOWArrayAsStructLiteralFieldDoesNotAlias(t *testing.T) {
	source := "type Box struct {\n\titems [Number]\n}\n" +
		"let shared = [1, 2, 3]\n" +
		"let box1 = Box{items: shared}\n" +
		"let box2 = Box{items: shared}\n" +
		"box1.items[0] = 99\n" +
		"let result = [box1.items[0], box2.items[0], shared[0]]\n" +
		"result\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[99, 1, 1]") {
		t.Errorf("expected [99, 1, 1] (box1 mutated, box2 and the original shared array unaffected), got: %s", out)
	}
}

// TestCOWDeadRebindStaysProtectedUnderTailCallRecursion is the regression
// guard for maybeShareValue's dead-name elision inside a self-tail-recursive
// function (see functionBodyHasSelfTailCall / ctx.inLoop). "p" is referenced
// by name exactly once in build's entire body — the recursive call threads
// the accumulated value forward under a DIFFERENT name ("local", already
// rebound from p), so p itself has no later textual occurrence anywhere in
// the function. A naive whole-function "is this name read again" check would
// therefore wrongly conclude it's dead and skip marking it shared — but the
// same `let local = p` statement re-executes on every simulated "call" once
// the whole body is wrapped in tail-call optimization's `for{}`, and p is
// reassigned (via the TCO rewrite) to the previous iteration's own `local`
// object each time. Without ctx.inLoop forcing the share (and therefore the
// clone at the mutation site) on every iteration regardless, iteration N's
// in-place mutation would keep mutating the very same object already pushed
// into acc by iteration N-1, so every previously pushed entry would end up
// reflecting the final iteration's cumulative value instead of its own.
func TestCOWDeadRebindStaysProtectedUnderTailCallRecursion(t *testing.T) {
	source := "import \"array\" as array\n" +
		"type Portfolio struct {\n\tvalue Number\n}\n" +
		"let build = fn(n: Number, p: Portfolio, acc: [Portfolio]) -> [Portfolio] {\n" +
		"\tif (n == 0) {\n" +
		"\t\treturn acc\n" +
		"\t}\n" +
		"\tlet local = p\n" +
		"\tlocal.value = local.value + n\n" +
		"\tlet newAcc = array.push(acc, local)\n" +
		"\treturn build(n - 1, local, newAcc)\n" +
		"}\n" +
		"let template = Portfolio{value: 0}\n" +
		"let seed = [Portfolio{value: -1}]\n" + // avoids an empty array literal, which infers [Any] and fails to typecheck against [Portfolio]
		"let acc = build(3, template, seed)\n" +
		"let result = [acc[1].value, acc[2].value, acc[3].value]\n" +
		"result\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "[3, 5, 6]") {
		t.Errorf("expected [3, 5, 6] (each pushed element keeps its own iteration's cumulative value, not all aliased to the final one), got: %s", out)
	}
}

// TestCOWDeadRebindStaysProtectedAcrossClosureCapture is the regression
// guard for the closure-capture hazard in identifierReadAfter: a closure
// defined BEFORE a parameter rebind, capturing that parameter by reference,
// can still be invoked at an arbitrary later time — even one textually after
// the rebind — so any occurrence of the name inside a nested function
// literal must count as "still reachable" regardless of its own position.
// Getting this wrong would let `let local = p` skip marking p shared (since
// its only other occurrence, inside getX, is textually BEFORE the rebind,
// so a naive position-only comparison would see no LATER occurrence), and
// the later call to getX() would then observe the mutated value instead of
// the original. `move a` at the call site is deliberate: it's what makes p
// enter f with cajaShared already false, so the only thing that can still
// force a clone at `local.x = 999` is identifierReadAfter correctly treating
// getX's capture as live — without `move` the call-site aliasing check
// would independently mark p shared regardless, masking this specific bug.
func TestCOWDeadRebindStaysProtectedAcrossClosureCapture(t *testing.T) {
	source := "type Point struct {\n\tx Number\n}\n" +
		"let f = fn(p: Point) -> Number {\n" +
		"\tlet getX = fn() -> Number { return p.x }\n" +
		"\tlet local = p\n" +
		"\tlocal.x = 999\n" +
		"\treturn getX()\n" +
		"}\n" +
		"let a = Point{x: 1}\n" +
		"f(move a)\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "1") || strings.Contains(out, "999") {
		t.Errorf("expected 1 (getX's captured p observes the pre-mutation value), got: %s", out)
	}
}

// TestActiveVariableMutatesInPlace is Milestone 1 of the active/react
// feature verified end-to-end: reassigning an active variable actually
// changes the value a later read observes — this is a core language
// feature, not a browser-module one, so a native run (no wasm, no headless
// Chrome) is the right verification, matching the plan's confirmed
// synchronous, event-loop-free propagation model.
func TestActiveVariableMutatesInPlace(t *testing.T) {
	source := "let active counter = 0\n" +
		"counter = counter + 1\n" +
		"counter = counter + 1\n" +
		"return counter\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "2") {
		t.Errorf("expected 2, got: %s", out)
	}
}

// TestActivePrivateModifierComposeInEitherOrder confirms 'private let active
// n = ...' works exactly like 'let active n = ...' from within the same
// module (privacy only affects cross-module visibility, verified separately
// in the analyzer package) — the two modifiers need zero interaction code,
// per the corrected design in the plan.
func TestActivePrivateModifierComposeInEitherOrder(t *testing.T) {
	source := "private let active n = \"name\"\n" +
		"n = \"renamed\"\n" +
		"return n\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "renamed") {
		t.Errorf("expected renamed, got: %s", out)
	}
}

// TestReactiveCallUpdatesAutomatically is Milestone 2 of the active/react
// feature verified end-to-end: the motivating example from the plan —
// reactFn(react counter)'s bound result changes when counter is reassigned,
// with no explicit re-call written anywhere.
func TestReactiveCallUpdatesAutomatically(t *testing.T) {
	source := "import cast\nimport log\n" +
		"let active counter = 0\n" +
		"let reactFn = fn(c: Number) -> String { return \"count is \" + cast.to(c, \"\") }\n" +
		"let active result = reactFn(react counter)\n" +
		"log.info(result, \"\")\n" +
		"counter = counter + 1\n" +
		"log.info(result, \"\")\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "count is 0") {
		t.Errorf("expected the initial reactive value 'count is 0' in output, got: %s", out)
	}
	if !strings.Contains(out, "count is 1") {
		t.Errorf("expected the updated reactive value 'count is 1' after counter changed, got: %s", out)
	}
}

// TestReactiveCallComposesWithMemoizedCallee guarantees a memoized function
// works correctly as a reactive callee, and that the memo cache is actually
// exercised by the reactive re-invocation (not just by direct calls): when
// counter cycles back to a value already seen, recompute must hit the memo
// cache rather than recomputing.
func TestReactiveCallComposesWithMemoizedCallee(t *testing.T) {
	source := "import cast\nimport log\n" +
		"let reactFn = memo fn(c: Number) -> String {\n" +
		"\tlog.info(\"recomputing\", \"\")\n" +
		"\treturn \"count is \" + cast.to(c, \"\")\n" +
		"}\n" +
		"let active counter = 0\n" +
		"let active result = reactFn(react counter)\n" +
		"log.info(result, \"\")\n" +
		"counter = counter + 1\n" +
		"log.info(result, \"\")\n" +
		"counter = counter - 1\n" +
		"log.info(result, \"\")\n"
	out := resultOf(t, t.TempDir(), source)
	recomputeCount := strings.Count(out, "recomputing")
	if recomputeCount != 2 {
		t.Errorf("expected exactly 2 recomputations (c=0, then c=1 — the third call with c=0 again should hit the memo cache), got %d. Output:\n%s", recomputeCount, out)
	}
	if !strings.Contains(out, "count is 0") || !strings.Contains(out, "count is 1") {
		t.Errorf("expected both 'count is 0' and 'count is 1' in output, got:\n%s", out)
	}
}

// TestReactiveDiamondRecomputesSharedConsumerExactlyOnce is the regression
// guard for a real bug found and reproduced manually before this test was
// written: with b = f(react a), c = g(react a), and d = h(react b, react
// c), changing 'a' used to cascade each edge (a->b, a->c) immediately and
// independently, so d recomputed twice — once right after b updated (while
// c was still stale, observing a torn "2,0" pairing instead of the correct
// "2,3") and once after c updated. cajaPropagate's topological batch fixes
// this: d must recompute exactly once per change to 'a', only after both b
// and c have already settled, and must never observe a torn pairing.
func TestReactiveDiamondRecomputesSharedConsumerExactlyOnce(t *testing.T) {
	source := "import cast\nimport log\n" +
		"let active a = 0\n" +
		"let double = fn(x: Number) -> Number { return x * 2 }\n" +
		"let triple = fn(x: Number) -> Number { return x * 3 }\n" +
		"let active b = double(react a)\n" +
		"let active c = triple(react a)\n" +
		"let sumBC = fn(x: Number, y: Number) -> String {\n" +
		"\tlog.info(\"sumBC called with\", cast.to(x, \"\") + \",\" + cast.to(y, \"\"))\n" +
		"\treturn cast.to(x, \"\") + \"+\" + cast.to(y, \"\")\n" +
		"}\n" +
		"let active d = sumBC(react b, react c)\n" +
		"a = a + 1\n" +
		"log.info(\"final:\", cast.to(d, \"\"))\n"
	out := resultOf(t, t.TempDir(), source)

	if strings.Contains(out, "2,0") {
		t.Errorf("observed the torn 'b updated, c still stale' glitch (sumBC called with 2,0) — cajaPropagate should never let this happen:\n%s", out)
	}
	callCount := strings.Count(out, "sumBC called with")
	if callCount != 2 {
		t.Errorf("expected exactly 2 sumBC calls (initial value, then after a=1), got %d:\n%s", callCount, out)
	}
	if !strings.Contains(out, "sumBC called with 2,3") {
		t.Errorf("expected the post-change recomputation to see the correct settled pairing '2,3', got:\n%s", out)
	}
	if !strings.Contains(out, "final: 2+3") {
		t.Errorf("expected the final value to be '2+3', got:\n%s", out)
	}
}

// TestReactiveChainPropagatesThroughDerivedActive guards the already-working
// case (verified manually before cajaPropagate existed): a derived active
// variable used as its own react source (b = f(react a), c = g(react b))
// must keep propagating correctly under the new topological scheduler, not
// just under the old immediate-cascade design it replaces.
func TestReactiveChainPropagatesThroughDerivedActive(t *testing.T) {
	source := "import cast\nimport log\n" +
		"let active a = 0\n" +
		"let f = fn(x: Number) -> Number { return x * 2 }\n" +
		"let active b = f(react a)\n" +
		"let g = fn(y: Number) -> Number { return y + 100 }\n" +
		"let active c = g(react b)\n" +
		"log.info(cast.to(c, \"\"), \"\")\n" +
		"a = a + 1\n" +
		"log.info(cast.to(c, \"\"), \"\")\n"
	out := resultOf(t, t.TempDir(), source)
	if !strings.Contains(out, "100") {
		t.Errorf("expected the initial chained value 100, got:\n%s", out)
	}
	if !strings.Contains(out, "102") {
		t.Errorf("expected the updated chained value 102 after a=1, got:\n%s", out)
	}
}

// TestBooleanKeywordOperatorsLowerToGo covers the full truth table for
// Caja's and/or/xor keyword operators, at runtime rather than at the
// codegen-substring level.
//
// These reached Go as the bare keyword — `(a and b)` — for as long as they
// had existed. The analyzer accepted them (it type-checks all three as two
// Booleans), so nothing before the final `go build` objected, and the
// failure arrived as a Go syntax error pointing at source the user never
// wrote. That is exactly why this test runs the programs: an assertion on
// the emitted text would have passed against the broken output too.
func TestBooleanKeywordOperatorsLowerToGo(t *testing.T) {
	cases := []struct {
		expr string
		want string
	}{
		{"true and true", "true"},
		{"true and false", "false"},
		{"false and true", "false"},
		{"false and false", "false"},

		{"true or true", "true"},
		{"true or false", "true"},
		{"false or true", "true"},
		{"false or false", "false"},

		// xor lowers to != rather than Go's ^, which is bitwise and only
		// defined on integers.
		{"true xor true", "false"},
		{"true xor false", "true"},
		{"false xor true", "true"},
		{"false xor false", "false"},
	}

	for _, tc := range cases {
		t.Run(tc.expr, func(t *testing.T) {
			source := fmt.Sprintf("let a = %s\nreturn a\n", tc.expr)
			got := strings.TrimSpace(resultOf(t, t.TempDir(), source))
			if got != tc.want {
				t.Errorf("%s = %q, want %q", tc.expr, got, tc.want)
			}
		})
	}
}

// TestBooleanKeywordOperatorsCombineAndNest exercises the operators in the
// positions that failed to compile before the lowering: chained several
// deep, and inside an if condition. The lowering parenthesises each
// operand pair, so precedence never has to be modelled — worth pinning
// that nesting actually holds.
func TestBooleanKeywordOperatorsCombineAndNest(t *testing.T) {
	source := "let a = true\nlet b = false\nlet c = true\n" +
		"let chained = a and c or b\n" +
		"let nested = (a or b) and (c xor b)\n" +
		"let result = false\n" +
		"if (chained and nested) {\n\tresult = true\n}\n" +
		"return result\n"
	if got := strings.TrimSpace(resultOf(t, t.TempDir(), source)); got != "true" {
		t.Errorf("chained/nested boolean operators = %q, want %q", got, "true")
	}
}

// TestBooleanKeywordOperatorsShortCircuit verifies that and/or inherit Go's
// short-circuiting rather than evaluating both operands. That is a semantic
// commitment of the lowering, not an implementation detail: it decides
// whether a guard like `isReady() and readValue()` is safe to write.
//
// Observed through log output because a function has no other way to report
// that it ran — Caja's purity rule forbids it from touching outer state.
func TestBooleanKeywordOperatorsShortCircuit(t *testing.T) {
	for name, source := range map[string]string{
		"and stops at a false left operand": "import log\n" +
			"const noisy = fn() -> Boolean {\n\tlog.info(\"EVALUATED\", \"\")\n\treturn true\n}\n" +
			"let a = false and noisy()\nreturn a\n",
		"or stops at a true left operand": "import log\n" +
			"const noisy = fn() -> Boolean {\n\tlog.info(\"EVALUATED\", \"\")\n\treturn false\n}\n" +
			"let a = true or noisy()\nreturn a\n",
	} {
		t.Run(name, func(t *testing.T) {
			out := resultOf(t, t.TempDir(), source)
			if strings.Contains(out, "EVALUATED") {
				t.Errorf("right operand was evaluated; expected short-circuit. output:\n%s", out)
			}
		})
	}
}

// stageCajaPackage copies one of the .caja libraries this repo publishes to
// npm into dir/node_modules/<name>, so a test script can import it the way a
// scaffolded project does.
//
// It reads the shipped file rather than a fixture copy on purpose: a copy
// would keep passing after the real library regressed, which is the one thing
// a regression test must not do.
func stageCajaPackage(t *testing.T, dir string, name string, sourceDir string) {
	t.Helper()

	index, err := os.ReadFile(filepath.Join("..", sourceDir, "index.caja"))
	if err != nil {
		t.Fatalf("failed to read the %s library: %v", name, err)
	}

	pkgDir := filepath.Join(dir, "node_modules", filepath.FromSlash(name))
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatalf("failed to create %s package directory: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "index.caja"), index, 0644); err != nil {
		t.Fatalf("failed to stage %s: %v", name, err)
	}
	manifest := fmt.Sprintf(`{"name": %q, "version": "0.1.0", "main": "index.caja"}`, name)
	if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(manifest), 0644); err != nil {
		t.Fatalf("failed to stage %s package.json: %v", name, err)
	}
}

// TestJsLibraryRejectsUnsafeIdentifiers pins the single injection boundary in
// the published @caja/js library. jsIdent is the only non-raw leaf whose text
// reaches the JavaScript output unquoted, and the four binding forms
// (jsConst/jsLet/jsFunction/jsForOf) name a variable the same way; all five
// route through one safeName helper. A name that is not a plain JavaScript
// identifier must come back as a visibly broken placeholder, because emitting
// it would let jsIdent("semi;colon") terminate the statement early and splice
// arbitrary syntax into a generated page.
//
// The library is Caja source with no test harness of its own, and it cannot
// be a samples/ entry -- samples resolve imports from their own directory and
// nothing there resolves @caja/js -- so the real js/index.caja is staged into
// a temp node_modules and a script is compiled and run against it. Because
// the script's rendered output is printed, a failure shows the exact JS that
// leaked.
func TestJsLibraryRejectsUnsafeIdentifiers(t *testing.T) {
	const placeholder = "__caja_invalid_identifier__"

	dir := t.TempDir()
	stageCajaPackage(t, dir, "@caja/js", "js")

	// One rendered form per line, in the same order as the table below.
	source := "import * from \"@caja/js\"\n" +
		"import string\n" +
		"\n" +
		"let empty: [JsStmt] = []\n" +
		"let noParams: [String] = []\n" +
		"\n" +
		"let parts = [\n" +
		"\trenderExpr(jsIdent(\"bad name\")),\n" +
		"\trenderExpr(jsIdent(\"2legit\")),\n" +
		"\trenderExpr(jsIdent(\"\")),\n" +
		"\trenderExpr(jsIdent(\"semi;colon\")),\n" +
		"\trenderExpr(jsIdent(\"ok_$1\")),\n" +
		"\trenderStmt(jsConst(\"semi;colon\", jsNum(1))),\n" +
		"\trenderStmt(jsLet(\"bad name\", jsNum(2))),\n" +
		"\trenderStmt(jsFunction(\"2legit\", noParams, empty)),\n" +
		"\trenderStmt(jsForOf(\"semi;colon\", jsIdent(\"xs\"), empty))\n" +
		"]\n" +
		"\n" +
		"return string.join(parts, \"\\n\")\n"

	out := resultOf(t, dir, source)

	scenarios := []struct {
		name        string
		contains    string
		notContains string
	}{
		{name: "a space is not an identifier", contains: placeholder, notContains: "bad name"},
		{name: "an identifier may not start with a digit", contains: placeholder, notContains: "2legit"},
		{name: "the empty name is not an identifier", contains: placeholder},
		{name: "a semicolon would end the statement early", contains: placeholder, notContains: "semi;colon"},
		{name: "a valid identifier is passed through untouched", contains: "ok_$1", notContains: placeholder},
		{name: "jsConst sanitises its binding name", contains: "const " + placeholder, notContains: "semi;colon"},
		{name: "jsLet sanitises its binding name", contains: "let " + placeholder, notContains: "bad name"},
		{name: "jsFunction sanitises its name", contains: "function " + placeholder, notContains: "2legit"},
		{name: "jsForOf sanitises its binding name", contains: "const " + placeholder, notContains: "semi;colon"},
	}

	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != len(scenarios) {
		t.Fatalf("expected %d rendered lines, got %d:\n%s", len(scenarios), len(lines), out)
	}

	for i, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			line := lines[i]
			if !strings.Contains(line, scenario.contains) {
				t.Errorf("expected rendered output to contain %q, got %q", scenario.contains, line)
			}
			if scenario.notContains != "" && strings.Contains(line, scenario.notContains) {
				t.Errorf("unsafe name %q reached the JavaScript output: %q", scenario.notContains, line)
			}
		})
	}
}

// TestDateParsingBuildsAnywhere guards against emitting a parseDate call
// without the helper's definition, which used to happen unless a top-level
// statement was itself a date.
func TestDateParsingBuildsAnywhere(t *testing.T) {
	tests := map[string]struct{ source, want string }{
		"top-level variable": {"import \"date\"\nlet d = '2026-12-28'\nreturn date.year(d)\n", "2026"},
		"direct argument":    {"import \"date\"\nreturn date.year('2026-12-28')\n", "2026"},
		"log argument":       {"import \"log\"\nlog.info(\"date\", '2026-12-28')\n", "[INFO] date 2026-12-28"},
		"inside a function":  {"import \"date\"\nlet f = fn() -> Number {\n\tlet d = '2026-12-28'\n\treturn date.day(d)\n}\nreturn f()\n", "28"},
		"struct field":       {"import \"date\"\ntype T struct {\n\td Date\n}\nlet t = T { d: '2026-12-28' }\nreturn date.month(t.d)\n", "12"},
		"array element":      {"import \"date\"\nlet ds = ['2026-12-28']\nreturn date.day(ds[0])\n", "28"},
		"date.parse":         {"import \"date\"\nreturn date.year(date.parse(\"2026-12-28\"))\n", "2026"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := strings.TrimSpace(resultOf(t, t.TempDir(), tt.source)); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
