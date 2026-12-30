// Package runtimetest gives tests a caja-rt to run programs on.
package runtimetest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"caja-cli/internal/ilruntime"
)

// Build returns the path of caja-rt, built from runtime/ unless CAJA_RT already
// names one. Without Rust there is nothing to test, so it skips the test.
func Build(t *testing.T) string {
	t.Helper()
	if path := os.Getenv(ilruntime.PathVariable); path != "" {
		return path
	}
	path, err := build()
	if err != nil {
		t.Fatalf("can't build the Caja runtime: %v", err)
	}
	if path == "" {
		t.Skip("Rust is not installed, so the Caja runtime can't be built")
	}
	return keep(t, path)
}

// keep returns another name for the runtime, only for this test. Cargo replaces
// the file each time it builds, even if nothing has changed, and the tests of
// other packages do that while this one runs.
func keep(t *testing.T, path string) string {
	t.Helper()
	link := filepath.Join(t.TempDir(), filepath.Base(path))
	for range 50 {
		err := os.Link(path, link)
		if err == nil {
			return link
		}
		if !errors.Is(err, fs.ErrNotExist) {
			// Such as a temporary folder on another disk.
			return path
		}
		// It is being replaced.
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the Caja runtime is missing: %s", path)
	return ""
}

// build runs cargo once. The path is empty if there is no cargo.
var build = sync.OnceValues(func() (string, error) {
	cargo, err := exec.LookPath("cargo")
	if err != nil {
		home, _ := os.UserHomeDir()
		if cargo, err = exec.LookPath(filepath.Join(home, ".cargo", "bin", "cargo")); err != nil {
			return "", nil
		}
	}
	_, file, _, _ := runtime.Caller(0)
	folder := filepath.Join(filepath.Dir(file), "..", "..", "..", "runtime")
	command := exec.Command(cargo, "build", "--quiet", "--locked")
	command.Dir = folder
	if output, err := command.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w\n%s", err, output)
	}
	name := "caja-rt"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(folder, "target", "debug", name), nil
})
