//go:build unix

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
)

// liveAgent is an agent that is connected to caja run --watch.
type liveAgent struct {
	*watched
	input io.WriteCloser
	lines chan string
	// isCurrent makes each request say its version, instead of a handshake.
	isCurrent bool
}

func connect(t *testing.T, isCurrent bool, sources map[string]string) *liveAgent {
	t.Helper()
	library, err := os.ReadFile(filepath.Join("..", "..", "domain", "index.caja"))
	if err != nil {
		t.Fatal(err)
	}
	caja := filepath.Join(t.TempDir(), "caja")
	if output, err := exec.Command("go", "build", "-o", caja, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	a := &liveAgent{watched: &watched{t: t, folder: t.TempDir(), output: filepath.Join(t.TempDir(), "output")}, lines: make(chan string, 100), isCurrent: isCurrent}
	a.write("node_modules/@caja/domain/index.caja", string(library))
	for name, source := range sources {
		a.write(name, source)
	}
	a.command = exec.Command(caja, "run", "--watch", "-f", "main.caja")
	a.command.Dir = a.folder
	a.command.Env = append(os.Environ(), ilruntime.PathVariable+"="+runtimetest.Build(t))
	a.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	log, err := os.Create(a.output)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	a.command.Stderr = log
	if a.input, err = a.command.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	output, err := a.command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if a.command.ProcessState == nil {
			_ = syscall.Kill(-a.command.Process.Pid, syscall.SIGKILL)
			_ = a.command.Wait()
		}
	})
	go func() {
		defer close(a.lines)
		for scanner := bufio.NewScanner(output); scanner.Scan(); {
			a.lines <- scanner.Text()
		}
	}()
	if !isCurrent {
		a.send(1, "initialize", `{"protocolVersion":"2025-11-25"}`)
		if got := a.receive(); !strings.HasPrefix(got, `{"jsonrpc":"2.0","id":1,`) || !strings.Contains(got, `"listChanged":true`) || !strings.Contains(got, `"name":"main"`) {
			t.Errorf("the handshake gives %s", got)
		}
		_, _ = io.WriteString(a.input, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
	}
	return a
}

func (a *liveAgent) receive() string {
	a.t.Helper()
	select {
	case line := <-a.lines:
		return line
	case <-time.After(20 * time.Second):
		log, _ := os.ReadFile(a.watched.output)
		a.t.Fatalf("no answer\n%s", log)
		return ""
	}
}

func (a *liveAgent) send(id int, method, params string) {
	a.t.Helper()
	if a.isCurrent {
		params = `{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}},` + params[1:]
		params = strings.Replace(params, ",}", "}", 1)
	}
	if _, err := fmt.Fprintf(a.input, `{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`+"\n", id, method, params); err != nil {
		a.t.Fatal(err)
	}
}

// expect checks the next answer: its ID, and a part of its text or error.
func (a *liveAgent) expect(id int, want string) {
	a.t.Helper()
	var answer struct {
		ID     int
		Result struct {
			Content []struct{ Text string }
		}
		Error struct{ Message string }
	}
	line := a.receive()
	if err := json.Unmarshal([]byte(line), &answer); err != nil {
		a.t.Fatalf("%v in %s", err, line)
	}
	text := answer.Error.Message
	if len(answer.Result.Content) == 1 {
		text = answer.Result.Content[0].Text
	}
	if answer.ID != id || !strings.Contains(text, want) {
		a.t.Errorf("got\n%s\nwant %d with\n%s", line, id, want)
	}
}

// verify asks right after a change, and expects no old answer.
func (a *liveAgent) verify(want string) {
	a.t.Helper()
	a.send(7, "tools/call", `{"name":"verify","arguments":{"name":"Trip","data":{"days":7}}}`)
	a.expect(7, want)
}

func (a *liveAgent) expectChanged() {
	a.t.Helper()
	if a.isCurrent {
		return // it asks for the tools again by itself
	}
	if got := a.receive(); got != `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}` {
		a.t.Errorf("got %s", got)
	}
}

// hangUp ends the input, after which everything has to end.
func (a *liveAgent) hangUp() {
	a.t.Helper()
	a.input.Close()
	for line := range a.lines {
		a.t.Errorf("unexpected at the end: %s", line)
	}
	if err := a.command.Wait(); err != nil {
		a.t.Errorf("it ended with %v", err)
	}
	if err := syscall.Kill(-a.command.Process.Pid, 0); err != syscall.ESRCH {
		a.t.Errorf("a process is left behind: %v", err)
	}
}

const exposedTrip = `import { exposeMCP, domain, concepts, concept, rules, rule, actions, action } from "@caja/domain"
import "./limits"
type Trip struct { days Number }
const isShort = fn(trip: Trip) -> Boolean { return trip.days < limits.most }
%sconst travel = domain("Travel") {
	concepts { concept(::Trip) }
	rules { rule(::isShort) }
%s}
exposeMCP(travel)
`

// TestRunWatchAgent changes a script while an agent is connected, for both ways
// to speak the protocol.
func TestRunWatchAgent(t *testing.T) {
	t.Parallel()
	for _, isCurrent := range []bool{true, false} {
		t.Run(fmt.Sprintf("current=%t", isCurrent), func(t *testing.T) {
			t.Parallel()
			source := fmt.Sprintf(exposedTrip, "", "")
			a := connect(t, isCurrent, map[string]string{"main.caja": source, "limits.caja": "const most = 5\n"})
			a.verify("Not valid. It breaks 1 rule:\n  isShort")
			for _, most := range []int{10, 6, 8} {
				a.write("limits.caja", fmt.Sprintf("const most = %d\n", most))
				if !isCurrent {
					a.expectChanged()
				}
				a.verify(map[bool]string{true: "Valid. It follows 1 rule.", false: "Not valid."}[most > 7])
			}

			// While the code is broken, the errors are the answer.
			a.write("limits.caja", "const most = \n")
			a.expectChanged()
			a.verify("error: nothing can be asked until this is fixed: errors found while")
			a.send(8, "tools/list", "{}")
			if got := a.receive(); !strings.Contains(got, `"tools":[{"name":"problem",`) || isCurrent != strings.Contains(got, `"ttlMs":0`) {
				t.Errorf("got %s", got)
			}

			// The program can also fail before it answers anything.
			a.write("limits.caja", "const most = 1 / 0\n")
			a.expectChanged()
			a.expectChanged()
			a.verify("error: the program behind this server has failed: division by zero\n    at main (limits.caja:1)\nIt starts again when its source changes.")

			// The agent hears about a new tool without asking.
			a.write("limits.caja", "const most = 3\n")
			a.expectChanged()
			a.verify("Not valid.")
			a.write("main.caja", fmt.Sprintf(exposedTrip, "const longest = fn() -> Number { return limits.most }\n", "\tactions { action(::longest) }\n"))
			a.expectChanged()
			a.send(9, "tools/call", `{"name":"run_longest"}`)
			a.expect(9, "3")

			a.write("main.caja", "import \"log\"\nlog.info(\"a\", 1)\n")
			a.expectChanged()
			a.verify("error: main.caja offers no tools. Suggestion: exposeMCP(...) from @caja/domain, or mcp.listen")
			a.write("main.caja", source)
			a.expectChanged()
			a.verify("Not valid.")
			a.hangUp()
		})
	}
}

// TestRunWatchBrokenAtFirst connects while the script has an error, or offers
// nothing yet.
func TestRunWatchBrokenAtFirst(t *testing.T) {
	t.Parallel()
	for first, problem := range map[string]string{
		"const = \n": "error: nothing can be asked until this is fixed: errors found while parsing input",
		"import \"time\"\ntime.sleep(time.minutes(60))\n": "error: main.caja offers no tools",
	} {
		a := connect(t, false, map[string]string{"main.caja": first, "limits.caja": "const most = 9\n"})
		a.verify(problem)
		a.write("main.caja", fmt.Sprintf(exposedTrip, "", ""))
		a.expectChanged()
		a.verify("Valid.")
		a.hangUp()
	}
}

// TestRunWatchChangeWhileAsking changes the script after a question, which is
// still about the old one if its answer doesn't take too long.
func TestRunWatchChangeWhileAsking(t *testing.T) {
	t.Parallel()
	source := func(result int) string {
		return fmt.Sprintf(`import "mcp"
import "time"
let slowly = fn(milliseconds: Number) -> Number {
	time.sleep(time.milliseconds(milliseconds))
	return %d
}
let quickly = fn() -> Number { return %d }
mcp.listen([mcp.tool(::slowly, "Slow"), mcp.tool(::quickly, "Quick")], timeoutSeconds: 3600)
`, result, result)
	}
	a := connect(t, true, map[string]string{"main.caja": source(1)})
	ask := func(id int, call string) { a.send(id, "tools/call", call) }
	ask(1, `{"name":"slowly","arguments":{"milliseconds":1500}}`)
	// An answer to this shows that the first one was read before the change.
	ask(2, `{"name":"quickly","arguments":{}}`)
	a.expect(2, "1")
	a.write("main.caja", source(2))
	ask(3, `{"name":"quickly","arguments":{}}`)
	a.expect(1, "1")
	a.expect(3, "2")

	ask(4, `{"name":"slowly","arguments":{"milliseconds":3600000}}`)
	ask(5, `{"name":"slowly","arguments":{"milliseconds":3600000}}`)
	ask(6, `{"name":"quickly","arguments":{}}`)
	a.expect(6, "2")
	// Nobody waits for this one any more.
	_, _ = io.WriteString(a.input, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":4}}`+"\n")
	// An answer to this shows that the program has read that.
	ask(8, `{"name":"quickly","arguments":{}}`)
	a.expect(8, "2")
	a.write("main.caja", source(3))
	ask(7, `{"name":"quickly","arguments":{}}`)
	a.expect(5, "the program has changed before this had an answer. Ask again")
	a.expect(7, "3")
	a.hangUp()
}

// TestRunWatchAgentStops ends it with a signal, also with a call that runs.
func TestRunWatchAgentStops(t *testing.T) {
	t.Parallel()
	a := connect(t, true, map[string]string{"main.caja": fmt.Sprintf(exposedTrip, "", ""), "limits.caja": "const most = 5\n"})
	a.verify("Not valid.")
	a.stop(syscall.SIGTERM)
}

func TestReadMessages(t *testing.T) {
	c := &agentConnection{output: io.Discard}
	for _, line := range []string{`[{"id":1,"method":"tools/call"},{"id":"b","method":"ping"},{"method":"x"}]`, "5", "{", `{"id":3,"method":"tools/list"}`} {
		c.note([]byte(line + "\n"))
	}
	if got := c.openCount(); got != 3 {
		t.Errorf("%d requests are open", got)
	}
	// A line with several requests is only repeated once.
	if got := string(c.introduction()); strings.Count(got, "\n") != 2 {
		t.Errorf("a new program gets %s", got)
	}
	c.answer([]byte(`[{"id":"b","result":{}},{"id":1,"result":{}}]` + "\n"))
	c.refuseCalls("")
	if got := c.openCount(); got != 1 {
		t.Errorf("%d requests are open at the end", got)
	}
}
