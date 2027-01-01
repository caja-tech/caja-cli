package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"caja-cli/internal/ilruntime/runtimetest"
)

const replayedServer = `import "http"
import "cast"
import "log"
import "time"
import "math"
import "doc"
import "shared"
let router = http.newRouter()
let everyone = fn(req: http.Request) -> String { return "everyone" }
let count = fn(n: Number, total: Number) -> Number {
	if (n == 0) { return total }
	return count(n - 1, total + n)
}
let ask = fn(path: String) -> String {
	let client = http.newClient("UPSTREAM", {"Authorization": "secret key"})
	let answer = client.get(path)
	return cast.to(answer?.body, "no answer")
}
const totals = shared.new(0)
router.get("/work/:n", fn(req: http.Request) -> http.Response {
	let total = count(25000, 0)
	# It takes several turns, so others ask for theirs meanwhile.
	let all = shared.update(totals, fn(old: Number) -> Number { return old + count(20000, 0) })
	log.info("all", all)
	log.info("work", req.pathParams["n"])
	return http.ok("${total} ${math.rand()}")
})
router.get("/relay/:n", fn(req: http.Request) -> http.Response {
	let first = async ask("/a")
	let second = async ask("/b")
	time.sleep(time.milliseconds(5))
	await first & second
	let a = unwrap first
	let b = unwrap second
	log.info("relay", "${req.pathParams["n"]} ${a} ${b} ${time.now()}")
	return http.ok(a)
})
router.get("/fail", fn(req: http.Request) -> http.Response {
	doc.write("failed.txt", req.query["why"])
	let zero = 0
	return http.ok("${1 / zero}")
})
router.get("/limited", http.rateLimiter(0.5, 2, everyone)(fn(req: http.Request) -> http.Response { return http.ok("in") }))
router.get("/shared", http.distributedRateLimiter(1, 60, everyone)(fn(req: http.Request) -> http.Response { return http.ok("in") }))
http.listen(router, 80)
log.info("stopped", time.now())
`

// recordServer runs the server above with some requests at the same time, and
// returns its IL, its recording, what it wrote and its trace.
func recordServer(t *testing.T) (program, recording, output, trace string) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "secret key" {
			t.Errorf("the client's headers are missing: %v", r.Header)
		}
		time.Sleep(time.Millisecond)
		fmt.Fprintf(w, "answer to %s", r.URL.Path)
	}))
	defer upstream.Close()
	folder := t.TempDir()
	recording = filepath.Join(folder, "recording")
	traceFile := filepath.Join(folder, "trace")
	s := startWith(t, folder, strings.Replace(replayedServer, "UPSTREAM", upstream.URL, 1),
		[]string{"--record=" + recording, "--trace=json", "--trace-limit=1000000", "--trace-file=" + traceFile},
		"CAJA_REDIS_ADDR="+startFakeRedisServer(t, []string{"*2\r\n:1\r\n:60\r\n", "*2\r\n:2\r\n:59\r\n"}))
	var group sync.WaitGroup
	for n := range 5 {
		for _, path := range []string{"/work/%d", "/relay/%d", "/limited?%d", "/shared?%d", "/fail?why=%d"} {
			group.Go(func() {
				response, err := http.Get("http://" + s.address + fmt.Sprintf(path, n))
				if err != nil {
					t.Error(err)
					return
				}
				defer response.Body.Close()
				_, _ = io.Copy(io.Discard, response.Body)
			})
		}
	}
	group.Wait()
	if err := s.stop(syscall.SIGINT); err != nil {
		t.Fatalf("%v\n%s", err, s.errors())
	}
	trace, _ = readOptional(t, traceFile)
	return filepath.Join(folder, "main.cajail"), recording, s.errors(), trace
}

func TestReplaysAServer(t *testing.T) {
	program, recording, output, trace := recordServer(t)
	text, _ := readOptional(t, recording)
	for _, wanted := range []string{
		`{"call":"http.serve"`, `{"call":"http.send"`, `{"call":"http.admit"`, `"event":"request"`,
		`"event":"answer"`, `"event":"decision"`, `"event":"response"`, `"event":"stopped"`, `"event":"wait"`,
		`"status":429`, `"status":500`,
	} {
		if !strings.Contains(text, wanted) {
			t.Errorf("the recording has no %s", wanted)
		}
	}
	if strings.Contains(text, "secret key") {
		t.Error("the recording has the client's headers")
	}
	if details, err := os.Stat(recording); err != nil || details.Mode().Perm() != 0600 {
		t.Errorf("others can read the recording: %v (%v)", details.Mode(), err)
	}

	runtime := runtimetest.Build(t)
	folder := t.TempDir()
	// A trace shows each step, but takes far longer than the replay itself.
	const replays, traced, workers = 1000, 3, 6
	numbers := make(chan int)
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			for number := range numbers {
				if err := replay(t, runtime, program, recording, folder, output, trace, number < traced); err != nil {
					t.Errorf("replay %d is different: %v", number, err)
				}
			}
		})
	}
	for number := range replays {
		if t.Failed() {
			break
		}
		numbers <- number
	}
	close(numbers)
	group.Wait()
	if files, err := os.ReadDir(folder); err != nil || len(files) > 0 {
		t.Errorf("a replay wrote %v (%v)", files, err)
	}
}

// replay runs a recording, and says what is different.
func replay(t *testing.T, runtime, program, recording, folder, output, trace string, isTraced bool) error {
	options := []string{"--replay=" + recording}
	traceFile := filepath.Join(t.TempDir(), "trace")
	if isTraced {
		options = append(options, "--trace=json", "--trace-limit=1000000", "--trace-file="+traceFile)
	}
	limit, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(limit, runtime, append(options, program)...)
	command.Dir = folder
	var written bytes.Buffer
	command.Stderr = &written
	if err := command.Run(); err != nil || written.String() != output {
		return fmt.Errorf("%w\n--- got\n%s--- want\n%s", err, &written, output)
	}
	if !isTraced {
		return nil
	}
	got, err := os.ReadFile(traceFile)
	if err == nil && string(got) != trace {
		err = errors.New("it has another trace")
	}
	return err
}

// TestReplaysAChangedServer changes what a server says, but not what it asks
// for. The replay must still get through, and show each other response.
func TestReplaysAChangedServer(t *testing.T) {
	program, recording, _, _ := recordServer(t)
	source, _ := readOptional(t, strings.TrimSuffix(program, "il"))
	source = strings.Replace(source, "return count(n - 1, total + n)", "let next = total + n\n\treturn count(n - 1, next)", 1)
	source = strings.Replace(source, `http.ok("in")`, `http.ok("inside")`, 1)
	source = strings.Replace(source, "let router =", "log.info(\"new\", 1)\nlet router =", 1)
	program = compile(t, t.TempDir(), source)
	limit, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(limit, runtimetest.Build(t), "--replay="+recording, program)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	_ = command.Run()
	if code := command.ProcessState.ExitCode(); code != 3 {
		t.Errorf("got exit code %d", code)
	}
	report := stderr.String()
	if strings.Count(report, "replay: another response") != 2 || strings.Count(report, "] inside\n") != 2 ||
		strings.Count(report, "replay: ") != 3 || !strings.Contains(report, "now:      log.info(new, 1) at main.caja:8\n") {
		t.Errorf("wrong report:\n%s", report)
	}
}

const report = `import "log"
import "doc"
import "math"
import "time"
let start = time.now()
log.info("rand", math.rand())
doc.write("report.txt", "one")
log.info("took", time.since(start))
`

// TestReplaysAChangedProgram replays a recording of the program above after
// one change to it, and compares what goes to standard error.
func TestReplaysAChangedProgram(t *testing.T) {
	runtime := runtimetest.Build(t)
	run := func(t *testing.T, options ...string) (string, int) {
		t.Helper()
		command := exec.Command(runtime, options...)
		command.Dir = t.TempDir()
		var stderr bytes.Buffer
		command.Stderr = &stderr
		_ = command.Run()
		return stderr.String(), command.ProcessState.ExitCode()
	}
	recording := filepath.Join(t.TempDir(), "recording")
	if stderr, code := run(t, "--record="+recording, compile(t, t.TempDir(), report)); code != 0 {
		t.Fatal(stderr)
	}
	full, _ := readOptional(t, recording)
	for _, test := range []struct {
		name, old, new string
		code           int
		// want has each part that must be there. Nothing means no output.
		want []string
	}{
		{"no difference", "let start =", "# A comment.\nlet start =", 0, nil},
		{"another question", "math.rand()", "time.now()", 3, []string{
			"error: the program asks for something else than in the recording\n" +
				"  recorded: math.rand() at main.caja:6\n  now:      time.now() at main.caja:6\n    at main (main.caja:6)\n",
		}},
		{"one more question", "\"took\", time.since(start))", "\"took\", time.since(start))\nlog.info(\"again\", time.since(start))", 3, []string{
			"error: the recording has nothing more when the program asks for time.since(",
		}},
		{"one question less", "math.rand()", "1", 3, []string{
			"error: the program asks for something else than in the recording\n  recorded: math.rand() at main.caja:6\n  now:      time.since(",
		}},
		{"no last question", "time.since(start)", "1", 3, []string{
			"now:      log.info(took, 1) at main.caja:8\n",
			"replay: the program ends, but in the recording it asks for time.since(",
		}},
		{"another file", `"one"`, `"two"`, 3, []string{
			"replay: the first difference of doc\n  recorded: doc.write(report.txt, one) at main.caja:7\n  now:      doc.write(report.txt, two) at main.caja:7\n",
		}},
		{"no file", `doc.write("report.txt", "one")`, "", 3, []string{
			"replay: the first difference of doc\n  recorded: doc.write(report.txt, one) at main.caja:7\n  now:      nothing more\n",
		}},
		{"a failure", `doc.write("report.txt", "one")`, "let list: [Number] = [1]\nlog.info(\"none\", list[1])", 3, []string{
			"error: index out of range: 1 of 1 item\n", "replay: the program ends in another way\n  recorded: no error\n  now:      error: index out of range: 1 of 1 item\n",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := strings.Replace(report, test.old, test.new, 1)
			stderr, code := run(t, "--replay="+recording, compile(t, t.TempDir(), source))
			if code != test.code || (len(test.want) == 0 && stderr != "") {
				t.Errorf("got exit code %d and\n%s", code, stderr)
			}
			for _, want := range test.want {
				if !strings.Contains(stderr, want) {
					t.Errorf("got\n%s--- want\n%s", stderr, want)
				}
			}
		})
	}

	// A program that was killed leaves a part of a line at the end.
	lines := strings.SplitAfter(full, "\n")
	for name, test := range map[string]struct{ content, want string }{
		"killed":        {strings.Join(lines[:3], "") + lines[3][:10], "error: the recording has nothing more when the program asks for time.since("},
		"no recording":  {"hello\n", "is not a recording\n"},
		"empty":         {"", "is not a recording\n"},
		"newer":         {strings.Replace(full, `"caja_recording":1`, `"caja_recording":2`, 1), "is from another version of Caja\n"},
		"damaged":       {strings.Replace(full, `"arguments":[]`, `"arguments":1`, 1), "line 2 of '"},
		"another value": {strings.Replace(full, `"result":"0.`, `"result":"x0.`, 1), "'result' has another form\n"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "recording")
			if err := os.WriteFile(path, []byte(test.content), 0600); err != nil {
				t.Fatal(err)
			}
			stderr, code := run(t, "--replay="+path, compile(t, t.TempDir(), report))
			wantCode := 2
			if name == "killed" {
				wantCode = 3
			}
			if code != wantCode || !strings.Contains(stderr, test.want) {
				t.Errorf("got exit code %d and\n%s--- want\n%s", code, stderr, test.want)
			}
		})
	}
}

// TestReplaysAFailure checks that a call which failed fails again, although
// nothing is wrong now.
func TestReplaysAFailure(t *testing.T) {
	folder := t.TempDir()
	program := compile(t, folder, "import \"doc\"\nimport \"log\"\nlog.info(\"a\", 1)\ndoc.write(\"taken/a.txt\", \"one\")\n")
	// A file where a folder should be.
	if err := os.WriteFile(filepath.Join(folder, "taken"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(option, folder string) string {
		command := exec.Command(runtimetest.Build(t), option, program)
		command.Dir = folder
		output, err := command.CombinedOutput()
		return fmt.Sprintf("%v\n%s", err, output)
	}
	recording := filepath.Join(folder, "recording")
	recorded := run("--record="+recording, folder)
	if !strings.HasPrefix(recorded, "exit status 1\n[INFO] a 1\nerror: cannot write 'taken/a.txt'") {
		t.Errorf("got %s", recorded)
	}
	if replayed := run("--replay="+recording, t.TempDir()); replayed != recorded {
		t.Errorf("--- got\n%s--- want\n%s", replayed, recorded)
	}
}
