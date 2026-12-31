//go:build unix

package conformance

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"caja-cli/internal/ilruntime/runtimetest"
)

// site is a program that answers over HTTP.
type site struct {
	t    *testing.T
	url  string
	stop func() error
}

// newSite starts a program on a free port.
func newSite(o *oracle, environment []string, options ...string) *site {
	o.t.Helper()
	command := exec.Command(runtimetest.Build(o.t), append([]string{o.path, "serve", "--port", "0"}, options...)...)
	command.Env = append(command.Environ(), environment...)
	stderr, err := command.StderrPipe()
	if err != nil {
		o.t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		o.t.Fatal(err)
	}
	lines := bufio.NewReader(stderr)
	line, err := lines.ReadString('\n')
	address, isListening := strings.CutPrefix(strings.TrimSpace(line), "Listening on ")
	s := &site{t: o.t, url: address}
	s.stop = func() error {
		s.stop = func() error { return nil }
		_ = command.Process.Signal(syscall.SIGTERM)
		rest, _ := io.ReadAll(lines)
		if len(rest) > 0 {
			return fmt.Errorf("%w after %s", command.Wait(), rest)
		}
		return command.Wait()
	}
	o.t.Cleanup(func() {
		if err := s.stop(); err != nil {
			o.t.Errorf("the server ended with %v", err)
		}
	})
	if err != nil || !isListening {
		o.t.Fatalf("it doesn't listen: %v, %s", err, line)
	}
	return s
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

// TestSameAnswers asks the same random questions in all three ways.
func TestSameAnswers(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": exposing(designExample(t), "exposeMCP(finance)")})
	s := newSite(o, nil)
	a := newAgent(o, true)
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
		structured := a.call(tool, arguments, strings.TrimSuffix(text, "\n"), status != 200)
		if want := decoded(t, data); !reflect.DeepEqual(structured, want) {
			t.Errorf("%q gives\n%v\nbut MCP\n%v", command, want, structured)
		}
	}
	// Otherwise, this doesn't test much.
	if codes[0] < 20 || codes[2] < 10 || codes[4] < 10 {
		t.Errorf("the questions are too similar: %v", codes)
	}
}

func TestServe(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": designExample(t)})
	s := newSite(o, nil)
	_, _, headers := s.request("GET", "/describe", "")
	if got := headers.Get("Content-Type"); got != "application/json" {
		t.Errorf("the type is %s", got)
	}
	s.expect(400, `{"error":"verify needs data"}`, "POST", "/verify/Invoice", "")
	s.expect(400, `{"error":"this doesn't fit Invoice: invalid JSON: 'total' appears a second time at line 1, column 12"}`, "POST", "/verify/Invoice", `{"total":1,"total":2}`)
	s.expect(400, `{"error":"this doesn't fit netWorthOf(sheet: BalanceSheet): sheet is missing"}`, "POST", "/run/netWorthOf", "")
	s.expect(200, `{"samples":[{"seed":1,"value":{"assets":3919,"liabilities":3571,"netWorth":348},"broken":[]}]}`, "POST", "/generate/BalanceSheet", "")
	s.expect(400, `{"error":"generate has no 'name'. It takes count, seed, invalid, breaks"}`, "POST", "/generate/BalanceSheet", `{"name":"Invoice"}`)
	s.expect(400, `{"error":"the options for generate are an object"}`, "POST", "/generate/BalanceSheet", `[]`)
	s.expect(400, `{"error":"invalid JSON: expected a key in quotes at line 1, column 2"}`, "POST", "/generate/BalanceSheet", `{`)
	s.expect(404, "404 page not found\n", "GET", "/", "")
	s.expect(404, "404 page not found\n", "POST", "/mcp", "{}")
	s.expect(405, "Method Not Allowed\n", "GET", "/verify/Invoice", "")
	if err := s.stop(); err != nil {
		t.Errorf("it stopped with %v", err)
	}
}

// TestServeProtection has a case for each protection.
func TestServeProtection(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": designExample(t)})
	const token = "a-long-enough-token"
	const otherSite, otherName, noToken = `{"error":"other websites can't ask"}`, `{"error":"ask for localhost or 127.0.0.1"}`, `{"error":"this needs the header Authorization: Bearer \u003ctoken\u003e"}`

	local := newSite(o, nil)
	if !strings.HasPrefix(local.url, "http://127.0.0.1:") {
		t.Errorf("by default, it listens on %s", local.url)
	}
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
		local.expect(403, otherSite, "GET", "/unknown", "", "Host", "localhost", "Origin", "http://"+name)
	}

	// Everybody can reach this one, so the name doesn't matter, but the token.
	open := newSite(o, []string{"CAJA_ORACLE_TOKEN=" + token}, "--host", "0.0.0.0")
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

	free := newSite(o, nil, "--host=0.0.0.0", "--no-token")
	free.expect(200, fine, "POST", "/verify/Invoice", invoice, "Host", "example.com")
	free.expect(403, otherSite, "POST", "/verify/Invoice", invoice, "Origin", "https://example.com")

	for _, test := range []struct {
		token, options, want string
	}{
		{"", "--host 0.0.0.0", "others can reach 0.0.0.0, so CAJA_ORACLE_TOKEN has to hold a token for them. Suggestion: use --no-token if everybody may ask"},
		{"", "--host ::", "others can reach ::, so CAJA_ORACLE_TOKEN has to hold a token for them. Suggestion: use --no-token if everybody may ask"},
		{"short", "", "CAJA_ORACLE_TOKEN needs at least 16 characters: letters, digits or signs, without spaces"},
		{"a token with spaces", "", "CAJA_ORACLE_TOKEN needs at least 16 characters: letters, digits or signs, without spaces"},
		{token, "--no-token", "use either --no-token or CAJA_ORACLE_TOKEN"},
		{"", "--host example.com", "--host is an IP address of this machine, such as 0.0.0.0 for all of them, not 'example.com'"},
		{"", "--port 70000", "--port goes from 0 to 65535, not '70000'"},
		{"", "--port", "--port needs a value"},
		{"", "--timeout 0", "--timeout is a number of seconds, at most 86400, not '0'"},
		{"", "--json", "'serve' doesn't take '--json', only --port, --host, --timeout and --no-token"},
	} {
		t.Setenv("CAJA_ORACLE_TOKEN", test.token)
		got, code := o.ask("", append([]string{"serve"}, strings.Fields(test.options)...)...)
		if code != 2 || got != "error: "+test.want+"\n" {
			t.Errorf("%s %s: got %d and %s", test.token, test.options, code, got)
		}
	}
	t.Setenv("CAJA_ORACLE_TOKEN", "")
	if got, code := o.ask("", "serve", "--port", host[strings.LastIndex(host, ":")+1:]); code != 1 || !strings.HasPrefix(got, "error: cannot listen on "+host) {
		t.Errorf("a port that is taken: %d and %s", code, got)
	}
}

// TestServeTimeLimit checks that a slow question ends, and others don't wait.
func TestServeTimeLimit(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": slowDomain})
	s := newSite(o, []string{"CAJA_THREADS=2"}, "--timeout", "2")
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
	if status != 500 || !strings.HasPrefix(text, `{"error":"division by zero\n    at main.divide (main.caja:16)\n`) {
		t.Errorf("got %d and %s", status, text)
	}
}
