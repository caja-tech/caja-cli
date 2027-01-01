package conformance

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
)

const toolImports = "import \"log\"\nimport \"mcp\"\nimport \"time\"\n"

// toolProgram knows nothing about domains. Its tools can reach constants of
// the program, and a value that a closure holds.
const toolProgram = toolImports + `const offset = 32
const toCelsius = fn(fahrenheit: Number) -> Number { return (fahrenheit - offset) * 5 / 9 }
const wait = fn(seconds: Number) -> String {
	time.sleep(time.seconds(seconds))
	return "done"
}
const spin = fn(n: Number) -> Number {
	if (n < 0) { return n }
	return spin(n + 1)
}
const item = fn(index: Number) -> Number { return [1, 2][index] }
const answering = fn(text: String, data: String?) -> mcp.Tool {
	return mcp.Tool {
		name: text,
		description: "Says ${text}",
		schema: "{\n\t\"type\": \"object\"\n}",
		isReadOnly: true,
		call: fn(json: String) -> mcp.Answer {
			return mcp.Answer { text: text + json, data: data, isError: false }
		},
	}
}
log.info("before", 1)
mcp.listen([
	mcp.tool(::toCelsius, "Converts a temperature from Fahrenheit"),
	mcp.tool(::wait, "Waits"),
	mcp.tool(::spin, "Never ends"),
	mcp.tool(::item, "Gives an item"),
	answering("plain", nil),
	answering("lines", "{\"a\":\n1}"),
	answering("list", "[]"),
	answering("broken", "{"),
], "Tools for tests", LIMIT)
log.info("after", 2)
`

func newToolProgram(t *testing.T, limit string) *oracle {
	t.Helper()
	return newOracle(t, map[string]string{"main.caja": strings.Replace(toolProgram, "LIMIT", limit, 1)})
}

// talk gives a program lines, and returns those it answers with, sorted, and
// what it writes to standard error.
func (o *oracle) talk(lines ...string) (answers []string, stderr string, err error) {
	o.t.Helper()
	var stdout, problems bytes.Buffer
	input := strings.NewReader(strings.Join(lines, "\n"))
	err = ilruntime.Run(o.t.Context(), o.path, ilruntime.Options{Stdin: input, Stdout: &stdout, Stderr: &problems})
	for line := range strings.Lines(stdout.String()) {
		answers = append(answers, strings.TrimSuffix(line, "\n"))
	}
	slices.Sort(answers)
	return answers, problems.String(), err
}

const handshake = `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`

func toolCall(id int, name, arguments string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, name, arguments)
}

// TestTools checks every byte that a program without domains answers with.
func TestTools(t *testing.T) {
	o := newToolProgram(t, "0.5")
	for _, threads := range []string{"1", "4"} {
		t.Setenv("CAJA_THREADS", threads)
		answers, stderr, err := o.talk(
			handshake,
			toolCall(1, "toCelsius", `{"fahrenheit":212}`),
			toolCall(2, "toCelsius", `{"fahrenheit":"hot"}`),
			toolCall(3, "toCelsius", `{}`),
			toolCall(4, "wait", `{"seconds":0.1}`),
			toolCall(5, "wait", `{"seconds":60}`),
			toolCall(6, "plain", `{"b":2}`),
			toolCall(7, "lines", `{}`),
			toolCall(8, "missing", `{}`),
			toolCall(9, "toCelsius", `[1]`),
		)
		want := []string{
			`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{"listChanged":false}},"serverInfo":{"name":"main","version":"dev"},"instructions":"Tools for tests"}}`,
			`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"100"}],"structuredContent":{"result":100},"isError":false}}`,
			`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"error: fahrenheit: expected a Number, got a String"}],"isError":true}}`,
			`{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"error: fahrenheit is missing"}],"isError":true}}`,
			`{"jsonrpc":"2.0","id":4,"result":{"content":[{"type":"text","text":"done"}],"structuredContent":{"result":"done"},"isError":false}}`,
			`{"jsonrpc":"2.0","id":5,"result":{"content":[{"type":"text","text":"error: it took longer than the time limit of 0.5 seconds\n    at main.wait (main.caja:7)"}],"isError":true}}`,
			`{"jsonrpc":"2.0","id":6,"result":{"content":[{"type":"text","text":"plain{\"b\":2}"}],"isError":false}}`,
			`{"jsonrpc":"2.0","id":7,"result":{"content":[{"type":"text","text":"lines{}"}],"structuredContent":{"a": 1},"isError":false}}`,
			`{"jsonrpc":"2.0","id":8,"error":{"code":-32602,"message":"Unknown tool: missing"}}`,
			`{"jsonrpc":"2.0","id":9,"error":{"code":-32602,"message":"the arguments of a tool are an object"}}`,
		}
		if !slices.Equal(answers, want) || err != nil {
			t.Errorf("%s threads give %v\n%s\n--- want\n%s", threads, err, strings.Join(answers, "\n"), strings.Join(want, "\n"))
		}
		// Whatever the program prints isn't for the agent.
		wantProblems := "[INFO] before 1\nerror: it took longer than the time limit of 0.5 seconds\n    at main.wait (main.caja:7)\n[INFO] after 2\n"
		if stderr != wantProblems {
			t.Errorf("%s threads print\n%s", threads, stderr)
		}

		// A failure ends only its call.
		answers, stderr, err = o.talk(handshake, toolCall(1, "item", `{"index":5}`), toolCall(2, "list", `{}`), toolCall(3, "broken", `{}`), toolCall(4, "item", `{"index":1}`))
		const badData = "error: the data of an mcp.Answer must be a JSON object"
		for i, text := range []string{`error: index out of range: 5 of 2 items\n    at main.item (main.caja:14)`, badData, badData, "2"} {
			if want := `"text":"` + text + `"`; err != nil || len(answers) != 5 || !strings.Contains(answers[i+1], want) {
				t.Errorf("no %s in %v, %v", want, answers, err)
			}
		}
		if got := strings.Count(stderr, "error: "); got != 3 {
			t.Errorf("not every failure is printed once:\n%s", stderr)
		}
	}
}

// startTools starts a program that writes something to standard error.
func startTools(t *testing.T, isCurrent bool, o *oracle) (a *agent, command *exec.Cmd, output *bytes.Buffer) {
	t.Helper()
	command = exec.Command(runtimetest.Build(t), o.path)
	input, inputErr := command.StdinPipe()
	lines, outputErr := command.StdoutPipe()
	output = &bytes.Buffer{}
	command.Stderr = output
	if err := errors.Join(inputErr, outputErr, command.Start()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill() })
	a = &agent{t: t, input: input, lines: make(chan string, 100), isCurrent: isCurrent}
	go func() {
		defer close(a.lines)
		for scanner := bufio.NewScanner(lines); scanner.Scan(); {
			a.lines <- scanner.Text()
		}
	}()
	return a, command, output
}

// TestToolsTogether has slow calls on the only thread, one that computes and
// one that waits. They don't hold up the others, and can be cancelled.
func TestToolsTogether(t *testing.T) {
	o := newToolProgram(t, "3600")
	for _, threads := range []string{"1", "4"} {
		t.Setenv("CAJA_THREADS", threads)
		a, command, output := startTools(t, true, o)
		start := time.Now()
		slow := []int{
			a.request("tools/call", `{"name":"spin","arguments":{"n":1}}`),
			a.request("tools/call", `{"name":"wait","arguments":{"seconds":3000}}`),
		}
		a.call("toCelsius", `{"fahrenheit":32}`, "0", false)
		result := a.ask("server/discover", "{}").Result
		if result["instructions"] != "Tools for tests" || result["ttlMs"] == float64(0) {
			t.Errorf("got %v", result)
		}
		for _, number := range slow {
			a.cancel(number)
		}
		// Each answer belongs to its call, in whatever order.
		want := map[int]any{}
		for i := range 200 {
			number := a.request("tools/call", fmt.Sprintf(`{"name":"toCelsius","arguments":{"fahrenheit":%d}}`, 32+9*i))
			want[number] = float64(5 * i)
		}
		// These have no answer yet when the input ends.
		_ = a.input.Close()
		for range 200 {
			number, got := a.receiveResult()
			if want[number] != got {
				t.Fatalf("%d gives %v, want %v", number, got, want[number])
			}
			delete(want, number)
		}
		if line, isOpen := <-a.lines; isOpen {
			t.Errorf("a cancelled call has the answer %s", line)
		}
		if err := command.Wait(); err != nil || output.String() != "[INFO] before 1\n[INFO] after 2\n" {
			t.Errorf("it ended with %v\n%s", err, output)
		}
		if took := time.Since(start); took > 20*time.Second {
			t.Errorf("it took %v", took)
		}
	}
}

// TestToolList checks what clients learn about the tools.
func TestToolList(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": toolImports + `const half = fn(n: Number, by: Number = 2) -> Number { return n / by }
const age = fn(of: Date) -> String {
	log.info("asked", of)
	return "old"
}
mcp.listen([mcp.tool(::half, "Halves \"n\""), mcp.tool(::age, "")])
`})
	answers, _, err := o.talk(handshake, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	want := `{"jsonrpc":"2.0","id":1,"result":{"tools":[` +
		`{"name":"half","description":"Halves \"n\"","inputSchema":{"type":"object","properties":{"n":{"type":"number"},"by":{"type":"number"}},"required":["n"],"additionalProperties":false},"annotations":{"readOnlyHint":true,"openWorldHint":false}},` +
		`{"name":"age","description":"","inputSchema":{"type":"object","properties":{"of":{"type":"string","format":"date"}},"required":["of"],"additionalProperties":false}}]}}`
	if err != nil || len(answers) != 2 || answers[1] != want {
		t.Errorf("got %v\n%s\n--- want\n%s", err, strings.Join(answers, "\n"), want)
	}
}

// TestToolMistakes checks what mcp.listen refuses.
func TestToolMistakes(t *testing.T) {
	const make = `const id = fn(n: Number) -> Number { return n }
const named = fn(name: String, schema: String) -> mcp.Tool {
	return mcp.Tool { name: name, description: "", schema: schema, isReadOnly: true, call: fn(json: String) -> mcp.Answer { return mcp.Answer { text: "", data: nil, isError: false } } }
}
const object = "{\"type\":\"object\"}"
`
	const name = "the name of a tool has 1 to 64 letters, digits, _ or -, and not "
	const schema = `the schema of the tool 'a' must be a JSON Schema with "type": "object"`
	for call, want := range map[string]string{
		`mcp.listen([named("", object)])`:                                                      "error: " + name + "''",
		`mcp.listen([named("a b", object)])`:                                                   "error: " + name + "'a b'",
		`mcp.listen([named("` + strings.Repeat("a", 65) + `", object)])`:                       "error: " + name + "'" + strings.Repeat("a", 65) + "'",
		`mcp.listen([named("a", "{")])`:                                                        "error: " + schema,
		`mcp.listen([named("a", "{\"type\":\"array\"}")])`:                                     "error: " + schema,
		`mcp.listen([named("a", "true")])`:                                                     "error: " + schema,
		`mcp.listen([mcp.tool(::id, ""), mcp.tool(::id, "")])`:                                 "error: two tools have the name 'id'",
		`mcp.listen([], timeoutSeconds: 0)`:                                                    "error: a call of a tool may take from 0.001 to 86400 seconds, and not 0",
		`mcp.listen([], "", 86401)`:                                                            "error: a call of a tool may take from 0.001 to 86400 seconds, and not 86401",
		"let first = async mcp.listen([])\ntime.sleep(time.milliseconds(200))\nmcp.listen([])": "error: this program already offers tools, and there is only one standard input",
	} {
		o := newOracle(t, map[string]string{"main.caja": toolImports + make + call})
		// Nobody closes it before the program ends.
		input, output, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		deadline, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		err = ilruntime.Run(deadline, o.path, ilruntime.Options{Stdin: input, Stdout: &stdout, Stderr: &stderr})
		cancel()
		_ = errors.Join(input.Close(), output.Close())
		if !strings.HasPrefix(stderr.String(), want+"\n    at main (main.caja:") || err == nil || stdout.Len() > 0 {
			t.Errorf("%s gives %v\n%s%s--- want\n%s", call, err, &stdout, &stderr, want)
		}
	}
}

// TestToolsInTurn offers other tools after the input has ended, which then get
// no calls.
func TestToolsInTurn(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": toolImports + "mcp.listen([])\nmcp.listen([])\nlog.info(\"end\", 1)"})
	if answers, stderr, err := o.talk(); len(answers) > 0 || stderr != "[INFO] end 1\n" || err != nil {
		t.Errorf("got %v, %v\n%s", answers, err, stderr)
	}
}

// TestToolsStop checks that a signal ends the server, although a call goes on
// and nobody closes the input.
func TestToolsStop(t *testing.T) {
	a, command, output := startTools(t, true, newToolProgram(t, "3600"))
	a.request("tools/call", `{"name":"wait","arguments":{"seconds":3000}}`)
	a.call("toCelsius", `{"fahrenheit":212}`, "100", false)
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if line, isOpen := <-a.lines; isOpen {
		t.Errorf("got %s", line)
	}
	if err := command.Wait(); err != nil || output.String() != "[INFO] before 1\n[INFO] after 2\n" {
		t.Errorf("it ended with %v\n%s", err, output)
	}
}

// TestToolsRecorded checks that a trace has the calls, and that a recording is
// refused.
func TestToolsRecorded(t *testing.T) {
	o := newToolProgram(t, "10")
	run := func(options ilruntime.Options) (string, error) {
		var stdout, stderr bytes.Buffer
		options.Stdin = strings.NewReader(handshake + "\n" + toolCall(1, "toCelsius", `{"fahrenheit":212}`))
		options.Stdout, options.Stderr = &stdout, &stderr
		err := ilruntime.Run(t.Context(), o.path, options)
		return stdout.String() + stderr.String(), err
	}
	trace := filepath.Join(t.TempDir(), "trace")
	if got, err := run(ilruntime.Options{Trace: ilruntime.Trace{Format: "text", File: trace}}); err != nil || !strings.Contains(got, `"text":"100"`) {
		t.Errorf("got %v\n%s", err, got)
	}
	events, _ := readOptional(t, trace)
	if want := "call main.toCelsius(fahrenheit = 212)"; !strings.Contains(events, want) {
		t.Errorf("no %q in\n%s", want, events)
	}
	want := "error: a program that offers tools can't be recorded or replayed, because a recording doesn't have when its calls were cancelled or took too long\n    at main (main.caja:"
	if got, err := run(ilruntime.Options{Record: filepath.Join(t.TempDir(), "record")}); err == nil || !strings.Contains(got, want) {
		t.Errorf("got %v\n%s", err, got)
	}
}

// TestToolEffects checks what caja check says about such a program.
func TestToolEffects(t *testing.T) {
	folder := t.TempDir()
	module, err := compileWithDomains(t, folder, map[string]string{"main.caja": strings.Replace(toolProgram, "LIMIT", "1", 1)})
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string][]int{}
	for _, use := range module.Uses() {
		lines[use.Effect] = append(lines[use.Effect], use.Line)
	}
	if want := map[string][]int{"log": {26, 37}, "mcp": {27}, "time": {7}}; !reflect.DeepEqual(lines, want) {
		t.Errorf("got %v, want %v", lines, want)
	}
}
