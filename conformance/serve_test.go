//go:build unix

package conformance

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
)

// site is a program that answers over HTTP.
type site struct {
	t    *testing.T
	url  string
	stop func() error
	// output is what it has written, once it has stopped.
	output *strings.Builder
	// fails is set if questions fail, which the program writes down too.
	fails bool
}

// newSite starts a program that exposes its domain, on a free port.
func newSite(o *oracle, environment ...string) *site {
	o.t.Helper()
	return newSiteWith(o, nil, environment...)
}

// newSiteWith also gives the program options.
func newSiteWith(o *oracle, options []string, environment ...string) *site {
	o.t.Helper()
	port := freePort(o.t)
	command := exec.Command(runtimetest.Build(o.t), append([]string{o.path}, options...)...)
	command.Env = append(command.Environ(), fmt.Sprintf("%s=%d", ilruntime.PortVariable, port))
	command.Env = append(command.Env, environment...)
	var output strings.Builder
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		o.t.Fatal(err)
	}
	address := fmt.Sprintf("127.0.0.1:%d", port)
	s := &site{t: o.t, url: "http://" + address, output: &output}
	s.stop = func() error {
		s.stop = func() error { return nil }
		_ = command.Process.Signal(syscall.SIGTERM)
		err := command.Wait()
		if err != nil || (output.Len() > 0) != s.fails {
			return fmt.Errorf("%v after %s", err, &output)
		}
		return nil
	}
	o.t.Cleanup(func() {
		if err := s.stop(); err != nil {
			o.t.Errorf("the server ended with %v", err)
		}
	})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if connection, err := net.Dial("tcp", address); err == nil {
			connection.Close()
			return s
		}
		if time.Now().After(deadline) {
			o.t.Fatal("it doesn't listen")
		}
	}
}

func (s *site) request(method, path, body string, headers ...string) (int, string, http.Header) {
	s.t.Helper()
	request, err := http.NewRequestWithContext(s.t.Context(), method, s.url+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		if headers[i] == "Host" {
			request.Host = headers[i+1]
		} else {
			request.Header.Set(headers[i], headers[i+1])
		}
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		s.t.Fatal(err)
	}
	defer response.Body.Close()
	text, err := io.ReadAll(response.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return response.StatusCode, string(text), response.Header
}

func (s *site) expect(status int, want, method, path, body string, headers ...string) {
	s.t.Helper()
	if got, text, _ := s.request(method, path, body, headers...); got != status || text != want {
		s.t.Errorf("%s %s %s %v gives %d and\n%s\nwant %d and\n%s", method, path, body, headers, got, text, status, want)
	}
}

func decoded(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("%v in %s", err, text)
	}
	return value
}

// TestSameAnswers asks the same random questions in all four ways.
func TestSameAnswers(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": exposing(designExample(t), "async exposeMCP(finance)\nexposeHTTP(finance)")})
	s := newSite(o)
	// Another copy of the program, since the port of the first one is taken.
	a := newAgentOnFreePort(o)
	random := rand.New(rand.NewSource(9))
	pick := func(from ...string) string { return from[random.Intn(len(from))] }
	number := func() string { return pick("0", "1", "2", "3", "0.1", "0.2", "0.30", "-1", "1e2", `"1"`, "null") }
	sheet := func() string {
		if random.Intn(3) == 0 {
			return fmt.Sprintf(`{"assets":3,"liabilities":%s,"netWorth":%s}`, pick("1", "3.0"), pick("2", "0"))
		}
		return fmt.Sprintf(`{"assets":%s,"liabilities":%s,"netWorth":%s}`, number(), number(), number())
	}
	codes := map[int]int{}
	for range 100 {
		var name, tool, path, body, arguments string
		var command []string
		switch kind := random.Intn(10); {
		case kind == 0:
			command, tool, path, arguments = []string{"describe"}, "describe", "/describe", "{}"
		case kind < 5:
			name = pick("BalanceSheet", "Finance.Accounting.BalanceSheet", "Invoice", "balances", "paymentMatches", "Bill")
			switch name {
			case "Invoice":
				body = fmt.Sprintf(`{"total":%s}`, number())
			case "balances":
				body = fmt.Sprintf(`{"sheet":%s}`, sheet())
			case "paymentMatches":
				body = fmt.Sprintf(`{"payment":{"amount":%s},"invoice":{"total":%s}}`, number(), number())
			default:
				body = sheet()
			}
			command, tool, path = []string{"verify", name, body}, "verify", "/verify/"+name
			arguments = fmt.Sprintf(`{"name":%q,"data":%s}`, name, body)
		case kind < 7:
			body = pick(`{"sheet":`+sheet()+`}`, `{}`, `{"sheet":5}`)
			command, tool, path, arguments = []string{"run", "netWorthOf", body}, "run_netWorthOf", "/run/netWorthOf", body
		default:
			name = pick("BalanceSheet", "BalanceSheet", "BalanceSheet", "Invoice")
			count, seed := 1+random.Intn(5), random.Intn(10000)-5000
			command = []string{"generate", name, fmt.Sprintf("--count=%d", count), fmt.Sprintf("--seed=%d", seed)}
			options := fmt.Sprintf(`"count":%d,"seed":%d`, count, seed)
			switch random.Intn(3) {
			case 0:
				command, options = append(command, "--invalid"), options+`,"invalid":true`
			case 1:
				command, options = append(command, "--breaks=balances"), options+`,"breaks":"balances"`
			}
			tool, path, body = "generate", "/generate/"+name, "{"+options+"}"
			arguments = fmt.Sprintf(`{"name":%q,%s}`, name, options)
		}

		text, code := o.ask("", command...)
		data, _ := o.ask("", append(command, "--json")...)
		codes[code]++
		// A mistake is an error everywhere, and a broken rule nowhere.
		method, status := "POST", map[int]int{0: 200, 1: 500, 2: 400, 4: 200}[code]
		if tool == "describe" {
			method = "GET"
		}
		gotStatus, got, _ := s.request(method, path, body)
		if gotStatus != status || got+"\n" != data {
			t.Errorf("%q gives %d and\n%s\nbut HTTP %d and\n%s", command, code, data, gotStatus, got)
		}
		want := strings.TrimSuffix(text, "\n")
		structured := a.call(tool, arguments, want, status != 200)
		if overHTTP := s.call(tool, arguments, want, status != 200); !reflect.DeepEqual(overHTTP, structured) {
			t.Errorf("%q gives\n%v\nbut MCP over HTTP\n%v", command, structured, overHTTP)
		}
		if want := decoded(t, data); !reflect.DeepEqual(structured, want) {
			t.Errorf("%q gives\n%v\nbut MCP\n%v", command, want, structured)
		}
	}
	// Otherwise, this doesn't test much.
	if codes[0] < 20 || codes[2] < 10 || codes[4] < 10 {
		t.Errorf("the questions are too similar: %v", codes)
	}
}

// newAgentOnFreePort starts a program that has a server too. That one goes on
// when the agent is gone.
func newAgentOnFreePort(o *oracle) *agent {
	o.t.Helper()
	command := exec.Command(runtimetest.Build(o.t), o.path)
	command.Env = append(command.Environ(), fmt.Sprintf("%s=%d", ilruntime.PortVariable, freePort(o.t)))
	input, _ := command.StdinPipe()
	output, _ := command.StdoutPipe()
	if err := command.Start(); err != nil {
		o.t.Fatal(err)
	}
	a := &agent{t: o.t, input: input, lines: make(chan string, 100), isCurrent: true}
	go func() {
		defer close(a.lines)
		for scanner := bufio.NewScanner(output); scanner.Scan(); {
			a.lines <- scanner.Text()
		}
	}()
	o.t.Cleanup(func() {
		input.Close()
		time.Sleep(100 * time.Millisecond)
		if err := command.Process.Signal(syscall.SIGTERM); err != nil {
			o.t.Errorf("the server is gone too: %v", err)
		}
		for range a.lines {
		}
		if err := command.Wait(); err != nil {
			o.t.Errorf("it ended with %v", err)
		}
	})
	return a
}

// call calls a tool at /mcp, and returns its structured result.
func (s *site) call(tool, arguments, want string, isError bool) any {
	s.t.Helper()
	got, gotError, data := s.useTool(tool, arguments)
	if got != want || gotError != isError {
		s.t.Errorf("%s %s gives %t and\n%s\nwant\n%s", tool, arguments, gotError, got, want)
	}
	return data
}

func (s *site) useTool(tool, arguments string) (text string, isError bool, data any) {
	s.t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{%s,"name":%q,"arguments":%s}}`, currentMeta, tool, arguments)
	status, answered, _ := s.request("POST", "/mcp", body, "MCP-Protocol-Version", "2026-07-28", "Mcp-Method", "tools/call", "Mcp-Name", tool)
	var answer struct {
		Result struct {
			Content           []struct{ Text string }
			StructuredContent any
			IsError           bool
		}
	}
	if err := json.Unmarshal([]byte(answered), &answer); err != nil || status != 200 || len(answer.Result.Content) != 1 {
		s.t.Fatalf("%s %s gives %d and %s (%v)", tool, arguments, status, answered, err)
	}
	return answer.Result.Content[0].Text, answer.Result.IsError, answer.Result.StructuredContent
}

func TestServe(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": exposing(designExample(t), "exposeHTTP(finance)")})
	s := newSite(o)
	_, _, headers := s.request("GET", "/describe", "")
	if got := headers.Get("Content-Type"); got != "application/json" {
		t.Errorf("the type is %s", got)
	}
	s.expect(400, `{"error":"verify needs data"}`, "POST", "/verify/Invoice", "")
	s.expect(400, `{"error":"this doesn't fit Invoice: invalid JSON: 'total' appears a second time at line 1, column 12"}`, "POST", "/verify/Invoice", `{"total":1,"total":2}`)
	s.expect(400, `{"error":"this doesn't fit netWorthOf(sheet: BalanceSheet): sheet is missing"}`, "POST", "/run/netWorthOf", "")
	s.expect(200, `{"samples":[{"seed":1,"value":{"assets":3919,"liabilities":3571,"netWorth":348},"broken":[]}]}`, "POST", "/generate/BalanceSheet", "")
	s.expect(400, `{"error":"options has no 'name'"}`, "POST", "/generate/BalanceSheet", `{"name":"Invoice"}`)
	s.expect(400, `{"error":"expected an object for options, got an array"}`, "POST", "/generate/BalanceSheet", `[]`)
	s.expect(400, `{"error":"invalid JSON: expected a key in quotes at line 1, column 2"}`, "POST", "/generate/BalanceSheet", `{`)
	s.expect(404, "404 page not found\n", "GET", "/", "")
	s.expect(405, "Method Not Allowed\n", "GET", "/verify/Invoice", "")
	if err := s.stop(); err != nil {
		t.Errorf("it stopped with %v", err)
	}
}

// TestServeProtection has a case for each protection.
func TestServeProtection(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": exposing(designExample(t), "exposeHTTP(finance)")})
	const token = "a-long-enough-token"
	const otherSite, otherName, noToken = `{"error":"other websites can't ask"}`, `{"error":"ask for localhost or 127.0.0.1"}`, `{"error":"this needs the header Authorization: Bearer \u003ctoken\u003e"}`

	exposed := func(options string) *oracle {
		return newOracle(t, map[string]string{"main.caja": exposing(designExample(t), "exposeHTTP(finance, "+options+")")})
	}

	local := newSite(o)
	host := strings.TrimPrefix(local.url, "http://")
	const invoice = `{"total":5}`
	const fine = `{"valid":null,"broken":[],"checked":[],"unchecked":[{"description":"A payment must be for the whole invoice","domain":"Finance.Accounting","name":"paymentMatches","needs":"payment: Payment, invoice: Invoice"}]}`
	for _, headers := range [][]string{
		nil, {"Origin", local.url}, {"Host", "LOCALHOST:1234"}, {"Host", "localhost"}, {"Host", "[::1]:80"}, {"Host", "[::1]"}, {"Host", "127.1.2.3"},
	} {
		local.expect(200, fine, "POST", "/verify/Invoice", invoice, headers...)
	}
	for _, origin := range []string{"https://example.com", "null", "http://localhost:1", "http://" + host + ".example.com", "http://example.com/" + host} {
		local.expect(403, otherSite, "POST", "/verify/Invoice", invoice, "Origin", origin)
	}
	// Such a name can lead to this machine too.
	for _, name := range []string{"example.com", "example.com:80", "localhost.example.com", "127.0.0.1.example.com", "10.0.0.1", "[::2]:80"} {
		local.expect(403, otherName, "POST", "/verify/Invoice", invoice, "Host", name)
		local.expect(403, otherName, "POST", "/mcp", "{}", "Host", name)
		local.expect(403, otherSite, "GET", "/unknown", "", "Host", "localhost", "Origin", "http://"+name)
	}

	// Everybody can reach this one, so the name doesn't matter, but the token.
	open := newSite(exposed(`host: "0.0.0.0"`), "CAJA_ORACLE_TOKEN="+token)
	open.expect(200, fine, "POST", "/verify/Invoice", invoice, "Authorization", "Bearer "+token, "Host", "example.com")
	open.expect(200, fine, "POST", "/verify/Invoice", invoice, "Authorization", "bearer "+token)
	open.expect(403, otherSite, "POST", "/verify/Invoice", invoice, "Authorization", "Bearer "+token, "Origin", "https://example.com")
	for _, given := range []string{"", token, "Basic " + token, "Bearer", "Bearer ", "Bearer " + token + "s", "Bearer " + token[1:], "Bearer " + strings.ToUpper(token)} {
		open.expect(401, noToken, "POST", "/verify/Invoice", invoice, "Authorization", given)
		open.expect(401, noToken, "GET", "/unknown", "", "Authorization", given)
	}
	open.expect(401, noToken, "GET", "/describe?token="+token, "")
	if _, _, headers := open.request("GET", "/describe", ""); headers.Get("WWW-Authenticate") != "Bearer" {
		t.Errorf("a client can't know what to send: %v", headers)
	}

	free := newSite(exposed(`host: "0.0.0.0", isPublic: true`))
	free.expect(200, fine, "POST", "/verify/Invoice", invoice, "Host", "example.com")
	free.expect(403, otherSite, "POST", "/verify/Invoice", invoice, "Origin", "https://example.com")
	// Whoever runs it can still ask for a token.
	newSite(exposed(`host: "0.0.0.0", isPublic: true`), "CAJA_ORACLE_TOKEN="+token).expect(401, noToken, "GET", "/describe", "")

	for _, test := range []struct {
		token, options, want string
	}{
		{"", `host: "0.0.0.0"`, "others can reach 0.0.0.0, so CAJA_ORACLE_TOKEN has to hold a token for them. Suggestion: use isPublic: true if everybody may ask"},
		{"", `host: "::"`, "others can reach ::, so CAJA_ORACLE_TOKEN has to hold a token for them. Suggestion: use isPublic: true if everybody may ask"},
		{"short", "", "CAJA_ORACLE_TOKEN needs at least 16 characters: letters, digits or signs, without spaces"},
		{"a token with spaces", "", "CAJA_ORACLE_TOKEN needs at least 16 characters: letters, digits or signs, without spaces"},
		{"", `host: "example.com"`, "the host is an IP address of this machine, such as 0.0.0.0 for all of them, and not 'example.com'"},
		{"", "port: 70000", "invalid port 70000: it goes from 0 to 65535"},
		{"", "timeoutSeconds: 0", "a call of a tool may take from 0.001 to 86400 seconds, and not 0"},
		{"", "port: " + host[strings.LastIndex(host, ":")+1:], "cannot listen on " + host + ": "},
	} {
		t.Setenv("CAJA_ORACLE_TOKEN", test.token)
		if got, code := exposed(test.options).ask(""); code != 1 || !strings.HasPrefix(got, "error: "+test.want) {
			t.Errorf("%s %s: got %d and %s", test.token, test.options, code, got)
		}
	}
}

// TestServeMCP checks what is different about MCP over HTTP.
func TestServeMCP(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": exposing(designExample(t), "exposeHTTP(finance)")})
	s := newSite(o)
	message := func(method, params string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":{%s%s}}`, method, currentMeta, params)
	}
	current := func(method string, others ...string) []string {
		return append([]string{"MCP-Protocol-Version", "2026-07-28", "Mcp-Method", method}, others...)
	}
	const verify = `,"name":"verify","arguments":{"name":"Invoice","data":{"total":"5"}}`
	const answer = `"content":[{"type":"text","text":"error: this doesn't fit Invoice: total: expected a Number, got a String"}],"structuredContent":{"error":"this doesn't fit Invoice: total: expected a Number, got a String"},"isError":true`

	status, text, headers := s.request("POST", "/mcp", message("tools/call", verify), current("tools/call", "Mcp-Name", "verify")...)
	if want := `{"jsonrpc":"2.0","id":1,"result":{"resultType":"complete",` + answer; status != 200 || !strings.HasPrefix(text, want) || headers.Get("Content-Type") != "application/json" {
		t.Errorf("got %d and %s", status, text)
	}
	failure := func(status, code int, message, method, body string, headers ...string) {
		t.Helper()
		s.expect(status, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"error":{"code":%d,"message":%q}}`, code, message), method, "/mcp", body, headers...)
	}
	const like = "', like in the body"
	failure(400, -32020, "the header MCP-Protocol-Version has to be '2026-07-28"+like, "POST", message("tools/list", ""))
	failure(400, -32020, "the header MCP-Protocol-Version has to be '2026-07-28"+like, "POST", message("tools/list", ""), "MCP-Protocol-Version", "2025-11-25")
	failure(400, -32020, "the header Mcp-Method has to be 'tools/list"+like, "POST", message("tools/list", ""), current("tools/call")...)
	failure(400, -32020, "the header Mcp-Name has to be 'verify"+like, "POST", message("tools/call", verify), current("tools/call")...)
	failure(400, -32020, "the header Mcp-Name has to be 'verify"+like, "POST", message("tools/call", verify), current("tools/call", "Mcp-Name", "describe")...)
	failure(400, -32602, "_meta needs io.modelcontextprotocol/protocolVersion, or start with initialize for an older version", "POST", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, current("tools/list")...)
	failure(404, -32601, "unknown method 'ping'", "POST", message("ping", ""), current("ping")...)
	failure(200, -32602, "Unknown tool: a", "POST", message("tools/call", `,"name":"a"`), current("tools/call", "Mcp-Name", "a")...)
	s.expect(400, `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"invalid JSON: expected a value at line 1, column 1"}}`, "POST", "/mcp", "x")
	s.expect(405, "Method Not Allowed\n", "GET", "/mcp", "")
	s.expect(405, "Method Not Allowed\n", "DELETE", "/mcp", "")

	// Older versions. Requests of one client can reach different threads, so
	// nothing depends on an earlier one.
	for range 20 {
		status, text, headers := s.request("POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
		if status != 200 || !strings.HasPrefix(text, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{"listChanged":false}}`) || headers.Get("Mcp-Session-Id") != "" {
			t.Fatalf("got %d and %s", status, text)
		}
	}
	s.expect(202, "", "POST", "/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "MCP-Protocol-Version", "2025-11-25")
	for _, version := range [][]string{nil, {"MCP-Protocol-Version", "2025-06-18"}} {
		s.expect(200, `{"jsonrpc":"2.0","id":1,"result":{`+answer+`}}`, "POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{`+verify[1:]+`}}`, version...)
	}
	failure(200, -32601, "unknown method 'a'", "POST", `{"jsonrpc":"2.0","id":1,"method":"a"}`, "MCP-Protocol-Version", "2025-11-25")
	s.expect(400, `{"jsonrpc":"2.0","id":1,"error":{"code":-32022,"message":"Unsupported protocol version","data":{"supported":["2026-07-28","2025-11-25","2025-06-18","2025-03-26","2024-11-05"],"requested":"1900-01-01"}}}`,
		"POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "MCP-Protocol-Version", "1900-01-01")
}

// TestServeTimeLimit checks that a slow question ends, and others don't wait.
func TestServeTimeLimit(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": exposing(slowDomain, "exposeHTTP(slow, timeoutSeconds: 2)")})
	s := newSite(o, "CAJA_THREADS=2")
	s.fails = true
	type result struct {
		status int
		text   string
	}
	slow := make(chan result)
	start := time.Now()
	go func() {
		response, err := http.Post(s.url+"/run/spin", "application/json", strings.NewReader(`{"n":1}`))
		if err != nil {
			slow <- result{0, err.Error()}
			return
		}
		defer response.Body.Close()
		text, _ := io.ReadAll(response.Body)
		slow <- result{response.StatusCode, string(text)}
	}()
	time.Sleep(200 * time.Millisecond)
	s.expect(200, `{"result":0.25}`, "POST", "/run/divide", `{"by":4}`)
	if took := time.Since(start); took > 1800*time.Millisecond {
		t.Errorf("the second question took %v", took)
	}
	if got := <-slow; got.status != 500 || !strings.HasPrefix(got.text, `{"error":"it took longer than the time limit of 2 seconds\n    at main.spin`) {
		t.Errorf("got %+v", got)
	}
	status, text, _ := s.request("POST", "/run/divide", `{"by":0}`)
	if status != 500 || !strings.HasPrefix(text, `{"error":"division by zero\n    at main.divide (main.caja:17)\n`) {
		t.Errorf("got %d and %s", status, text)
	}
}

const handlerProgram = `import "http"
import "log"
import "mcp"
const add = fn(a: Number, b: Number) -> Number { return a + b }
const divide = fn(by: Number) -> Number { return 1 / by }
const spin = fn(n: Number) -> Number {
	if (n < 0) { return n }
	return spin(n + 1)
}
const marked = fn(next: http.Handler) -> http.Handler {
	return fn(request: http.Request) -> http.Response {
		let response = next(request)
		return http.Response { status: response.status, headers: { "X-Marked": "yes" }, body: response.body }
	}
}
let router = http.newRouter()
router.use(marked)
router.post("/agents", mcp.handler([mcp.tool(::add, "Adds"), mcp.tool(::divide, "Divides"), mcp.tool(::spin, "Never ends")], "Arithmetic", 0.3))
let safely = http.reportErrors(0.3)
router.get("/fails", safely(fn(request: http.Request) -> http.Response { return http.ok("${divide(0)}") }))
router.get("/hides", fn(request: http.Request) -> http.Response { return http.ok("${divide(0)}") })
router.get("/spins", safely(fn(request: http.Request) -> http.Response { return http.ok("${spin(1)}") }))
router.get("/status", safely(fn(request: http.Request) -> http.Response { return http.text(99, "") }))
router.get("/works", safely(fn(request: http.Request) -> http.Response { return http.text(201, "${request.headers}") }))
log.info("starting", 1)
http.listen(router, 8080, host: "localhost", tokenVariable: "TEST_TOKEN")
log.info("stopped", 1)
`

// TestHandlers uses what exposeHTTP is made of, without domains.
func TestHandlers(t *testing.T) {
	const token = "a-long-enough-token"
	for _, threads := range []string{"1", "4"} {
		s := newSite(newOracle(t, map[string]string{"main.caja": handlerProgram}), "TEST_TOKEN="+token, "CAJA_THREADS="+threads)
		allowed := []string{"Authorization", "Bearer " + token, "User-Agent", "test", "Accept-Encoding", "identity"}
		s.expect(401, `{"error":"this needs the header Authorization: Bearer \u003ctoken\u003e"}`, "GET", "/works", "")
		// The handler doesn't see the token. Without onlyOwnSite, any website may ask.
		s.expect(201, "{Accept-Encoding: identity, Origin: https://example.com, User-Agent: test}", "GET", "/works", "", append(allowed, "Origin", "https://example.com")...)
		s.expect(500, `{"error":"division by zero\n    at main.divide (main.caja:5)\n    at main.fn1 (main.caja:20)"}`, "GET", "/fails", "", allowed...)
		s.expect(500, "internal server error\n", "GET", "/hides", "", allowed...)
		s.expect(500, `{"error":"a response can't have the status 99"}`, "GET", "/status", "", allowed...)
		if status, text, _ := s.request("GET", "/spins", "", allowed...); status != 500 || !strings.HasPrefix(text, `{"error":"it took longer than the time limit of 0.3 seconds\n    at main.spin`) {
			t.Errorf("got %d and %s", status, text)
		}

		// The version that has batches. All calls of one run at the same time,
		// and middleware applies to an agent too.
		call := func(id int, name, arguments string) string { return toolCall(id, name, arguments) }
		start := time.Now()
		status, text, headers := s.request("POST", "/agents", "["+strings.Join([]string{
			call(1, "spin", `{"n":1}`), call(2, "add", `{"a":0.1,"b":0.2}`), call(3, "spin", `{"n":2}`), call(4, "divide", `{"by":0}`), `{"jsonrpc":"2.0","method":"notifications/x"}`,
		}, ",")+"]", allowed...)
		var answers []mcpAnswer
		if err := json.Unmarshal([]byte(text), &answers); err != nil || status != 200 || len(answers) != 4 || headers.Get("X-Marked") != "yes" {
			t.Fatalf("got %d, %v and %s", status, headers, text)
		}
		for _, want := range []string{`"id":2,"result":{"content":[{"type":"text","text":"0.3"}],"structuredContent":{"result":0.3},"isError":false}`, `"error: division by zero`, `"error: it took longer than the time limit of 0.3 seconds`} {
			if !strings.Contains(text, want) {
				t.Errorf("no %s in %s", want, text)
			}
		}
		if took := time.Since(start); took > 3*time.Second {
			t.Errorf("it took %v", took)
		}
		// Four failures over HTTP and three over MCP. It still stops cleanly.
		s.fails = true
		if err := s.stop(); err != nil {
			t.Error(err)
		}
		if output := s.output.String(); strings.Count(output, "error: ") != 7 || !strings.HasSuffix(output, "[INFO] stopped 1\n") {
			t.Errorf("it wrote %s", output)
		}
	}

	folder := t.TempDir()
	command := exec.Command(runtimetest.Build(t), "--record="+filepath.Join(folder, "tape"), newOracle(t, map[string]string{"main.caja": handlerProgram}).path)
	output, err := command.CombinedOutput()
	if want := "error: a program that offers tools can't be recorded or replayed"; err == nil || !strings.Contains(string(output), want) {
		t.Errorf("a recording gives %v and %s", err, output)
	}
}
