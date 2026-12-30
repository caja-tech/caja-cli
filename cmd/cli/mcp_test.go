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
	"testing"
	"time"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
)

// TestAskMCP changes a script while an agent is connected.
func TestAskMCP(t *testing.T) {
	t.Parallel()
	library, err := os.ReadFile(filepath.Join("..", "..", "domain", "index.caja"))
	if err != nil {
		t.Fatal(err)
	}
	caja := filepath.Join(t.TempDir(), "caja")
	if output, err := exec.Command("go", "build", "-o", caja, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	w := &watched{t: t, folder: t.TempDir()}
	const source = `import { domain, concepts, concept, rules, rule, actions, action } from "@caja/domain"
import "./limits"
type Trip struct { days Number }
const isShort = fn(trip: Trip) -> Boolean { return trip.days < limits.most }
%sconst travel = domain("Travel") {
	concepts { concept(::Trip) }
	rules { rule(::isShort) }
%s}
`
	w.write("node_modules/@caja/domain/index.caja", string(library))
	w.write("main.caja", fmt.Sprintf(source, "", ""))
	w.write("limits.caja", "const most = 5\n")

	command := exec.Command(caja, "ask", "-f", "main.caja", "mcp", "--timeout", "5")
	command.Dir = w.folder
	command.Env = append(os.Environ(), ilruntime.PathVariable+"="+runtimetest.Build(t))
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	})
	lines := make(chan string, 100)
	go func() {
		defer close(lines)
		for scanner := bufio.NewScanner(output); scanner.Scan(); {
			lines <- scanner.Text()
		}
	}()
	receive := func() string {
		t.Helper()
		select {
		case line := <-lines:
			return line
		case <-time.After(20 * time.Second):
			t.Fatal("no answer")
			return ""
		}
	}
	send := func(method, params string) {
		t.Helper()
		if _, err := fmt.Fprintf(input, `{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`+"\n", method, params); err != nil {
			t.Fatal(err)
		}
	}
	// verify asks right after a change, and expects no old answer.
	verify := func(want string) {
		t.Helper()
		send("tools/call", `{"name":"verify","arguments":{"name":"Trip","data":{"days":7}}}`)
		var answer struct {
			Result struct {
				Content []struct{ Text string }
			}
		}
		line := receive()
		if err := json.Unmarshal([]byte(line), &answer); err != nil || len(answer.Result.Content) != 1 {
			t.Fatalf("%v in %s", err, line)
		}
		if got := answer.Result.Content[0].Text; !strings.Contains(got, want) {
			t.Errorf("got\n%s\nwant\n%s", got, want)
		}
	}
	const changed = `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`
	expectChanged := func() {
		t.Helper()
		if got := receive(); got != changed {
			t.Errorf("got %s", got)
		}
	}

	send("initialize", `{"protocolVersion":"2025-11-25"}`)
	if got := receive(); !strings.Contains(got, `"listChanged":true`) || !strings.Contains(got, `"name":"main"`) {
		t.Errorf("got %s", got)
	}
	verify("Not valid. It breaks 1 rule:\n  isShort")
	w.write("limits.caja", "const most = 10\n")
	verify("Valid. It follows 1 rule.")

	// Broken code changes the tools too, since nobody knows the actions.
	w.write("limits.caja", "const most = \n")
	expectChanged()
	verify("error: nothing can be asked until this is fixed: errors found while")
	w.write("limits.caja", "const most = 3\n")
	expectChanged()
	verify("Not valid.")

	// The agent hears about a new tool without asking.
	w.write("main.caja", fmt.Sprintf(source, "const longest = fn() -> Number { return limits.most }\n", "\tactions { action(::longest) }\n"))
	expectChanged()
	send("tools/call", `{"name":"run_longest"}`)
	if got := receive(); !strings.Contains(got, `"structuredContent":{"result":3}`) {
		t.Errorf("got %s", got)
	}
	w.write("main.caja", "import \"log\"\nlog.info(\"a\", 1)\n")
	expectChanged()
	verify("main.caja has no domains to ask about.")

	input.Close()
	for line := range lines {
		t.Errorf("unexpected at the end: %s", line)
	}
	if err := command.Wait(); err != nil {
		t.Errorf("it ended with %v", err)
	}
	_, _ = io.Copy(io.Discard, output)
}
