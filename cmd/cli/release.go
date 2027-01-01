package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/project"
)

// NewReleaseCmd creates the 'release' command, which is 'build' for a program
// whose tests pass.
func NewReleaseCmd() (*cobra.Command, error) {
	cmd := &cobra.Command{
		Use:   "release",
		Short: "compile a caja script to an executable, if all of its tests pass",
		Long: `Do the same as 'caja build', but only if all tests of the program pass. The
executable then says that it is a release, where it describes its domains.

Its tests are the files that end with ` + testSuffix + ` and import one of its
modules, directly or through others. They are in the folder of the script, or of
` + project.ManifestFile + `, or below. There has to be at least one. Each
has to be able to fail, and can't depend on what is outside, such as the time.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			filePath, _ := cmd.Flags().GetString("file")
			filePath, manifest, err := resolveProjectContext(filePath)
			if err != nil {
				return err
			}
			if filePath == "" {
				_ = cmd.Help()
				return fmt.Errorf("the --file flag is required to release a script (or run this from a directory containing %s)", project.ManifestFile)
			}
			limit, _ := cmd.Flags().GetDuration("timeout")
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			passed, err := testProgram(ctx, cmd.OutOrStdout(), filePath, limit)
			if err != nil {
				return err
			}
			return build(cmd, filePath, manifest, func(filePath string) (*il.Module, error) {
				return compileBy(filePath, os.Stdout, func(program *ast.Program, a *analyzer.Analyzer) (*il.Module, error) {
					return il.GenerateRelease(program, a, passed)
				})
			})
		},
	}
	addBuildFlags(cmd)
	cmd.Flags().Duration("timeout", time.Minute, "How long all tests together may take")
	return cmd, nil
}

// testProgram runs the tests of a program, and returns how many files have
// them. It fails if they don't all pass, or if there are none.
func testProgram(ctx context.Context, w io.Writer, filePath string, limit time.Duration) (int, error) {
	module, err := compile(filePath)
	if err != nil {
		return 0, err
	}
	root, err := projectRoot(filePath)
	if err != nil {
		return 0, err
	}
	own, err := ownFiles(module, filePath, root)
	if err != nil {
		return 0, err
	}
	found, err := findTests([]string{root})
	if err != nil {
		return 0, err
	}
	compiled := compileTests(found)
	tests := map[string]*compiledTest{}
	var paths []string
	for i, path := range found {
		test := compiled[i]
		if test.err == nil {
			files, err := ownFiles(test.module, path, root)
			if err != nil {
				return 0, err
			}
			if !slices.ContainsFunc(files, func(file string) bool { return slices.Contains(own, file) }) {
				continue
			}
		}
		// One that doesn't compile could be for this program.
		path = shortPath(path)
		paths = append(paths, path)
		tests[path] = test
	}
	if len(paths) == 0 {
		return 0, fmt.Errorf("nothing was built, because this program has no tests: no file in %s that ends with %s imports one of its modules. 'caja build' makes an executable without tests", root, testSuffix)
	}

	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err = runTests(ctx, w, paths, false, func(ctx context.Context, path string) testRun {
		test := tests[path]
		if test.err == nil {
			test.err = test.problem()
		}
		if test.err != nil {
			_, _ = fmt.Fprintln(&test.output, test.err)
			return testRun{test.output.Bytes(), test.err}
		}
		return runCompiledTest(ctx, path, test.module)
	})
	var exit *ilruntime.ExitError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded) && errors.Is(err, errStopped):
		return 0, fmt.Errorf("nothing was built, because the tests took longer than %s. --timeout gives them more", limit)
	case errors.As(err, &exit):
		return 0, errors.New("nothing was built, because not all tests pass")
	case err != nil:
		return 0, err
	}
	return len(paths), nil
}

// compiledTest is a file with tests, and what is wrong with its source if
// anything is.
type compiledTest struct {
	module *il.Module
	output bytes.Buffer
	err    error
}

// compileTests compiles several files at the same time.
func compileTests(paths []string) []*compiledTest {
	tests := make([]*compiledTest, len(paths))
	free := make(chan struct{}, runtime.NumCPU())
	var all sync.WaitGroup
	for i, path := range paths {
		tests[i] = &compiledTest{}
		free <- struct{}{}
		all.Go(func() {
			tests[i].module, tests[i].err = compileWith(path, &tests[i].output)
			<-free
		})
	}
	all.Wait()
	return tests
}

// problem tells why a test says nothing about the program.
func (t *compiledTest) problem() error {
	var outside []string
	canFail := false
	for _, use := range t.module.Uses() {
		if use.Effect == il.ProgramEffect {
			canFail = true
		}
		if il.LearnsFromOutside(use.Effect) {
			outside = append(outside, fmt.Sprintf("\n  %s  %s:%d", use.Effect, t.module.Files[use.File], use.Line))
		}
	}
	if len(outside) > 0 {
		return errors.New("error: a release can't rely on this test, because it can depend on what is outside:" + strings.Join(outside, "") + "\nSuggestion: keep what it tests in a module that doesn't need this")
	}
	if !canFail {
		return errors.New("error: this test can't fail, because it never gets to program.fail. Suggestion: end it with report([...]) of @caja/test")
	}
	return nil
}

// projectRoot returns the folder that a script's tests are in, or below: the
// closest one with a manifest, or else that of the script.
func projectRoot(filePath string) (string, error) {
	folder, err := filepath.Abs(filepath.Dir(filePath))
	if err != nil {
		return "", err
	}
	for parent := folder; ; parent = filepath.Dir(parent) {
		if _, err := os.Stat(filepath.Join(parent, project.ManifestFile)); err == nil {
			return parent, nil
		}
		if parent == filepath.Dir(parent) {
			return folder, nil
		}
	}
}

// ownFiles returns the source files of a compiled script that belong to the
// project in root, without those of packages.
func ownFiles(module *il.Module, filePath, root string) ([]string, error) {
	folder, err := filepath.Abs(filepath.Dir(filePath))
	if err != nil {
		return nil, err
	}
	var files []string
	for _, name := range module.Files {
		path := filepath.Join(folder, filepath.FromSlash(name))
		relative, err := filepath.Rel(root, path)
		if err != nil || !filepath.IsLocal(relative) || slices.Contains(strings.Split(relative, string(filepath.Separator)), "node_modules") {
			continue
		}
		files = append(files, path)
	}
	return files, nil
}

// shortPath returns a path as seen from the current folder, if it is below.
func shortPath(path string) string {
	here, err := os.Getwd()
	if err != nil {
		return path
	}
	if relative, err := filepath.Rel(here, path); err == nil && filepath.IsLocal(relative) {
		return relative
	}
	return path
}
