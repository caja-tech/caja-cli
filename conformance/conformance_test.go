// Package conformance runs every program under conformance/ and compares what
// it prints with a hand-written expectation. See README.md for the layout.
package conformance

import (
	"bytes"
	"errors"
	"go/format"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime"
	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/compiler"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/script"
	"caja-cli/internal/toolchain"
)

// helperDir holds modules that programs import; they aren't programs.
const helperDir = "lib"

// TestMain makes the Go backend agree with the other about the time zone, which
// it takes from the machine.
func TestMain(m *testing.M) {
	os.Setenv("TZ", "UTC")
	os.Exit(m.Run())
}

// expectation is what one backend must do with a program.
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
		if d.IsDir() && d.Name() == helperDir {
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
// for, an expectation left behind by a renamed program, and a Go-specific
// expectation that no longer differs from the shared one.
func TestExpectationsAreComplete(t *testing.T) {
	known := map[string]bool{}
	for _, base := range programs(t) {
		known[base] = true
		shared, ok := readExpectation(t, base)
		if !ok {
			t.Errorf("%s%s has no .stdout or .trap file", base, file.EXTENSION)
		}
		if goOnly, ok := readExpectation(t, base+".go"); ok &&
			goOnly.stdout == shared.stdout && strings.Join(goOnly.trap, "\n") == strings.Join(shared.trap, "\n") {
			t.Errorf("%s has a Go expectation identical to the shared one; delete it", base)
		}
	}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := filepath.Ext(path)
		if ext != ".stdout" && ext != ".trap" {
			return nil
		}
		if base := strings.TrimSuffix(strings.TrimSuffix(path, ext), ".go"); !known[base] {
			t.Errorf("%s belongs to no program", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestGoBackend runs every program on the Go backend. A program whose Go
// behaviour deliberately differs from the IL has .go.stdout / .go.trap files.
func TestGoBackend(t *testing.T) {
	// Resolved once up front, so parallel programs can't race to download it.
	if _, err := toolchain.EnsureToolchain(); err != nil {
		t.Fatal(err)
	}
	for _, base := range programs(t) {
		t.Run(filepath.ToSlash(base), func(t *testing.T) {
			t.Parallel()
			want, ok := readExpectation(t, base+".go")
			if !ok {
				want, _ = readExpectation(t, base)
			}
			stdout, stderr, runErr := runOnGo(t, base+file.EXTENSION)
			check(t, want, stdout, stderr, runErr)
		})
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

func runOnGo(t *testing.T, path string) (string, string, error) {
	t.Helper()
	program, analyzed := parse(t, path)
	goCode, err := compiler.Transpile(program, analyzed, compiler.TranspileOptions{})
	if err != nil {
		t.Fatalf("transpilation failed: %v", err)
	}
	formatted, err := format.Source([]byte(goCode))
	if err != nil {
		t.Fatalf("generated Go is invalid: %v\n%s", err, goCode)
	}
	var stdout, stderr bytes.Buffer
	err = compiler.Run(string(formatted), nil, nil, &stdout, &stderr)
	return strings.ReplaceAll(stdout.String(), "\r\n", "\n"), stderr.String(), err
}

// pendingFile lists the programs that use features the IL backend doesn't have
// yet. The list may only shrink.
const pendingFile = "il_pending.txt"

// TestILBackend runs every program on the Caja runtime, except the pending
// ones, which must fail because of an unsupported feature and nothing else.
func TestILBackend(t *testing.T) {
	text, _ := readOptional(t, pendingFile)
	pending := map[string]bool{}
	for _, name := range strings.Fields(text) {
		pending[name] = true
	}
	t.Setenv(ilruntime.PathVariable, buildRuntime(t))
	dir := t.TempDir()
	var modules strings.Builder
	// A group, so that the parallel programs end before t.Setenv is undone.
	t.Run("programs", func(t *testing.T) {
		for _, base := range programs(t) {
			name := filepath.ToSlash(base)
			isPending := pending[name]
			delete(pending, name)
			t.Run(name, func(t *testing.T) {
				program, analyzed := parse(t, base+file.EXTENSION)
				module, err := il.Generate(program, analyzed)
				var unsupported *il.UnsupportedError
				if isPending {
					if !errors.As(err, &unsupported) {
						t.Fatalf("remove it from %s: it compiles now, or fails for another reason (%v)", pendingFile, err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				modules.WriteString(module.String())
				path := filepath.Join(dir, strings.ReplaceAll(name, "/", "-")+file.IL_EXTENSION)
				if err := os.WriteFile(path, []byte(module.String()), 0644); err != nil {
					t.Fatal(err)
				}
				var stdout, stderr bytes.Buffer
				err = ilruntime.Run(path, ilruntime.Options{Dir: t.TempDir(), Stdout: &stdout, Stderr: &stderr})
				want, _ := readExpectation(t, base)
				check(t, want, stdout.String(), stderr.String(), err)
				if t.Failed() {
					t.Logf("IL:\n%s", module)
				}
			})
		}
	})
	for name := range pending {
		t.Errorf("%s lists %s, which doesn't exist", pendingFile, name)
	}
	table, _ := readOptional(t, filepath.Join("..", "internal", "pipeline", "il", "builtins.txt"))
	for line := range strings.Lines(table) {
		name, _, ok := strings.Cut(line, "(")
		if ok && !strings.HasPrefix(line, ";") && !strings.Contains(modules.String(), " "+name+"(") {
			t.Errorf("no program calls %s", name)
		}
	}
}

// buildRuntime returns the path of caja-rt, built from runtime/ unless CAJA_RT
// already names one. Without Rust there is nothing to test.
func buildRuntime(t *testing.T) string {
	t.Helper()
	if path := os.Getenv(ilruntime.PathVariable); path != "" {
		return path
	}
	cargo, err := exec.LookPath("cargo")
	if err != nil {
		home, _ := os.UserHomeDir()
		if cargo, err = exec.LookPath(filepath.Join(home, ".cargo", "bin", "cargo")); err != nil {
			t.Skip("Rust is not installed, so the Caja runtime can't be built")
		}
	}
	build := exec.Command(cargo, "build", "--quiet", "--locked")
	build.Dir = filepath.Join("..", "runtime")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("can't build the Caja runtime: %v\n%s", err, output)
	}
	name := "caja-rt"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path, err := filepath.Abs(filepath.Join(build.Dir, "target", "debug", name))
	if err != nil {
		t.Fatal(err)
	}
	return path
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
