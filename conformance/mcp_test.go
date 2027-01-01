package conformance

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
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
	// fails is set if calls fail, which the program writes down too.
	fails bool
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

// exposing makes a program offer its domain. The call takes the first
// line, so all others move down by one.
func exposing(source, call string) string {
	return "import { exposeMCP, exposeHTTP } from \"@caja/domain\"\n" + source + "\n" + call + "\n"
}

func newAgent(o *oracle, isCurrent bool) *agent {
	o.t.Helper()
	return startAgent(o.t, isCurrent, o.path)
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
		if err := command.Wait(); err != nil || (stderr.Len() > 0) != a.fails {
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
	o := newOracle(t, map[string]string{"main.caja": exposing(designExample(t), "exposeMCP(finance)")})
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
			if want := []string{"describe", "verify", "generate", "add", "universe", "run_netWorthOf"}; !reflect.DeepEqual(names, want) {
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
			a.call("verify", `{"name":"Invoice","data":{"total":5,"total":6}}`, "error: invalid JSON: 'total' appears a second time at line 1, column 37", true)
			a.call("verify", `{"data":{}}`, "error: name is missing", true)
			a.call("verify", `{"name":"Invoice"}`, "error: data is missing", true)
			a.call("verify", `{"name":5,"data":{}}`, "error: name: expected a String, got a Number", true)
			a.call("describe", `{"name":"Invoice"}`, "error: describeQuestion has no 'name'", true)
			a.call("generate", `{"name":"Invoice","amount":5}`, "error: generateQuestion has no 'amount'", true)
			a.call("generate", `{"name":"BalanceSheet","count":1001}`, "error: count: 1001 isn't a valid SampleCount", true)
			a.call("generate", `{"name":"BalanceSheet","seed":1.5}`, "error: seed: 1.5 isn't a valid Seed", true)
			a.call("generate", `{"name":"BalanceSheet","invalid":"yes"}`, "error: invalid: expected a Boolean, got a String", true)
			a.call("generate", `{"name":"BalanceSheet","seed":1,"seed":2}`, "error: invalid JSON: 'seed' appears a second time at line 1, column 33", true)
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
	o := newOracle(t, map[string]string{"main.caja": exposing(designExample(t), "exposeMCP(finance)")})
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
	o := newOracle(t, map[string]string{"main.caja": exposing(slowDomain, "exposeMCP(slow, 0.3)")})
	a := newAgent(o, false)
	a.fails = true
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
	if got := result["content"].([]any)[0].(map[string]any)["text"].(string); !strings.HasPrefix(got, "error: division by zero\n    at main.divide (main.caja:17)\n") {
		t.Errorf("got %s", got)
	}
	a.call("run_divide", `{"by":4}`, "0.25", false)
	// What an action uses is a part of its description.
	tools := fmt.Sprint(a.ask("tools/list", "{}").Result["tools"])
	if want := "The action wait of Slow. Its result is a Number. It can be another one next time, because it uses: time."; !strings.Contains(tools, want) {
		t.Errorf("no %q in %s", want, tools)
	}

	// The answer names a law that is too slow, also if it waits for another
	// function.
	o = newOracle(t, map[string]string{"main.caja": `import { domain, concepts, concept, laws, law, exposeMCP } from "@caja/domain"
type A struct { n Number }
const search = fn(all: [A], n: Number) -> Boolean {
	if (n < 0) { return true }
	return search(all, n + 1)
}
const isSlow = fn(all: [A]) -> Boolean {
	return search(all, if (all == []) { -1 } else { 0 })
}
const own = domain("Own") {
	concepts { concept(::A) }
	laws { law(::isSlow) }
}
exposeMCP(own, 0.3)
`})
	a = newAgent(o, false)
	a.fails = true
	got := fmt.Sprint(a.ask("tools/call", `{"name":"verify","arguments":{"name":"isSlow","data":{"all":[{"n":1}]}}}`).Result["content"])
	if !strings.Contains(got, "it took longer than the time limit of 0.3 seconds\n    at main.search ") || !strings.Contains(got, "\n    at main.isSlow (main.caja:8)\n") {
		t.Errorf("a slow law gives %s", got)
	}

	o = newOracle(t, map[string]string{"main.caja": exposing(slowDomain, "exposeMCP(slow, timeoutSeconds: 0)")})
	if got, code := o.ask(""); !strings.HasPrefix(got, "error: a call of a tool may take from 0.001 to 86400 seconds, and not 0\n") || code != 1 {
		t.Errorf("a time limit of 0 gives %d and %s", code, got)
	}
}

// TestMCPCancel cancels a running question and one that waits. With more
// threads, both run.
func TestMCPCancel(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": exposing(slowDomain, "exposeMCP(slow, 60)")})
	for _, threads := range []string{"1", "4"} {
		t.Run(threads, func(t *testing.T) {
			t.Setenv("CAJA_THREADS", threads)
			testCancel(t, o)
		})
	}
}

func testCancel(t *testing.T, o *oracle) {
	a := newAgent(o, true)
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
	o := newOracle(t, map[string]string{"main.caja": exposing(slowDomain, "exposeMCP(slow, 60)")})
	t.Setenv("CAJA_THREADS", "3")
	for _, isCurrent := range []bool{true, false} {
		a := newAgent(o, isCurrent)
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
		"main.caja": exposing(domainImports+`import { every } from "./every"
import "./other"
type A struct { n Number }
const total = fn() -> Number { return 1 }
const only = fn() -> Number { return 3 }
@description("Two words")
const own = subdomain("My Shop", every) {
	concepts { concept(::A) }
	actions {
		action(::total)
		action(::only)
	}
}
`, "exposeMCP(every)"),
		"every.caja": domainImports + "const every = domain(\"Every\")\n",
		"other.caja": domainImports + "import { every } from \"./every\"\ntype A struct { n Number }\nconst total = fn() -> Number { return 2 }\nconst other = subdomain(\"Other\", every) {\n\tconcepts { concept(::A) }\n\tactions { action(::total) }\n}\n",
	})
	found := names(o)
	if !strings.HasSuffix(found["verify"], "\nConcepts: Every.Other.A, Every.My Shop.A\nRules: none\nLaws: none") {
		t.Errorf("verify says %s", found["verify"])
	}
	if len(found) != 8 {
		t.Errorf("got %v", found)
	}
	a := newAgent(o, true)
	a.call("run_Every_My_Shop_total", "{}", "1", false)
	a.call("run_Every_Other_total", "{}", "2", false)
	a.call("run_only", "{}", "3", false)

	// A mistake in the domains is the answer to every question.
	o = newOracle(t, map[string]string{"main.caja": exposing(domainImports+"const a = domain(\"A\")\nconst b = domain(\"A\")", "exposeMCP(a)")})
	if found := names(o); len(found) != 3 {
		t.Errorf("got %v", found)
	}
	newAgent(o, true).call("describe", "{}", "error: the domains have mistakes:\n  there are two domains called A", true)
}

// TestExposedDomains checks what a program offers: what it says, and no more.
func TestExposedDomains(t *testing.T) {
	const source = domainImports + `type Trip struct { days Number }
type Hotel struct { stars Number }
const isShort = fn(trip: Trip) -> Boolean { return trip.days < 5 }
const isGood = fn(hotel: Hotel) -> Boolean { return hotel.stars > 3 }
const inHotel = fn(hotel: Hotel, trip: Trip) -> Boolean { return true }
const travel = domain("Travel") {
	concepts { concept(::Trip) }
	rules {
		rule(::isShort)
		rule(::isGood)
		rule(::inHotel)
	}
}
const hotels = subdomain("Hotels", travel) { concepts { concept(::Hotel) } }
const travelers = domain("Travelers")
`
	description := func(program string) string {
		t.Helper()
		a := newAgent(newOracle(t, map[string]string{"main.caja": program}), true)
		content := a.ask("tools/call", `{"name":"describe","arguments":{}}`).Result["content"].([]any)
		return content[0].(map[string]any)["text"].(string)
	}
	const hotelPart = "Travel.Hotels\n  Concepts\n    Hotel\n      stars Number" + draft
	if got := description(exposing(source, "exposeMCP(hotels)")); got != hotelPart {
		t.Errorf("a subdomain alone gives\n%s", got)
	}
	if got := description(exposing(source, "exposeMCP(travel)")); !strings.HasPrefix(got, "Travel\n") || !strings.HasSuffix(got, "\n\n"+hotelPart) {
		t.Errorf("a domain gives\n%s", got)
	}
	// One that nothing else can name has no description, but works.
	if got := description(exposing(source, `exposeMCP(domain("Own") { concepts { concept(::Hotel) } })`)); got != "Own\n  Concepts\n    Hotel\n      stars Number"+draft {
		t.Errorf("a domain without a constant gives\n%s", got)
	}

	// A rule counts, although its domain isn't exposed. Otherwise "valid" would
	// say more than is true.
	a := newAgent(newOracle(t, map[string]string{"main.caja": exposing(source, "exposeMCP(hotels)")}), true)
	a.call("verify", `{"name":"Hotel","data":{"stars":2}}`, "Not valid. It breaks 1 rule:\n  isGood\n\nNot checked, because it needs something else:\n  inHotel(hotel: Hotel, trip: Trip)", false)
	a.call("verify", `{"name":"Trip","data":{"days":2}}`, "error: there is no concept, rule or law called 'Trip'. There is: Hotel", true)

	// It is above a domain, which has no value yet.
	early := strings.Replace(source, "const travelers", "exposeMCP(travel)\nconst travelers", 1)
	o := newOracle(t, map[string]string{"main.caja": exposing(early, "")})
	if got, code := o.ask(""); code != 1 || !strings.HasPrefix(got, "error: 'main.travelers' is read before it has a value\n") {
		t.Errorf("too early gives %d and %s", code, got)
	}

	// Nothing is offered without a word about it, and a question from the
	// command line doesn't start what is.
	o = newOracle(t, map[string]string{"main.caja": source})
	if got, code := o.ask(""); got != "" || code != 0 {
		t.Errorf("a program that exposes nothing gives %d and %s", code, got)
	}
	if got, code := o.ask("", "mcp"); code != 2 || !strings.HasPrefix(got, "error: unknown command 'mcp'\n") {
		t.Errorf("mcp gives %d and %s", code, got)
	}
	o = newOracle(t, map[string]string{"main.caja": exposing(source, "async exposeMCP(travel)\nexposeHTTP(travel, host: \"0.0.0.0\")")})
	o.expect(0, "Valid. It follows 1 rule.\n\nBut not checked, because it needs something else:\n  inHotel(hotel: Hotel, trip: Trip)", "verify", "Trip", `{"days":2}`)
}

// TestDomainEffects refuses parts of a domain that do more than calculate. The
// rest of the program can do what it wants.
func TestDomainEffects(t *testing.T) {
	const functions = `import "log"
import "date"
type A struct { n Number }
const note = fn(n: Number) -> Number {
	log.info("n", n)
	return n
}
const isNoted = fn(a: A) -> Boolean { return note(a.n) > 0 }
const save = fn(n: Number) -> Number { return note(n) }
const makeA = fn(seed: Number) -> A { return A { n: note(seed) } }
const age = fn(on: Date) -> Number { return date.diffDays(on, date.today()) }
`
	for name, part := range map[string]string{"isNoted": "rules { rule(::isNoted) }", "save": "actions { action(::save) }", "makeA": "generators { generator(::makeA) }"} {
		_, err := compileWithDomains(t, t.TempDir(), map[string]string{"main.caja": domainImports + functions + "const a = domain(\"A\") {\n\tconcepts { concept(::A) }\n\t" + part + "\n}\n"})
		if want := "'" + name + "' is a part of a domain, so it must only calculate, but it needs 'log' at main.caja:6 (main.caja:15)"; err == nil || err.Error() != want {
			t.Errorf("got %v, want %s", err, want)
		}
	}
	// The compiler doesn't follow a variable, so the library says it.
	o := newOracle(t, map[string]string{"main.caja": exposing(domainImports+functions+"const shape = ::save\nconst a = domain(\"A\") { actions { action(shape) } }", "exposeMCP(a)")})
	newAgent(o, true).call("describe", "{}", "error: the domains have mistakes:\n  A.save must only calculate, but it needs: log", true)

	// The clock is fine. And log goes to standard error.
	o = newOracle(t, map[string]string{"main.caja": exposing(domainImports+functions+"const a = domain(\"A\") { actions { action(::age) } }\nlog.info(\"started\", 1)", "exposeMCP(a)")})
	answers, stderr, err := o.talk(handshake, toolCall(1, "run_age", `{"on":"9999-12-31"}`))
	if err != nil || stderr != "[INFO] started 1\n" || len(answers) != 2 || !strings.Contains(answers[1], `"structuredContent":{"result":-29`) {
		t.Errorf("got %v, %v and %s", answers, err, stderr)
	}
}
