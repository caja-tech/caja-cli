// Package ilruntime finds and runs caja-rt, the runtime that executes Caja IL.
package ilruntime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"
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

// ExportVariable names the CSV file that a program adds its log.export values to.
const ExportVariable = "CAJA_EXPORT_PATH"

// PortVariable names the port for http.listen.
const PortVariable = "CAJA_HTTP_PORT"

// Options says how to run a program. The zero value is a program without
// arguments, in the current folder.
type Options struct {
	Args []string
	// ProgramOptions come before Args, such as --universe data.json. The
	// runtime checks them.
	ProgramOptions []string
	// Dir is the folder that the program starts in.
	Dir string
	// ExportPath is a CSV file for the values of log.export, if any. It is
	// relative to Dir.
	ExportPath string
	// Port replaces the one that a server chooses, unless it is 0.
	Port int
	// Trace writes down what the program does, if one of its formats is set.
	Trace Trace
	// Record is a file for what the program learns from outside, and Replay one
	// to take that from instead. They are relative to Dir. Set at most one.
	Record, Replay string
	// IsWatched makes a program tell agents that its tools can change. If
	// IsProblem is set, the file says why there is no program, and agents get
	// that as the answer to every call.
	IsWatched, IsProblem bool
	// KeepPath is a file with what the program before this one kept, and for
	// what this one keeps for the next, if any.
	KeepPath       string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// Trace says what to write down about a run. The runtime checks the values.
type Trace struct {
	// Format is text or json, or empty for no trace.
	Format string
	// Explain is a format too. It only shows what led to each logged value and
	// to a failure. Set at most one of the two.
	Explain string
	// File gets the trace instead of standard error. It is relative to Dir.
	File string
	// Only is a function, to leave out what happens elsewhere.
	Only string
	// Limit is the highest number of events, or empty for the usual one.
	Limit string
}

// arguments returns the options for the runtime.
func (t Trace) arguments() []string {
	var arguments []string
	for _, option := range [][2]string{
		{"--trace", t.Format}, {"--explain", t.Explain}, {"--trace-file", t.File}, {"--trace-only", t.Only}, {"--trace-limit", t.Limit},
	} {
		if option[1] != "" {
			arguments = append(arguments, option[0]+"="+option[1])
		}
	}
	return arguments
}

// arguments returns the options for the runtime.
func (o Options) arguments() []string {
	arguments := o.Trace.arguments()
	if o.Record != "" {
		arguments = append(arguments, "--record="+o.Record)
	}
	if o.Replay != "" {
		arguments = append(arguments, "--replay="+o.Replay)
	}
	if o.KeepPath != "" {
		arguments = append(arguments, "--keep="+o.KeepPath)
	}
	for _, option := range []struct {
		name  string
		isSet bool
	}{{"--watched", o.IsWatched}, {"--problem", o.IsProblem}} {
		if option.isSet {
			arguments = append(arguments, option.name)
		}
	}
	return arguments
}

// stopTime is how long a program may take to end after its context is canceled.
// A server uses it to finish the requests it has.
const stopTime = 3 * time.Second

// Run runs an IL file and waits for it to end. It returns an *ExitError if the
// program ran but failed. Canceling the context ends the program.
func Run(ctx context.Context, file string, options Options) error {
	path, err := Locate()
	if err != nil {
		return err
	}
	// Both would be looked for in Dir otherwise.
	if file, err = filepath.Abs(file); err != nil {
		return err
	}
	if path, err = filepath.Abs(path); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, slices.Concat(options.arguments(), []string{file}, options.ProgramOptions, options.Args)...)
	cmd.Cancel = func() error {
		if cmd.Process.Signal(syscall.SIGTERM) != nil {
			// Windows can't send it.
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = stopTime
	cmd.Dir = options.Dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = options.Stdin, options.Stdout, options.Stderr
	cmd.Env = cmd.Environ()
	if options.ExportPath != "" {
		cmd.Env = append(cmd.Env, ExportVariable+"="+options.ExportPath)
	}
	if options.Port != 0 {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d", PortVariable, options.Port))
	}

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
