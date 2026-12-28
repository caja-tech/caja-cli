// Package conformance runs every program under conformance/ and compares what
// it prints with a hand-written expectation. See README.md for the layout.
package conformance

import (
	"bytes"
	"go/format"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"caja-cli/internal/file"
	"caja-cli/internal/pipeline/compiler"
	"caja-cli/internal/script"
	"caja-cli/internal/toolchain"
)

// helperDir holds modules that programs import; they aren't programs.
const helperDir = "lib"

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
	goCode, err := compiler.Transpile(program, analyzed, compiler.TranspileOptions{PrintResult: true})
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
