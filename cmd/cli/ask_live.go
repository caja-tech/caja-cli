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
	"time"

	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime"
	"caja-cli/internal/watch"
)

// changedMessage tells the runtime that its file is another one now. Without
// it, the runtime would only notice at the next request.
const changedMessage = `{"jsonrpc":"2.0","method":"notifications/caja/changed"}` + "\n"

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
	program, err := compileOracleWith(m.script, &report)
	if err != nil {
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

// askMCP lets an agent ask a script over MCP, on standard input and output.
// Each message passes through here.
func askMCP(filePath string, args []string) error {
	m, err := newModel(filePath)
	if err != nil {
		return err
	}
	defer m.remove()
	input, requests, err := os.Pipe()
	if err != nil {
		return err
	}
	defer input.Close()
	go func() {
		// The runtime ends when its input does.
		defer requests.Close()
		if err := passRequests(os.Stdin, requests, m.update); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	return ilruntime.Run(context.Background(), m.path, ilruntime.Options{
		Args: args, Reload: true, Stdin: input, Stdout: os.Stdout, Stderr: os.Stderr,
	})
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

// passRequests copies lines, and calls update before the first one after a
// change of the source, or soon after the change if there is no line.
func passRequests(from io.Reader, to io.Writer, update func() (bool, error)) error {
	lines := make(chan []byte)
	go func() {
		defer close(lines)
		for reader := bufio.NewReader(from); ; {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		var line []byte
		select {
		case next, isOpen := <-lines:
			if !isOpen {
				return nil
			}
			line = next
		case <-ticker.C:
		}
		hasChanged, err := update()
		if err != nil {
			return err
		}
		if hasChanged {
			line = append([]byte(changedMessage), line...)
		}
		if _, err := to.Write(line); err != nil {
			// The runtime has ended, and has said why.
			return nil
		}
	}
}
