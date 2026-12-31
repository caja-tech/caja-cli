package conformance

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
)

// threadsProgram lets requests use everything that has to be the same, or
// shared, on each of a server's threads.
const threadsProgram = `import "http"
import "log"
import "time"
type Price struct {
	name String
	cents Number
}
let router = http.newRouter()
let prices: map[String]Price = {"tea": Price{name: "tea", cents: 250}, "é": Price{name: "é", cents: 0.1}}
let scale = fn(by: Number) -> fn(Number) -> Number {
	return fn(n: Number) -> Number { return n * by }
}
let double = scale(2)
let sum = fn(n: Number, total: Number) -> Number {
	if (n == 0) { return total }
	return sum(n - 1, total + n)
}
let everyone = fn(req: http.Request) -> String { return "all" }
let priceOf = fn(prices: map[String]Price, double: fn(Number) -> Number) -> http.Handler {
	return fn(req: http.Request) -> http.Response {
		let price = prices[req.pathParams["name"]]
		log.info("price of", price)
		return http.ok("${price == Price{name: price.name, cents: price.cents}} ${double(price.cents)} ${sum(20000, 0)}")
	}
}
router.get("/price/:name", priceOf(prices, double))
router.get("/rate", http.rateLimiter(0.001, 40, everyone)(fn(req: http.Request) -> http.Response {
	return http.ok("in")
}))
router.get("/few", http.concurrencyLimiter(3, everyone)(fn(req: http.Request) -> http.Response {
	time.sleep(time.milliseconds(300))
	return http.ok("in")
}))
router.get("/export/:id", fn(req: http.Request) -> http.Response {
	log.export([req.pathParams["id"], "row"])
	return http.ok("true")
})
router.get("/forget", fn(req: http.Request) -> http.Response {
	let none: [Number] = []
	async none[0]
	return http.ok("forgotten")
})
`

// askMany sends requests at the same time and counts the answers.
func askMany(s *server, count int, path func(int) string) map[string]int {
	return askManyWith(s, http.MethodGet, count, path)
}

func askManyWith(s *server, method string, count int, path func(int) string) map[string]int {
	answers := map[string]int{}
	// It keeps connections for later, since a machine only has so many ports.
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: count}}
	defer client.CloseIdleConnections()
	var mutex sync.Mutex
	var group sync.WaitGroup
	for i := range count {
		group.Go(func() {
			request, err := http.NewRequest(method, "http://"+s.address+path(i), nil)
			if err != nil {
				panic(err)
			}
			response, err := client.Do(request)
			answer := fmt.Sprint(err)
			if err == nil {
				body, _ := io.ReadAll(response.Body)
				response.Body.Close()
				answer = fmt.Sprintf("%d %s", response.StatusCode, body)
			}
			mutex.Lock()
			defer mutex.Unlock()
			answers[answer]++
		})
	}
	group.Wait()
	return answers
}

func TestServerThreads(t *testing.T) {
	always := func(path string) func(int) string { return func(int) string { return path } }
	for name, listen := range map[string]string{
		"main": "http.listen(router, 1)\n",
		// The program goes on, so its first thread has to answer.
		"another task": "let served = async http.listen(router, 1)\nlet late = 1\nawait served\n",
	} {
		for _, threads := range []int{1, 2, 8} {
			t.Run(fmt.Sprintf("%s with %d", name, threads), func(t *testing.T) {
				t.Parallel()
				folder := t.TempDir()
				export := filepath.Join(folder, "export.csv")
				source := threadsProgram + listen + "log.info(\"after\", double(4))\n"
				path := compile(t, folder, source)
				var output, errors bytes.Buffer
				command := exec.Command(runtimetest.Build(t), path)
				port := freePort(t)
				command.Env = append(os.Environ(), fmt.Sprintf("%s=%d", ilruntime.PortVariable, port),
					fmt.Sprintf("CAJA_THREADS=%d", threads), "CAJA_EXPORT_PATH="+export)
				command.Stdout, command.Stderr = &output, &errors
				if err := command.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = command.Process.Kill() })
				s := &server{t: t, command: command, address: fmt.Sprintf("127.0.0.1:%d", port)}
				waitFor(t, s.address)

				expect := func(got map[string]int, want map[string]int) {
					t.Helper()
					if fmt.Sprint(got) != fmt.Sprint(want) {
						t.Errorf("got %v, want %v", got, want)
					}
				}
				expect(askMany(s, 100, always("/price/tea")), map[string]int{"200 true 500 200010000": 100})
				expect(askMany(s, 20, always("/price/%C3%A9")), map[string]int{"200 true 0.2 200010000": 20})
				expect(askMany(s, 100, always("/rate")), map[string]int{"200 in": 40, "429 too many requests": 60})
				expect(askMany(s, 30, always("/few")), map[string]int{"200 in": 3, "429 too many concurrent requests": 27})
				expect(askMany(s, 50, func(i int) string { return fmt.Sprintf("/export/%d", i) }), map[string]int{"200 true": 50})
				expect(askMany(s, 1, always("/forget")), map[string]int{"200 forgotten": 1})

				_ = command.Process.Signal(syscall.SIGTERM)
				_ = command.Wait()
				if code := command.ProcessState.ExitCode(); code != 1 || !strings.Contains(errors.String(), "error: index out of range") {
					t.Errorf("a task that failed is lost: code %d, %s", code, &errors)
				}
				lines := map[string]int{}
				for _, line := range strings.Split(strings.TrimSpace(output.String()), "\n") {
					if strings.HasSuffix(line, `,"row"]`) {
						line = "row"
					}
					lines[line]++
				}
				expect(lines, map[string]int{
					"[INFO] price of Price { name: tea, cents: 250 }": 100,
					"[INFO] price of Price { name: é, cents: 0.1 }":   20,
					"row": 50, "[INFO] after 8": 1,
				})
				rows, _ := os.ReadFile(export)
				seen := map[string]bool{}
				for _, row := range strings.Fields(string(rows)) {
					seen[row] = true
				}
				if len(seen) != 50 || !seen["49,row"] {
					t.Errorf("the export has %d different rows, want 50:\n%s", len(seen), rows)
				}
			})
		}
	}
}

// waitFor returns when something listens at the address.
func waitFor(t *testing.T, address string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if response, err := http.Get("http://" + address + "/nothing"); err == nil {
			response.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the server didn't start")
		}
	}
}

func TestThreadsVariable(t *testing.T) {
	path := compile(t, t.TempDir(), "let a = 1\n")
	for value, code := range map[string]int{"": 0, "1": 0, "256": 0, "0": 2, "257": 2, "two": 2} {
		command := exec.Command(runtimetest.Build(t), path)
		command.Env = append(os.Environ(), "CAJA_THREADS="+value)
		output, _ := command.CombinedOutput()
		if got := command.ProcessState.ExitCode(); got != code {
			t.Errorf("%q: got code %d, want %d\n%s", value, got, code, output)
		}
	}
}
