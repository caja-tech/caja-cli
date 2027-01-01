package conformance

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
)

// TestTestLibrary runs the tests of @caja/test, which it checks itself with.
func TestTestLibrary(t *testing.T) {
	t.Parallel()
	stdout, stderr, err := run(t, filepath.Join("..", "test", "tests", "checks.test.caja"))
	if err != nil || stderr != "" {
		t.Fatalf("%v\n%s%s", err, stdout, stderr)
	}
}

// runToEnd runs a program that may fail, and returns all it prints and its
// exit code.
func runToEnd(t *testing.T, folder, source string, options ilruntime.Options) (string, int) {
	t.Helper()
	path := compile(t, folder, source)
	var output bytes.Buffer
	options.Dir, options.Stdout, options.Stderr = folder, &output, &output
	err := ilruntime.Run(t.Context(), path, options)
	var exit *ilruntime.ExitError
	if errors.As(err, &exit) {
		return output.String(), exit.Code
	}
	if err != nil {
		t.Fatal(err)
	}
	return output.String(), 0
}

func TestReport(t *testing.T) {
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
	folder := t.TempDir()
	library, err := os.ReadFile(filepath.Join("..", "test", "index.caja"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "checks.caja"), library, 0644); err != nil {
		t.Fatal(err)
	}
	const start = "import { test, suite, expect, report } from \"./checks\"\n"
	for _, test := range []struct {
		source, want string
		code         int
	}{
		{`report([suite("A") { test("one") { expect(1, toBe: 1) } }, suite("B") { test("two") { expect(2, toBe: 2) } }])`,
			"[INFO] ok A: one\n[INFO] ok B: two\n[INFO] passed 2\n", 0},
		{"report([suite(\"A\") {\n\ttest(\"one\") {\n\t\texpect(1, toBe: 2)\n\t\texpect(1, toBe: 1)\n\t\texpect(\"a\", toBe: \"b\")\n\t}\n\ttest(\"two\") { expect(1, toBe: 1) }\n\ttest(\"three\") { }\n}])",
			"[ERROR] failed A: one\n    expected 2, got 1\n    expected b, got a\n[INFO] ok A: two\n[ERROR] failed A: three\n    it checks nothing\nerror: 2 of 3 tests failed\n", 1},
		{"report([])", "error: there are no tests\n", 1},
		{`report([suite("A") { }])`, "error: there are no tests\n", 1},
	} {
		if got, code := runToEnd(t, folder, start+test.source, ilruntime.Options{}); got != test.want || code != test.code {
			t.Errorf("%s\ngives code %d and\n%s\nnot %d and\n%s", test.source, code, got, test.code, test.want)
		}
	}
}

// TestProgramFail ends a program from different places.
func TestProgramFail(t *testing.T) {
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
	const start = `import "log"
import "program"
const check = fn(n: Number) -> Number {
	if (n == 2) { program.fail("two isn't allowed") }
	return n
}
log.info("start", check(1))
`
	const want = "[INFO] start 1\nerror: two isn't allowed\n"
	for name, source := range map[string]string{
		"a function": "log.info(\"end\", check(2))\n",
		"a stream":   "log.info(\"end\", [1, 2, 3] |>> check)\n",
		"a task":     "let task = async check(2)\nawait task\nlog.info(\"end\", 1)\n",
	} {
		if got, code := runToEnd(t, t.TempDir(), start+source, ilruntime.Options{}); got != want || code != 1 {
			t.Errorf("%s: code %d\n%s", name, code, got)
		}
	}
	folder := t.TempDir()
	for _, options := range []ilruntime.Options{{Record: "recording"}, {Replay: "recording"}} {
		if got, code := runToEnd(t, folder, start+"check(2)\n", options); got != want || code != 1 {
			t.Errorf("%+v: code %d\n%s", options, code, got)
		}
	}
}

// TestProgramFailInARequest ends a server, whichever thread the request is on.
func TestProgramFailInARequest(t *testing.T) {
	const source = `import "http"
import "program"
const router = http.newRouter()
router.get("/end", fn(req: http.Request) -> http.Response {
	program.fail("it can't go on")
	return http.ok("never")
})
http.listen(router, 1)
`
	for _, threads := range []string{"1", "4"} {
		t.Run(threads, func(t *testing.T) {
			s := start(t, t.TempDir(), source, "CAJA_THREADS="+threads)
			client := &http.Client{Timeout: 5 * time.Second}
			if response, err := client.Get("http://" + s.address + "/end"); err == nil {
				response.Body.Close()
				t.Errorf("there is an answer: %s", response.Status)
			}
			ended := make(chan error, 1)
			go func() { ended <- s.command.Wait() }()
			select {
			case err := <-ended:
				if code := s.command.ProcessState.ExitCode(); code != 1 {
					t.Errorf("code %d: %v", code, err)
				}
			case <-time.After(5 * time.Second):
				_ = s.command.Process.Kill()
				<-ended
				t.Error("the server goes on")
			}
			if got := s.errors(); got != "error: it can't go on\n" {
				t.Errorf("it says\n%s", got)
			}
		})
	}
}
