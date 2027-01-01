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
	"slices"
	"strings"
	"syscall"
	"time"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/il"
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
		return watchScript(filePath, options, compileWith)
	}
	return runIL(filePath, options)
}

// agentPatience is how long a program may take, after a change, to answer the
// calls that it has.
const agentPatience = 5 * time.Second

// watcher runs a script, and again whenever its source changes.
type watcher struct {
	filePath string
	options  ilruntime.Options
	compile  func(filePath string, report io.Writer) (*il.Module, error)
	source   *watch.Source
	program  *watchedProgram
	// agent is there once an agent could be connected.
	agent *agentConnection
	// hasAgent is set once one was: it has said something, or the program was
	// for one. From then on, standard output is only for it.
	hasAgent bool
	// isAlone is set when the agent is gone. A program that was only for it
	// ends then, and one with a server goes on.
	isAlone bool
	// isServingDomains is set while the program answers questions about its
	// domains over HTTP.
	isServingDomains bool
}

// watchScript runs a script, and again whenever its source changes, until a
// signal ends it. Code that doesn't compile leaves the last program running,
// unless others ask that about its domains, since the rules from before could
// mislead them. An agent gets the errors as the answer to every call, and a
// server stops. It also ends when its agent is gone and nothing else runs.
func watchScript(filePath string, options ilruntime.Options, compile func(string, io.Writer) (*il.Module, error)) error {
	if _, err := os.Stat(filePath); err != nil {
		return fmt.Errorf("failed to read file '%s': %w", filePath, err)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()

	// Questions from the command line change nothing that could be kept.
	if len(options.Args) == 0 {
		// Only this user can read the folder.
		folder, err := os.MkdirTemp("", "caja-watch-*")
		if err != nil {
			return fmt.Errorf("failed to create temp directory: %w", err)
		}
		defer os.RemoveAll(folder)
		options.KeepPath = filepath.Join(folder, "kept")
	}
	w := &watcher{filePath: filePath, options: options, compile: compile, source: watch.New(filePath)}
	defer func() { w.program.stop() }()
	// A question from the command line isn't for agents. And reading from a
	// terminal could stop a program in the background.
	if len(options.Args) == 0 && !isTerminal(os.Stdin) {
		w.agent = connectAgent(os.Stdin, os.Stdout)
	}
	if err := w.start(); err != nil {
		return err
	}
	for {
		select {
		case s := <-signals:
			w.program.stop()
			// What a shell reports for a program that a signal ended.
			return &ilruntime.ExitError{Code: 128 + int(s.(syscall.Signal))}
		case result := <-w.program.finished():
			if w.isAlone {
				isProblem := w.program.isProblem
				w.program = nil
				if result == nil || isProblem || !w.isServingDomains {
					return result
				}
				// Others use it over HTTP, and what it has kept is still here.
				notify("the program failed: %v. Waiting for a change", result)
				continue
			}
			if err := w.finish(result); err != nil {
				return err
			}
		case line, isOpen := <-w.agentLines():
			if !isOpen {
				if !w.hangUp() {
					return nil
				}
				continue
			}
			// First, so that no answer comes from code that has changed.
			if err := w.update(); err != nil {
				return err
			}
			if err := w.pass(line); err != nil {
				return err
			}
		case <-ticker.C:
			if err := w.update(); err != nil {
				return err
			}
		}
	}
}

func isTerminal(file *os.File) bool {
	info, err := file.Stat()
	return err != nil || info.Mode()&os.ModeCharDevice != 0
}

func (w *watcher) agentLines() <-chan []byte {
	if w.agent == nil {
		return nil
	}
	return w.agent.lines
}

// update starts the script again if it has changed.
func (w *watcher) update() error {
	changed := w.source.Changed()
	if len(changed) == 0 {
		return nil
	}
	notify("%s changed", fileNames(filepath.Dir(w.filePath), changed))
	return w.start()
}

// start compiles the script, and runs it if that works.
func (w *watcher) start() error {
	var report bytes.Buffer
	module, err := w.compile(w.filePath, &report)
	_, _ = os.Stderr.Write(report.Bytes())
	offersTools := err == nil && len(w.options.Args) == 0 && slices.Contains(module.Needs, symbol.MCPModule)
	switch {
	case err != nil && w.hasAgent:
		notify("%v. Agents get this as their answer", err)
		return w.explain(fmt.Sprintf("nothing can be asked until this is fixed: %v\n%s", err, &report))
	case err != nil && w.isServingDomains && w.program.isRunning():
		notify("%v. The server is stopped until this is fixed", err)
		w.program.stop()
		w.program = nil
		return nil
	case err != nil && w.program.isRunning():
		notify("%v. The program from before the change is still running", err)
		return nil
	case err != nil:
		notify("%v. Waiting for a change", err)
		return nil
	}
	// Whether an agent is there shows again.
	w.isAlone = false
	w.isServingDomains = module.Oracle != "" && len(w.options.Args) == 0 && slices.Contains(module.Needs, "http")
	switch {
	case offersTools:
		if w.agent == nil {
			w.agent = connectAgent(os.Stdin, os.Stdout)
		}
		w.hasAgent = true
		return w.replace([]byte(module.String()), false)
	case w.hasAgent:
		return w.explain(w.noTools())
	}
	w.program.stop()
	options := w.options
	options.IsWatched = true
	w.program = startWatched(w.filePath, []byte(module.String()), options)
	return nil
}

func (w *watcher) noTools() string {
	problem := fmt.Sprintf("%s offers no tools. Suggestion: exposeMCP(...) from @caja/domain, or mcp.listen", filepath.Base(w.filePath))
	notify("%s", problem)
	return problem
}

// explain replaces the program by one that gives every call this answer.
func (w *watcher) explain(problem string) error { return w.replace([]byte(problem), true) }

// replace puts another program behind the connection to the agent. The one
// before it first answers the calls that it has, if that doesn't take long.
func (w *watcher) replace(program []byte, isProblem bool) error {
	if w.program.isRunning() && w.program.input != nil {
		for deadline := time.Now().Add(agentPatience); w.program.isRunning() && w.agent.openCount() > 0 && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
	}
	w.program.stop()
	if !isProblem {
		w.agent.refuseCalls("the program has changed before this had an answer. Ask again")
	}
	input, reading, err := newAgentInput()
	if err != nil {
		return err
	}
	options := w.options
	options.Stdin, options.Stdout, options.Stderr = reading, &agentOutput{agentConnection: w.agent}, os.Stderr
	options.IsWatched, options.IsProblem = !isProblem, isProblem
	input.send(w.agent.introduction())
	w.program = startWatched(w.filePath, program, options)
	w.program.input, w.program.isProblem = input, isProblem
	w.agent.announce()
	return nil
}

// pass gives a message of the agent to the program.
func (w *watcher) pass(line []byte) error {
	isForProgram := w.program.isRunning() && w.program.input != nil
	if !isForProgram && !w.hasAgent && !slices.ContainsFunc(readMessages(line), func(m message) bool { return m.Method != "" }) {
		return nil // nothing that a program of ours could read
	}
	w.hasAgent = true
	w.agent.note(line)
	if isForProgram {
		w.program.input.send(line)
		return nil
	}
	// Now somebody wants to know what is wrong. The new program gets the line,
	// as one without an answer.
	return w.start()
}

// finish handles the end of a program that nobody has stopped.
func (w *watcher) finish(result error) error {
	ended := w.program
	w.program = nil
	var exit *ilruntime.ExitError
	switch {
	case errors.As(result, &exit) && len(w.options.Args) > 0:
		// It answered a question, and the code is a part of that.
		notify("exit code %d. Waiting for a change", exit.Code)
	case result != nil:
		notify("the program failed: %v. Waiting for a change", result)
	default:
		notify("the program ended. Waiting for a change")
	}
	if ended.input == nil {
		return nil
	}
	if ended.isProblem {
		// It has no reason to, and another one would end too.
		return result
	}
	reason := "the program behind this server has ended"
	if result != nil {
		reason = "the program behind this server has failed: " + strings.TrimPrefix(strings.TrimSpace(ended.errors.String()), "error: ")
	}
	return w.replace([]byte(reason+"\nIt starts again when its source changes."), true)
}

// hangUp handles that the agent is gone, and returns whether there is still
// something to do.
func (w *watcher) hangUp() bool {
	if w.program != nil && w.program.input != nil {
		w.program.input.end()
		w.isAlone, w.hasAgent, w.agent = true, false, nil
		return true
	}
	if w.hasAgent {
		return false
	}
	// There was none, so this only has to watch.
	w.agent = nil
	return true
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
	// input is there for a program that answers an agent.
	input *agentInput
	// isProblem is set if this only tells the agent what is wrong.
	isProblem bool
	// errors has the last lines of standard error.
	errors *lastLines
}

func startWatched(filePath string, program []byte, options ilruntime.Options) *watchedProgram {
	ctx, cancel := context.WithCancel(context.Background())
	started := &watchedProgram{cancel: cancel, ended: make(chan error, 1), errors: &lastLines{}}
	if options.Stdin == nil {
		options.Stdin, options.Stdout, options.Stderr = os.Stdin, os.Stdout, os.Stderr
	} else {
		options.Stderr = io.MultiWriter(options.Stderr, started.errors)
	}
	go func() {
		defer cancel()
		err := runProgramWith(ctx, filePath, program, options)
		if reading, isFile := options.Stdin.(*os.File); isFile && reading != os.Stdin {
			reading.Close()
		}
		started.ended <- err
	}()
	return started
}

// lastLines keeps the end of a text.
type lastLines struct{ text []byte }

func (l *lastLines) Write(text []byte) (int, error) {
	const most = 4000
	l.text = append(l.text, text...)
	if extra := len(l.text) - most; extra > 0 {
		l.text = slices.Clone(l.text[extra:])
	}
	return len(text), nil
}

func (l *lastLines) String() string { return string(l.text) }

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
