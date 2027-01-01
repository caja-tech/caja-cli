package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/project"
)

// testSuffix ends the names of the scripts that 'caja test' runs.
const testSuffix = ".test" + file.EXTENSION

// NewTestCmd creates the 'test' command. It only runs scripts and looks at how
// they end, so it works with any library for tests.
func NewTestCmd() (*cobra.Command, error) {
	cmd := &cobra.Command{
		Use:   "test [file or folder]...",
		Short: "run the scripts that test others, whose names end with " + testSuffix,
		Long: `Run every script whose name ends with ` + testSuffix + `, in the current folder and
below it, or only those in the given files and folders. It leaves out
node_modules, ` + project.OutputDir + ` and hidden folders.

A test fails if its script does: with program.fail, as report of @caja/test
does, with another error, or because it doesn't compile.`,
		Example: `  caja test
  caja test cart.test.caja
  caja test --verbose shop`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				args = []string{"."}
			}
			paths, err := findTests(args)
			if err != nil {
				return err
			}
			if len(paths) == 0 {
				return fmt.Errorf("there are no tests here: no name ends with %s", testSuffix)
			}
			if _, err := ilruntime.Locate(); err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			isVerbose, _ := cmd.Flags().GetBool("verbose")
			return runTests(ctx, cmd.OutOrStdout(), paths, isVerbose, runTest)
		},
	}
	cmd.Flags().BoolP("verbose", "v", false, "Show what the tests print also if they pass")
	return cmd, nil
}

// findTests returns the scripts in the given folders that are tests, and the
// given files, each once.
func findTests(places []string) ([]string, error) {
	var paths []string
	for _, place := range places {
		info, err := os.Stat(place)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			paths = append(paths, filepath.Clean(place))
			continue
		}
		err = filepath.WalkDir(place, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := entry.Name()
			if entry.IsDir() {
				if path != place && (name == "node_modules" || name == project.OutputDir || strings.HasPrefix(name, ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(name, testSuffix) {
				paths = append(paths, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

// errStopped says that not every test could end.
var errStopped = errors.New("stopped")

// testRun is how the script of a test ended.
type testRun struct {
	output []byte
	err    error
}

// runTests runs several scripts at the same time, and tells about them in
// order, each as soon as those before it are done.
func runTests(ctx context.Context, w io.Writer, paths []string, isVerbose bool, runTest func(ctx context.Context, path string) testRun) error {
	runs := make([]chan testRun, len(paths))
	for i := range runs {
		runs[i] = make(chan testRun, 1)
	}
	free := make(chan struct{}, runtime.NumCPU())
	go func() {
		for i, path := range paths {
			free <- struct{}{}
			go func() {
				runs[i] <- runTest(ctx, path)
				<-free
			}()
		}
	}()
	failed := 0
	for i, path := range paths {
		run := <-runs[i]
		if run.err != nil && ctx.Err() != nil {
			// Each script that runs still has to end.
			_, _ = fmt.Fprintf(w, "stopped %s\n", path)
			continue
		}
		result := "ok    "
		if run.err != nil {
			result = "failed"
			failed++
		}
		_, _ = fmt.Fprintf(w, "%s  %s\n", result, path)
		if run.err != nil || isVerbose {
			for line := range bytes.Lines(run.output) {
				_, _ = fmt.Fprintf(w, "    %s\n", bytes.TrimRight(line, "\r\n"))
			}
		}
	}
	if ctx.Err() != nil {
		return errStopped
	}
	noun := "files"
	if len(paths) == 1 {
		noun = "file"
	}
	if failed > 0 {
		_, _ = fmt.Fprintf(w, "\n%d of %d %s failed\n", failed, len(paths), noun)
		return &ilruntime.ExitError{Code: 1}
	}
	_, _ = fmt.Fprintf(w, "\n%d %s passed\n", len(paths), noun)
	return nil
}

func runTest(ctx context.Context, path string) testRun {
	if ctx.Err() != nil {
		return testRun{err: ctx.Err()}
	}
	var output bytes.Buffer
	module, err := compileWith(path, &output)
	if err != nil {
		_, _ = fmt.Fprintln(&output, err)
		return testRun{output.Bytes(), err}
	}
	return runCompiledTest(ctx, path, module)
}

func runCompiledTest(ctx context.Context, path string, module *il.Module) testRun {
	var output bytes.Buffer
	err := runProgramWith(ctx, path, []byte(module.String()), ilruntime.Options{Stdout: &output, Stderr: &output})
	// The runtime has already said what is wrong with the script, but not why
	// it couldn't start.
	var exit *ilruntime.ExitError
	if err != nil && !errors.As(err, &exit) {
		_, _ = fmt.Fprintln(&output, err)
	}
	return testRun{output.Bytes(), err}
}
