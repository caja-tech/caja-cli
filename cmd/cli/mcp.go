package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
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

// askMCP lets an agent ask a script over MCP, on standard input and output. The
// agent stays connected while somebody changes the script: the runtime reads
// its file again when this writes a new one.
//
// Each request passes through here, so that the files can be compared before
// the runtime sees it. An answer from rules that have already changed would
// mislead the agent, more than one that takes a moment longer.
func askMCP(filePath string, args []string) error {
	if _, err := os.Stat(filePath); err != nil {
		return fmt.Errorf("failed to read file '%s': %w", filePath, err)
	}
	dir, err := os.MkdirTemp("", "caja-mcp-*")
	if err != nil {
		return fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, strings.TrimSuffix(filepath.Base(filePath), file.EXTENSION)+file.IL_EXTENSION)
	source := watch.New(filePath)
	if err := writeModel(path, filePath); err != nil {
		return err
	}
	input, requests, err := os.Pipe()
	if err != nil {
		return err
	}
	defer input.Close()
	go func() {
		// The runtime ends when its input does.
		defer requests.Close()
		if err := passRequests(os.Stdin, requests, source, func() error { return writeModel(path, filePath) }); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	return ilruntime.Run(context.Background(), path, ilruntime.Options{
		Args: args, Reload: true, Stdin: input, Stdout: os.Stdout, Stderr: os.Stderr,
	})
}

// passRequests copies lines, and calls update before the first one after a
// change of the source, or soon after the change if there is no line.
func passRequests(from io.Reader, to io.Writer, source *watch.Source, update func() error) error {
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
		if len(source.Changed()) > 0 {
			if err := update(); err != nil {
				return err
			}
			line = append([]byte(changedMessage), line...)
		}
		if _, err := to.Write(line); err != nil {
			// The runtime has ended, and has said why.
			return nil
		}
	}
}

// writeModel compiles a script for the runtime. If that fails, the file has the
// reason instead, which becomes the answer to every question.
func writeModel(path, filePath string) error {
	var report bytes.Buffer
	program, err := compileOracleWith(filePath, &report)
	if err != nil {
		var problem strings.Builder
		fmt.Fprintf(&problem, "nothing can be asked until this is fixed: %v", err)
		if report.Len() > 0 {
			problem.WriteString("\n" + report.String())
		}
		program = []byte(problem.String())
	}
	// In one step, so that the runtime never reads half of it.
	next := path + ".next"
	return errors.Join(os.WriteFile(next, program, 0600), os.Rename(next, path))
}
