// Package ilruntime finds and runs caja-rt, the runtime that executes Caja IL.
package ilruntime

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
)

// PathVariable overrides where the runtime is, for development.
const PathVariable = "CAJA_RT"

// ExitError reports that the program ended with a non-zero exit code. The
// runtime has already told the user why.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

// Locate returns the runtime's path: CAJA_RT if set, otherwise caja-rt next to
// this executable. It never searches PATH, which could hold another version.
func Locate() (string, error) {
	if path := os.Getenv(PathVariable); path != "" {
		if err := checkFile(path); err != nil {
			return "", fmt.Errorf("%s points to a runtime that can't be used: %w", PathVariable, err)
		}
		return path, nil
	}
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		return "", fmt.Errorf("can't tell where caja is installed: %w", err)
	}
	return locateIn(filepath.Dir(executable))
}

func locateIn(dir string) (string, error) {
	name := "caja-rt"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(dir, name)
	if err := checkFile(path); err != nil {
		return "", fmt.Errorf("the Caja runtime is missing (set %s to use another path): %w", PathVariable, err)
	}
	return path, nil
}

func checkFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%s is a directory", path)
	}
	return nil
}

// Run runs an IL file and waits for it to end. It returns an *ExitError if the
// program ran but failed.
func Run(file string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	path, err := Locate()
	if err != nil {
		return err
	}
	cmd := exec.Command(path, append([]string{file}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr

	// Leave it to the program to decide what a signal does.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start the Caja runtime: %w", err)
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case s := <-signals:
				// It fails if the program has just ended, which is fine.
				_ = cmd.Process.Signal(s)
			case <-done:
				return
			}
		}
	}()

	err = cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		// What a shell reports for a program killed by a signal.
		return &ExitError{Code: 128 + int(status.Signal())}
	}
	return &ExitError{Code: exit.ExitCode()}
}
