// Package conformance runs every program under conformance/ and compares what
// it prints with a hand-written expectation. See README.md for the layout.
package conformance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/script"
)

// helperDir holds modules that programs import; they aren't programs.
const helperDir = "lib"

// samplesDir holds longer programs, which other tests run.
const samplesDir = "samples"

// expectation is what a program must do.
type expectation struct {
	stdout string
	// trap lists texts that must all appear on stderr. Empty means the
	// program must succeed.
	trap []string
}

func readExpectation(t *testing.T, base string) (expectation, bool) {
	t.Helper()
	out, hasOut := readOptional(t, base+".stdout")
	trap, hasTrap := readOptional(t, base+".trap")
	want := expectation{stdout: out}
	for _, line := range strings.Split(trap, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			want.trap = append(want.trap, line)
		}
	}
	if hasTrap && len(want.trap) == 0 {
		t.Fatalf("%s.trap is empty; it must name the expected error", base)
	}
	return want, hasOut || hasTrap
}

func readOptional(t *testing.T, path string) (string, bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n"), true
}

// programs returns every program's path without its extension.
func programs(t *testing.T) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == helperDir || path == samplesDir) {
			return filepath.SkipDir
		}
		if !d.IsDir() && filepath.Ext(path) == file.EXTENSION {
			found = append(found, strings.TrimSuffix(path, file.EXTENSION))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatal("no conformance programs found")
	}
	return found
}

// TestExpectationsAreComplete catches a program nobody wrote an expectation
// for, and an expectation left behind by a renamed program.
func TestExpectationsAreComplete(t *testing.T) {
	known := map[string]bool{}
	for _, base := range programs(t) {
		known[base] = true
		if _, ok := readExpectation(t, base); !ok {
			t.Errorf("%s%s has no .stdout or .trap file", base, file.EXTENSION)
		}
	}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := filepath.Ext(path)
		if ext != ".stdout" && ext != ".trap" && ext != ".trace" && ext != ".explain" && ext != ".effects" {
			return nil
		}
		if base := strings.TrimSuffix(path, ext); !known[base] {
			t.Errorf("%s belongs to no program", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, want expectation, stdout, stderr string, runErr error) {
	t.Helper()
	if stdout != want.stdout {
		t.Errorf("wrong output\n--- got\n%s--- want\n%s", stdout, want.stdout)
	}
	if len(want.trap) == 0 {
		if runErr != nil {
			t.Errorf("program failed: %v\nstderr:\n%s", runErr, stderr)
		}
		return
	}
	if runErr == nil {
		t.Errorf("program succeeded, want a trap with %q", want.trap)
	}
	for _, text := range want.trap {
		if !strings.Contains(stderr, text) {
			t.Errorf("stderr doesn't contain %q:\n%s", text, stderr)
		}
	}
}

// checkTrace runs a program again, twice, with this trace. That must not change
// what it does. The trace must be the same each time, if nothing from outside
// can change it, and the one in the file with this extension if there is one.
func checkTrace(t *testing.T, base, extension string, options ilruntime.Trace, isRepeatable bool, path, stdout, stderr string, runErr error) {
	t.Helper()
	options.File = filepath.Join(t.TempDir(), "trace")
	trace := func() string {
		var tracedOut, tracedErr bytes.Buffer
		err := ilruntime.Run(t.Context(), path, ilruntime.Options{
			Dir: t.TempDir(), Stdout: &tracedOut, Stderr: &tracedErr,
			Trace: options,
		})
		if tracedOut.String() != stdout || tracedErr.String() != stderr || fmt.Sprint(err) != fmt.Sprint(runErr) {
			t.Errorf("a trace changes the result\n--- got %v\n%s%s--- want %v\n%s%s", err, &tracedOut, &tracedErr, runErr, stdout, stderr)
		}
		got, _ := readOptional(t, options.File)
		return got
	}
	got := trace()
	if again := trace(); again != got && isRepeatable {
		t.Errorf("another %s\n--- first\n%s--- second\n%s", extension, got, again)
	}
	if want, ok := readOptional(t, base+extension); ok && got != want {
		t.Errorf("wrong %s\n--- got\n%s--- want\n%s", extension, got, want)
	}
}

// checkEffects compares the effects of a program with those in its .effects
// file, which leaves out the lines that log. Without a file, there must be no
// others. It also runs the program, because everything that has an effect then
// must be among them.
func checkEffects(t *testing.T, base, path string, module *il.Module) {
	t.Helper()
	known := map[string]bool{}
	var got strings.Builder
	for _, use := range module.Uses() {
		if !slices.Contains(module.Needs, use.Effect) {
			t.Errorf("%s isn't in .needs", use.Effect)
		}
		place := fmt.Sprintf("%s:%d", module.Files[use.File], use.Line)
		known[use.Effect+" "+place] = true
		if use.Effect != "log" {
			fmt.Fprintf(&got, "%s %s\n", use.Effect, place)
		}
	}
	if want, _ := readOptional(t, base+".effects"); got.String() != want {
		t.Errorf("wrong effects\n--- got\n%s--- want\n%s", &got, want)
	}

	trace := filepath.Join(t.TempDir(), "trace")
	_ = ilruntime.Run(t.Context(), path, ilruntime.Options{
		Dir: t.TempDir(), Trace: ilruntime.Trace{Format: "json", File: trace},
	})
	events, _ := readOptional(t, trace)
	for line := range strings.Lines(events) {
		var event struct {
			Event, Function, File string
			Line                  int
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("%v in %s", err, line)
		}
		if event.Event != "builtin" {
			continue
		}
		for _, effect := range il.Effects(event.Function) {
			if use := fmt.Sprintf("%s %s:%d", effect, event.File, event.Line); !known[use] {
				t.Errorf("it has an effect that wasn't found: %s", use)
			}
		}
	}
}

// checkReplay records a run and replays it. The two must do the same down to
// each step, but the replay must write no files. It returns the recording.
func checkReplay(t *testing.T, path string) string {
	t.Helper()
	recording := filepath.Join(t.TempDir(), "recording")
	run := func(options ilruntime.Options) (string, string) {
		var stdout, stderr bytes.Buffer
		options.Dir, options.Stdout, options.Stderr = t.TempDir(), &stdout, &stderr
		options.ExportPath = "export.csv"
		options.Trace = ilruntime.Trace{Format: "json", File: filepath.Join(t.TempDir(), "trace")}
		err := ilruntime.Run(t.Context(), path, options)
		trace, _ := readOptional(t, options.Trace.File)
		return fmt.Sprintf("%v\n%s%s%s", err, &stdout, &stderr, trace), options.Dir
	}
	recorded, _ := run(ilruntime.Options{Record: recording})
	replayed, folder := run(ilruntime.Options{Replay: recording})
	if recorded != replayed {
		t.Errorf("a replay is different\n--- recorded\n%s--- replayed\n%s", recorded, replayed)
	}
	if files, err := os.ReadDir(folder); err != nil || len(files) > 0 {
		t.Errorf("a replay wrote %v (%v)", files, err)
	}
	text, _ := readOptional(t, recording)
	return text
}

// TestPrograms runs every program, and checks that they use every built-in.
func TestPrograms(t *testing.T) {
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
	dir := t.TempDir()
	var lock sync.Mutex
	var modules, recordings strings.Builder
	// A group, so that the parallel programs end before t.Setenv is undone.
	t.Run("programs", func(t *testing.T) {
		for _, base := range programs(t) {
			name := filepath.ToSlash(base)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				program, analyzed := parse(t, base+file.EXTENSION)
				module, err := il.Generate(program, analyzed)
				if err != nil {
					t.Fatal(err)
				}
				lock.Lock()
				modules.WriteString(module.String())
				lock.Unlock()
				path := filepath.Join(dir, strings.ReplaceAll(name, "/", "-")+file.IL_EXTENSION)
				if err := os.WriteFile(path, []byte(module.String()), 0644); err != nil {
					t.Fatal(err)
				}
				var stdout, stderr bytes.Buffer
				err = ilruntime.Run(t.Context(), path, ilruntime.Options{Dir: t.TempDir(), Stdout: &stdout, Stderr: &stderr})
				want, _ := readExpectation(t, base)
				check(t, want, stdout.String(), stderr.String(), err)
				checkEffects(t, base, path, module)
				isRepeatable := il.IsRepeatable(module.Uses())
				checkTrace(t, base, ".trace", ilruntime.Trace{Format: "text"}, isRepeatable, path, stdout.String(), stderr.String(), err)
				checkTrace(t, base, ".explain", ilruntime.Trace{Explain: "text"}, isRepeatable, path, stdout.String(), stderr.String(), err)
				recording := checkReplay(t, path)
				lock.Lock()
				recordings.WriteString(recording)
				lock.Unlock()
				if t.Failed() {
					t.Logf("IL:\n%s", module)
				}
			})
		}
	})
	for _, name := range []string{
		"date.today", "doc.write", "http.admit", "log.error", "log.export", "log.info", "log.warn",
		"math.rand", "time.now", "time.since", "time.sleep",
	} {
		if !strings.Contains(recordings.String(), `{"call":"`+name+`"`) {
			t.Errorf("no recording has %s", name)
		}
	}
	table, _ := readOptional(t, filepath.Join("..", "internal", "pipeline", "il", "builtins.txt"))
	for line := range strings.Lines(table) {
		name, _, ok := strings.Cut(line, "(")
		switch name {
		case "http.serve", "http.send", "mcp.listen", "mcp.prepare", "mcp.respond":
			// They need somebody outside, or can't be recorded. So http_test.go,
			// serve_test.go and tools_test.go cover them.
			continue
		}
		if ok && !strings.HasPrefix(line, ";") && !strings.Contains(modules.String(), " "+name+"(") {
			t.Errorf("no program calls %s", name)
		}
	}
}

func parse(t *testing.T, path string) (*ast.Program, *analyzer.Analyzer) {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	program, _, analyzed, err := script.ParseWithDir(string(source), filepath.Dir(abs), abs)
	if err != nil {
		t.Fatalf("analysis failed: %v", err)
	}
	return program, analyzed
}
