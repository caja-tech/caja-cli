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
	"strconv"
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
	return path
}

// keep returns another name for the runtime, only for this process. Cargo
// replaces the file each time it builds, even if nothing has changed, and the
// tests of other packages do that while this one runs.
//
// All tests share the name, and none removes it: macOS sometimes kills a
// program that starts while another name of the same file disappears.
func keep(path string) (string, error) {
	folder := filepath.Join(filepath.Dir(path), "tests")
	removeOld(folder)
	link := filepath.Join(folder, strconv.Itoa(os.Getpid()), filepath.Base(path))
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		return "", err
	}
	// An earlier process may have had the same number.
	if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	for range 50 {
		err := os.Link(path, link)
		if err == nil {
			return link, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			// This disk may have no links.
			return path, nil
		}
		// It is being replaced.
		time.Sleep(10 * time.Millisecond)
	}
	return "", fmt.Errorf("the Caja runtime is missing: %s", path)
}

// removeOld removes the names that earlier processes left. No test runs for an
// hour.
func removeOld(folder string) {
	entries, _ := os.ReadDir(folder)
	for _, entry := range entries {
		info, err := entry.Info()
		if err == nil && time.Since(info.ModTime()) > time.Hour {
			_ = os.RemoveAll(filepath.Join(folder, entry.Name()))
		}
	}
}

// build runs cargo once for this process. The path is empty if there is no cargo.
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
	return keep(filepath.Join(folder, "target", "debug", name))
})
