package conformance

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"caja-cli/internal/ilruntime/runtimetest"
)

// agent is a client of a program that speaks MCP.
type agent struct {
	t      *testing.T
	input  io.WriteCloser
	lines  chan string
	number int
	// isCurrent makes each request say its version, instead of a handshake.
	isCurrent bool
}

type mcpAnswer struct {
	ID     json.RawMessage
	Method string
	Result map[string]any
	Error  *struct {
		Code    int
		Message string
		Data    any
	}
}

func newAgent(o *oracle, isCurrent bool, options ...string) *agent {
	o.t.Helper()
	return startAgent(o.t, isCurrent, append([]string{o.path, "mcp"}, options...)...)
}

func startAgent(t *testing.T, isCurrent bool, arguments ...string) *agent {
	t.Helper()
	command := exec.Command(runtimetest.Build(t), arguments...)
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	a := &agent{t: t, input: input, lines: make(chan string, 100), isCurrent: isCurrent}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for scanner := bufio.NewScanner(output); scanner.Scan(); {
			a.lines <- scanner.Text()
		}
	}()
	t.Cleanup(func() {
		// It ends by itself once nobody can ask any more.
		input.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("it goes on without input")
			_ = command.Process.Kill()
			<-done
		}
		if err := command.Wait(); err != nil || stderr.Len() > 0 {
			t.Errorf("it ended with %v\n%s", err, &stderr)
		}
	})
	if !isCurrent {
		result := a.ask("initialize", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}`).Result
		if result["protocolVersion"] != "2025-06-18" {
			t.Errorf("the handshake gives %v", result)
		}
		a.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	}
	return a
}

func (a *agent) send(line string) {
	a.t.Helper()
	if _, err := io.WriteString(a.input, line+"\n"); err != nil {
		a.t.Fatal(err)
	}
}

func (a *agent) receive() string {
	a.t.Helper()
	select {
	case line := <-a.lines:
		return line
	case <-time.After(20 * time.Second):
		a.t.Fatal("no answer")
		return ""
	}
}

const currentMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`

// request sends a request, and returns its number.
func (a *agent) request(method, params string) int {
	a.t.Helper()
	a.number++
	if a.isCurrent {
		params = strings.Replace(params, "{", "{"+currentMeta+",", 1)
		params = strings.Replace(params, ",}", "}", 1)
	}
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, a.number, method, params))
	return a.number
}

func (a *agent) ask(method, params string) mcpAnswer {
	a.t.Helper()
	number := a.request(method, params)
	var answer mcpAnswer
	line := a.receive()
	if err := json.Unmarshal([]byte(line), &answer); err != nil {
		a.t.Fatalf("%v in %s", err, line)
	}
	if string(answer.ID) != fmt.Sprint(number) {
		a.t.Fatalf("this doesn't answer %d: %s", number, line)
	}
	if a.isCurrent && answer.Error == nil && (answer.Result["resultType"] != "complete" || answer.Result["_meta"] == nil) {
		a.t.Errorf("the current version needs more than %s", line)
	}
	return answer
}

// call uses a tool. It checks the text and whether it's an error, and returns
// the data.
func (a *agent) call(tool, arguments, want string, isError bool) any {
	a.t.Helper()
	result := a.ask("tools/call", fmt.Sprintf(`{"name":%q,"arguments":%s}`, tool, arguments)).Result
	content, _ := result["content"].([]any)
	if len(content) != 1 {
		a.t.Fatalf("%s %s gives %v", tool, arguments, result)
	}
	text := content[0].(map[string]any)["text"].(string)
	if text != want || result["isError"] != isError {
		a.t.Errorf("%s %s gives %v and\n%s\nwant\n%s", tool, arguments, result["isError"], text, want)
	}
	return result["structuredContent"]
}

func (a *agent) refused(code int, message, method, params string) any {
	a.t.Helper()
	answer := a.ask(method, params)
	if answer.Error == nil || answer.Error.Code != code || answer.Error.Message != message {
		a.t.Fatalf("%s %s gives %+v", method, params, answer)
	}
	return answer.Error.Data
}

// TestMCP goes through every tool of the design's example, in both ways to
// speak the protocol.
func TestMCP(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": designExample(t)})
	for _, isCurrent := range []bool{false, true} {
		t.Run(fmt.Sprintf("current=%t", isCurrent), func(t *testing.T) {
			o := &oracle{t, o.program, o.path}
			a := newAgent(o, isCurrent)
			list := a.ask("tools/list", "{}").Result
			var names []string
			for _, tool := range list["tools"].([]any) {
				tool := tool.(map[string]any)
				names = append(names, tool["name"].(string))
				if schema := tool["inputSchema"].(map[string]any); schema["type"] != "object" {
					t.Errorf("%s takes %v", tool["name"], schema)
				}
			}
			if want := []string{"describe", "verify", "generate", "run_netWorthOf"}; !reflect.DeepEqual(names, want) {
				t.Errorf("got the tools %v", names)
			}
			if _, hasLifetime := list["ttlMs"]; hasLifetime != isCurrent {
				t.Errorf("wrong for this version: %v", list)
			}

			a.call("describe", "{}", describedExample, false)
			const sheet = `{"assets": 5, "liabilities": 1, "netWorth": 1}`
			const broken = "Not valid. It breaks 1 rule:\n  balances: Assets must equal liabilities plus net worth"
			// A broken rule is an answer, and no error.
			data := a.call("verify", `{"name":"BalanceSheet","data":`+sheet+`}`, broken, false)
			if data.(map[string]any)["valid"] != false {
				t.Errorf("verify gives %v", data)
			}
			a.call("verify", `{"name":"balances","data":{"sheet":`+sheet+`}}`, broken, false)
			a.call("generate", `{"name":"BalanceSheet","invalid":true,"count":1,"breaks":null}`, `{"assets":4757,"liabilities":1199,"netWorth":3559}`, false)
			a.call("generate", `{"name":"BalanceSheet","breaks":"balances","seed":2}`, `{"assets":4757,"liabilities":1199,"netWorth":3559}`, false)
			data = a.call("run_netWorthOf", `{"sheet":`+sheet+`}`, "4", false)
			if want := map[string]any{"result": 4.0}; !reflect.DeepEqual(data, want) {
				t.Errorf("the action gives %v", data)
			}

			// The agent can correct these, so they are results of the tool.
			a.call("verify", `{"name":"Invoice","data":{"total":"5"}}`, "error: this doesn't fit Invoice: total: expected a Number, got a String", true)
			a.call("verify", `{"name":"Invoice","data":{"total":5,"total":6}}`, "error: this doesn't fit Invoice: invalid JSON: 'total' appears a second time at line 1, column 12", true)
			a.call("verify", `{"data":{}}`, "error: verify needs a name. describe lists them", true)
			a.call("verify", `{"name":"Invoice"}`, "error: verify needs data", true)
			a.call("verify", `{"name":5,"data":{}}`, "error: name: expected a name, got 5", true)
			a.call("describe", `{"name":"Invoice"}`, "error: describe has no 'name'. It takes nothing", true)
			a.call("generate", `{"name":"Invoice","amount":5}`, "error: generate has no 'amount'. It takes name, count, seed, invalid, breaks", true)
			a.call("generate", `{"name":"BalanceSheet","count":1001}`, "error: count: expected a number from 1 to 1000, got 1001", true)
			a.call("generate", `{"name":"BalanceSheet","seed":1.5}`, "error: seed: expected a whole number, got 1.5", true)
			a.call("generate", `{"name":"BalanceSheet","invalid":"yes"}`, `error: invalid: expected true or false, got "yes"`, true)
			a.call("generate", `{"name":"BalanceSheet","seed":1,"seed":2}`, "error: 'seed' appears a second time", true)
			a.call("run_netWorthOf", `{}`, "error: this doesn't fit netWorthOf(sheet: BalanceSheet): sheet is missing", true)

			a.refused(-32602, "Unknown tool: netWorthOf", "tools/call", `{"name":"netWorthOf"}`)
			a.refused(-32602, "the name of the tool is missing", "tools/call", `{"arguments":{}}`)
			a.refused(-32602, "the arguments of a tool are an object", "tools/call", `{"name":"describe","arguments":[]}`)
			a.refused(-32602, "Invalid cursor", "tools/list", `{"cursor":"a"}`)
			a.refused(-32601, "unknown method 'resources/list'", "resources/list", "{}")
			if isCurrent {
				a.refused(-32601, "unknown method 'ping'", "ping", "{}")
			} else if answer := a.ask("ping", "{}"); answer.Error != nil || len(answer.Result) != 0 {
				t.Errorf("ping gives %+v", answer)
			}
		})
	}
}

// TestMCPMessages checks the protocol itself.
func TestMCPMessages(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": designExample(t)})
	a := newAgent(o, true)
	discovered := a.ask("server/discover", "{}").Result
	versions := []any{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}
	if !reflect.DeepEqual(discovered["supportedVersions"], versions) || discovered["ttlMs"] != 3.6e6 ||
		!strings.HasSuffix(discovered["instructions"].(string), "\n- Finance: Everything about the company's money\n- Finance.Accounting: Balance sheets, invoices and payments") {
		t.Errorf("discover gives %v", discovered)
	}
	exchange := func(line, want string) {
		t.Helper()
		a.send(line)
		if got := a.receive(); got != want {
			t.Errorf("%s gives\n%s\nwant\n%s", line, got, want)
		}
	}
	const start = "_meta needs io.modelcontextprotocol/"
	exchange(`{"jsonrpc":"2.0","id":"a","method":"tools/list"}`, `{"jsonrpc":"2.0","id":"a","error":{"code":-32602,"message":"`+start+`protocolVersion, or start with initialize for an older version"}}`)
	exchange(`{"jsonrpc":"2.0","id":-1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`, `{"jsonrpc":"2.0","id":-1,"error":{"code":-32602,"message":"`+start+`clientCapabilities, an object"}}`)
	exchange(strings.Replace(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{`+currentMeta+`}}`, "2026-07-28", "1900-01-01", 1),
		`{"jsonrpc":"2.0","id":1,"error":{"code":-32022,"message":"Unsupported protocol version","data":{"supported":["2026-07-28","2025-11-25","2025-06-18","2025-03-26","2024-11-05"],"requested":"1900-01-01"}}}`)
	exchange(`{"jsonrpc":`, `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"invalid JSON: expected a value at line 1, column 12"}}`)
	const noRequest = `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"this isn't a request"}}`
	exchange(`{"jsonrpc":"2.0","id":null,"method":"ping"}`, noRequest)
	exchange(`{"jsonrpc":"2.0","id":1}`, noRequest)
	exchange(`5`, noRequest)
	const noBatch = `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"send one message at a time"}}`
	exchange(`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, noBatch)
	// These get no answer: an unknown notification, an answer, an empty line.
	a.send(`{"jsonrpc":"2.0","method":"notifications/unknown"}`)
	a.send(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	a.send("")
	exchange(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, `{"jsonrpc":"2.0","id":1,"result":{}}`)

	// The version of the handshake: the wanted one, or the latest of its kind.
	for wanted, want := range map[string]string{"2024-11-05": "2024-11-05", "2025-11-25": "2025-11-25", "2023-01-01": "2025-11-25", "2025-03-26": "2025-03-26"} {
		a := newAgent(o, true)
		a.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + wanted + `"}}`)
		if got := a.receive(); !strings.HasPrefix(got, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"`+want+`","capabilities":{"tools":{"listChanged":false}},"serverInfo":{"name":"main","version":`) {
			t.Errorf("%s gives %s", wanted, got)
		}
		a.send(`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":2,"method":"ping"}]`)
		batch := noBatch
		if want == "2025-03-26" {
			batch = `[{"jsonrpc":"2.0","id":1,"result":{}},{"jsonrpc":"2.0","id":2,"result":{}}]`
		}
		if got := a.receive(); got != batch {
			t.Errorf("a batch in %s gives %s", want, got)
		}
	}
}

const slowDomain = domainImports + `import "time"
const spin = fn(n: Number) -> Number {
	if (n < 0) { return n }
	return spin(n + 1)
}
const wait = fn() -> Number {
	time.sleep(time.minutes(60))
	return 1
}
const both = fn() -> Number {
	let task = async spin(1)
	await task
	return 1
}
const divide = fn(by: Number) -> Number { return 1 / by }
const slow = domain("Slow") {
	actions {
		action(::spin)
		action(::wait)
		action(::both)
		action(::divide)
	}
}
`

// TestMCPTimeLimit checks that no question can stop the next one.
func TestMCPTimeLimit(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": slowDomain})
	a := newAgent(o, false, "--timeout", "0.3")
	for _, call := range []struct{ name, arguments, place string }{
		{"run_spin", `{"n":1}`, "\n    at main.spin (main.caja:"},
		{"run_wait", `{}`, ""},
		{"run_both", `{}`, ""},
	} {
		start := time.Now()
		result := a.ask("tools/call", fmt.Sprintf(`{"name":%q,"arguments":%s}`, call.name, call.arguments)).Result
		got := result["content"].([]any)[0].(map[string]any)["text"].(string)
		if want := "error: it took longer than the time limit of 0.3 seconds"; !strings.HasPrefix(got, want+call.place) || result["isError"] != true {
			t.Errorf("%s gives %v", call.name, result)
		}
		if took := time.Since(start); took < 250*time.Millisecond || took > 5*time.Second {
			t.Errorf("%s ended after %v", call.name, took)
		}
	}
	// A failure ends only its question.
	result := a.ask("tools/call", `{"name":"run_divide","arguments":{"by":0}}`).Result
	if got := result["content"].([]any)[0].(map[string]any)["text"].(string); !strings.HasPrefix(got, "error: division by zero\n    at main.divide (main.caja:16)\n") {
		t.Errorf("got %s", got)
	}
	a.call("run_divide", `{"by":4}`, "0.25", false)
	// What an action uses is a part of its description.
	tools := fmt.Sprint(a.ask("tools/list", "{}").Result["tools"])
	if want := "The action wait of Slow. Its result is a Number. It can be another one next time, because it uses: time."; !strings.Contains(tools, want) {
		t.Errorf("no %q in %s", want, tools)
	}

	for option, want := range map[string]string{
		"--timeout=0":   "error: --timeout is a number of seconds, at most 86400, not '0'\n",
		"--timeout=x":   "error: --timeout is a number of seconds, at most 86400, not 'x'\n",
		"--timeout=NaN": "error: --timeout is a number of seconds, at most 86400, not 'NaN'\n",
		"--timeout":     "error: --timeout needs a value\n",
		"--json":        "error: 'mcp' doesn't take '--json', only --timeout\n",
	} {
		if got, code := o.ask("", "mcp", option); got != want || code != 2 {
			t.Errorf("%s gives %d and %s", option, code, got)
		}
	}
}

// TestMCPCancel cancels a running question and one that waits. With more
// threads, both run.
func TestMCPCancel(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": slowDomain})
	for _, threads := range []string{"1", "4"} {
		t.Run(threads, func(t *testing.T) {
			t.Setenv("CAJA_THREADS", threads)
			testCancel(t, o)
		})
	}
}

func testCancel(t *testing.T, o *oracle) {
	a := newAgent(o, true, "--timeout=60")
	start := time.Now()
	var numbers []int
	for _, call := range []string{`"run_spin","arguments":{"n":4}`, `"run_wait","arguments":{}`, `"run_divide","arguments":{"by":4}`} {
		numbers = append(numbers, a.request("tools/call", `{"name":`+call+`}`))
	}
	// The first one is running by then, or will be cancelled before it starts.
	time.Sleep(100 * time.Millisecond)
	for _, number := range []int{99, numbers[1], numbers[0]} {
		a.cancel(number)
	}
	if got := a.receive(); !strings.HasPrefix(got, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"resultType":"complete","content":[{"type":"text","text":"0.25"}]`, numbers[2])) {
		t.Errorf("got %s", got)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("it took %v", took)
	}
}

func (a *agent) cancel(number int) {
	a.t.Helper()
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":%d,"reason":"test"}}`, number))
}

func (a *agent) requestDivide(by int) int {
	a.t.Helper()
	return a.request("tools/call", fmt.Sprintf(`{"name":"run_divide","arguments":{"by":%d}}`, by))
}

// receiveResult returns the number of an answer, and the result in it.
func (a *agent) receiveResult() (int, any) {
	a.t.Helper()
	var answer struct {
		ID     int
		Result struct{ StructuredContent struct{ Result any } }
	}
	line := a.receive()
	if err := json.Unmarshal([]byte(line), &answer); err != nil {
		a.t.Fatalf("%v in %s", err, line)
	}
	return answer.ID, answer.Result.StructuredContent.Result
}

// TestMCPTogether asks while another question is still running.
func TestMCPTogether(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": slowDomain})
	t.Setenv("CAJA_THREADS", "3")
	for _, isCurrent := range []bool{true, false} {
		a := newAgent(o, isCurrent, "--timeout=60")
		// Two threads are busy, so the last one answers everything else.
		slow := []int{
			a.request("tools/call", `{"name":"run_spin","arguments":{"n":1}}`),
			a.request("tools/call", `{"name":"run_wait","arguments":{}}`),
		}
		a.call("run_divide", `{"by":4}`, "0.25", false)
		if tools := a.ask("tools/list", "{}").Result["tools"]; tools == nil {
			t.Error("no tools while a question is running")
		}
		for _, number := range slow {
			a.cancel(number)
		}

		// Each answer has the number of its question, in whatever order.
		want := map[int]any{}
		for i := range 200 {
			by := 1 << (i % 8)
			want[a.requestDivide(by)] = 1 / float64(by)
		}
		for range 200 {
			number, got := a.receiveResult()
			if expected, isOpen := want[number]; !isOpen || got != expected {
				t.Fatalf("%d gives %v, want %v", number, got, expected)
			}
			delete(want, number)
		}
		// These have no answer yet when the input ends.
		for range 50 {
			a.requestDivide(2)
		}
		a.input.Close()
		for range 50 {
			if _, got := a.receiveResult(); got != 0.5 {
				t.Fatalf("got %v", got)
			}
		}
	}
}

// TestMCPChangeWhileAsking changes the program after a question. That one is
// still about the old program, and the next one about the new one.
func TestMCPChangeWhileAsking(t *testing.T) {
	source := func(result int) string {
		return fmt.Sprintf(domainImports+`import "time"
const slowly = fn() -> Number {
	time.sleep(time.milliseconds(700))
	return %d
}
const quickly = fn() -> Number { return %d }
const changing = domain("Changing") {
	actions {
		action(::slowly)
		action(::quickly)
	}
}
`, result, result)
	}
	o := newOracle(t, map[string]string{"main.caja": source(1)})
	next := newOracle(t, map[string]string{"main.caja": source(2)})
	a := startAgent(t, true, "--reload", o.path, "mcp")
	slow := a.request("tools/call", `{"name":"run_slowly","arguments":{}}`)
	// An answer to this shows that the first one was read before the change.
	a.call("run_quickly", `{}`, "1", false)
	replacement := o.path + ".next"
	if err := os.WriteFile(replacement, next.program, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, o.path); err != nil {
		t.Fatal(err)
	}
	a.call("run_quickly", `{}`, "2", false)
	if number, got := a.receiveResult(); number != slow || got != 1.0 {
		t.Errorf("%d gives %v, but %d was asked before the change", number, got, slow)
	}
}

// TestMCPTools checks the names of tools when names clash, and programs that
// can't answer.
func TestMCPTools(t *testing.T) {
	names := func(o *oracle) map[string]string {
		t.Helper()
		found := map[string]string{}
		for _, tool := range newAgent(o, false).ask("tools/list", "{}").Result["tools"].([]any) {
			tool := tool.(map[string]any)
			found[tool["name"].(string)] = tool["description"].(string)
		}
		return found
	}
	o := newOracle(t, map[string]string{
		"main.caja": domainImports + `import "./other"
type A struct { n Number }
const total = fn() -> Number { return 1 }
const only = fn() -> Number { return 3 }
@description("Two words")
const own = domain("My Shop") {
	concepts { concept(::A) }
	actions {
		action(::total)
		action(::only)
	}
}
`,
		"other.caja": domainImports + "type A struct { n Number }\nconst total = fn() -> Number { return 2 }\nconst other = domain(\"Other\") {\n\tconcepts { concept(::A) }\n\tactions { action(::total) }\n}\n",
	})
	found := names(o)
	if !strings.HasSuffix(found["verify"], "\nConcepts: Other.A, My Shop.A\nRules: none") {
		t.Errorf("verify says %s", found["verify"])
	}
	if len(found) != 6 {
		t.Errorf("got %v", found)
	}
	a := newAgent(o, true)
	a.call("run_My_Shop_total", "{}", "1", false)
	a.call("run_Other_total", "{}", "2", false)
	a.call("run_only", "{}", "3", false)

	// A mistake in the domains is the answer to every question.
	o = newOracle(t, map[string]string{"main.caja": domainImports + "const a = domain(\"A\")\nconst b = domain(\"A\")\n"})
	if found := names(o); len(found) != 3 {
		t.Errorf("got %v", found)
	}
	newAgent(o, true).call("describe", "{}", "error: the domains have mistakes:\n  there are two domains called A", true)

	// These don't even start.
	for source, want := range map[string]string{
		"const a = 1\n": "error: this program has no domains, so it can't answer questions\n",
		"import \"log\"\n" + domainImports + "const a = domain(\"A\")\nlog.info(\"a\", 1)\n": "error: this program can't answer questions, because it does more than that:\n  main.caja:4 uses log\n",
	} {
		o := newOracle(t, map[string]string{"main.caja": source})
		if got, code := o.ask("", "mcp"); got != want || code != 2 {
			t.Errorf("got %d and %s", code, got)
		}
	}
}
