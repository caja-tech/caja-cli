package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime"
	"caja-cli/internal/watch"
)

// model is the compiled form of a script, in a file that the runtime reads again
// when it has changed. So whoever asks stays connected while somebody changes
// the script.
//
// The runtime only sees a question after the files were compared. An answer
// from rules that have already changed would mislead an agent, more than one
// that takes a moment longer.
type model struct {
	script string
	// path is the file for the runtime, in a folder of its own.
	path   string
	source *watch.Source
}

func newModel(script string) (*model, error) {
	if _, err := os.Stat(script); err != nil {
		return nil, fmt.Errorf("failed to read file '%s': %w", script, err)
	}
	dir, err := os.MkdirTemp("", "caja-ask-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp directory: %w", err)
	}
	name := strings.TrimSuffix(filepath.Base(script), file.EXTENSION) + file.IL_EXTENSION
	m := &model{script: script, path: filepath.Join(dir, name), source: watch.New(script)}
	if err := m.write(); err != nil {
		m.remove()
		return nil, err
	}
	return m, nil
}

func (m *model) remove() { _ = os.RemoveAll(filepath.Dir(m.path)) }

// update writes the file again if the script has changed, and returns whether
// it has.
func (m *model) update() (bool, error) {
	if len(m.source.Changed()) == 0 {
		return false, nil
	}
	return true, m.write()
}

// write compiles the script. If that fails, the file has the reason instead,
// which becomes the answer to every question.
func (m *model) write() error {
	var report bytes.Buffer
	module, err := compileOracle(m.script, &report)
	var program []byte
	if err == nil {
		program = []byte(module.String())
	} else {
		var problem strings.Builder
		fmt.Fprintf(&problem, "nothing can be asked until this is fixed: %v", err)
		if report.Len() > 0 {
			problem.WriteString("\n" + report.String())
		}
		program = []byte(problem.String())
	}
	// In one step, so that the runtime never reads half of it.
	next := m.path + ".next"
	if err := os.WriteFile(next, program, 0600); err != nil {
		return err
	}
	return os.Rename(next, m.path)
}

// askServe answers questions about a script over HTTP. Before each answer, the
// runtime writes a line and waits for one, so that this can look for changes.
func askServe(filePath string, args []string) error {
	m, err := newModel(filePath)
	if err != nil {
		return err
	}
	defer m.remove()
	input, answers, err := os.Pipe()
	if err != nil {
		return err
	}
	defer input.Close()
	checks, output, err := os.Pipe()
	if err != nil {
		return err
	}
	defer checks.Close()
	defer output.Close()
	go func() {
		// The runtime ends when its input does.
		defer answers.Close()
		for scanner := bufio.NewScanner(checks); scanner.Scan(); {
			if _, err := m.update(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return
			}
			if _, err := io.WriteString(answers, "\n"); err != nil {
				return
			}
		}
	}()
	return ilruntime.Run(context.Background(), m.path, ilruntime.Options{
		Args: args, Reload: true, Stdin: input, Stdout: output, Stderr: os.Stderr,
	})
}
