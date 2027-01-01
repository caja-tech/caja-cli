package ilruntime

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLocate(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "nothing-here")
	t.Setenv(PathVariable, missing)
	if _, err := Locate(); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("a missing %s: got %v, want an error naming the path", PathVariable, err)
	}
	t.Setenv(PathVariable, dir)
	if _, err := Locate(); err == nil {
		t.Errorf("%s set to a directory was accepted", PathVariable)
	}

	name := "caja-rt"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(dir, name)
	if _, err := locateIn(dir); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("a missing runtime: got %v, want an error naming %s", err, path)
	}
	if err := os.WriteFile(path, nil, 0755); err != nil {
		t.Fatal(err)
	}
	if got, err := locateIn(dir); err != nil || got != path {
		t.Errorf("got %q, %v, want %q", got, err, path)
	}
}

// TestRun uses a script in place of the runtime, to see what reaches it.
func TestRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	file, err := filepath.Abs("a.cajail")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(t.TempDir(), "fake")
	t.Setenv(PathVariable, fake)
	run := func(script string) (string, string, error) {
		if err := os.WriteFile(fake, []byte("#!/bin/sh\n"+script), 0755); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		err := Run(t.Context(), "a.cajail", Options{
			Args: []string{"--flag", "two words"}, Dir: dir, ExportPath: "data.csv",
			Trace:  Trace{Format: "json", Explain: "text", File: "a trace", Only: "f", Limit: "5"},
			Record: "a record", Replay: "a replay",
			Stdin: strings.NewReader("input"), Stdout: &stdout, Stderr: &stderr,
		})
		return stdout.String(), stderr.String(), err
	}

	stdout, stderr, err := run(`printf '%s|' "$@" "$(pwd -P)" "$CAJA_EXPORT_PATH"; cat; echo oops >&2`)
	if err != nil || stdout != "--trace=json|--explain=text|--trace-file=a trace|--trace-only=f|--trace-limit=5|--record=a record|--replay=a replay|"+file+"|--flag|two words|"+dir+"|data.csv|input" || stderr != "oops\n" {
		t.Errorf("got %q, %q, %v", stdout, stderr, err)
	}
	for script, want := range map[string]int{"exit 3": 3, "kill -TERM $$": 143} {
		_, _, err := run(script)
		var exit *ExitError
		if !errors.As(err, &exit) || exit.Code != want {
			t.Errorf("%s: got %v, want exit code %d", script, err, want)
		}
	}
}
