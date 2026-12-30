package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/watch"

	"github.com/spf13/cobra"
)

// watchInterval is how often --watch looks for changes.
const watchInterval = 200 * time.Millisecond

func addWatchFlag(cmd *cobra.Command) {
	cmd.Flags().BoolP("watch", "w", false, "Start again when the script or a module that it imports changes")
	// Each start would replace the recording, or be different from it.
	cmd.MarkFlagsMutuallyExclusive("watch", "record")
	cmd.MarkFlagsMutuallyExclusive("watch", "replay")
}

// runScript runs a script once, or with --watch after each change too.
func runScript(cmd *cobra.Command, filePath string, options ilruntime.Options) error {
	if isWatching, _ := cmd.Flags().GetBool("watch"); isWatching {
		return watchScript(filePath, options, generateIL)
	}
	return runIL(filePath, options)
}

// watchScript runs a script, and again whenever its source changes, until a
// signal ends it. Code that doesn't compile leaves the last program running.
func watchScript(filePath string, options ilruntime.Options, compile func(string) ([]byte, error)) error {
	if _, err := os.Stat(filePath); err != nil {
		return fmt.Errorf("failed to read file '%s': %w", filePath, err)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()

	source := watch.New(filePath)
	var program *watchedProgram
	defer func() { program.stop() }()
	start := func() {
		compiled, err := compile(filePath)
		switch {
		case err == nil:
			program.stop()
			program = startWatched(filePath, compiled, options)
		case program.isRunning():
			notify("%v. The program from before the change is still running", err)
		default:
			notify("%v. Waiting for a change", err)
		}
	}
	start()
	for {
		select {
		case s := <-signals:
			program.stop()
			// What a shell reports for a program that a signal ended.
			return &ilruntime.ExitError{Code: 128 + int(s.(syscall.Signal))}
		case err := <-program.finished():
			program = nil
			var exit *ilruntime.ExitError
			if errors.As(err, &exit) && len(options.Args) > 0 {
				// It answered a question, and the code is a part of that.
				notify("exit code %d. Waiting for a change", exit.Code)
			} else if err != nil {
				notify("the program failed: %v. Waiting for a change", err)
			} else {
				notify("the program ended. Waiting for a change")
			}
		case <-ticker.C:
			if changed := source.Changed(); len(changed) > 0 {
				notify("%s changed", fileNames(filepath.Dir(filePath), changed))
				start()
			}
		}
	}
}

// notify tells what --watch does. Standard output is only for the program.
func notify(format string, values ...any) {
	fmt.Fprintf(os.Stderr, "[watch] "+format+"\n", values...)
}

func fileNames(folder string, paths []string) string {
	names := make([]string, len(paths))
	for i, path := range paths {
		names[i] = path
		if name, err := filepath.Rel(folder, path); err == nil {
			names[i] = name
		}
	}
	return strings.Join(names, ", ")
}

// watchedProgram is a program that runs in the background. A nil one has ended.
type watchedProgram struct {
	cancel context.CancelFunc
	ended  chan error
}

func startWatched(filePath string, program []byte, options ilruntime.Options) *watchedProgram {
	ctx, cancel := context.WithCancel(context.Background())
	started := &watchedProgram{cancel: cancel, ended: make(chan error, 1)}
	go func() {
		defer cancel()
		started.ended <- runProgram(ctx, filePath, program, options)
	}()
	return started
}

// finished receives the result once the program has ended by itself.
func (p *watchedProgram) finished() <-chan error {
	if p == nil {
		return nil
	}
	return p.ended
}

func (p *watchedProgram) isRunning() bool { return p != nil && len(p.ended) == 0 }

// stop ends the program, and waits until it has. Then its port is free too.
func (p *watchedProgram) stop() {
	if p == nil {
		return
	}
	p.cancel()
	// Put it back, since this can be called again.
	p.ended <- <-p.ended
}
