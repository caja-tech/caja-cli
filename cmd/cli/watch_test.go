//go:build unix

package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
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

// watched is caja with --watch, in a process group of its own.
type watched struct {
	t       *testing.T
	folder  string
	command *exec.Cmd
	output  string
	// read is how much of the output expect has gone through.
	read int
}

func startWatching(t *testing.T, sources map[string]string, args ...string) *watched {
	t.Helper()
	return watchQuestion(t, sources, nil, args...)
}

// watchQuestion is startWatching with something after the options.
func watchQuestion(t *testing.T, sources map[string]string, question []string, args ...string) *watched {
	t.Helper()
	w := &watched{t: t, folder: t.TempDir(), output: filepath.Join(t.TempDir(), "output")}
	caja := filepath.Join(t.TempDir(), "caja")
	if output, err := exec.Command("go", "build", "-o", caja, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	for name, source := range sources {
		w.write(name, source)
	}
	output, err := os.Create(w.output)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	w.command = exec.Command(caja, append(append(args, "--watch", "--file", "main.caja"), question...)...)
	w.command.Dir, w.command.Stdout, w.command.Stderr = w.folder, output, output
	w.command.Env = append(os.Environ(), ilruntime.PathVariable+"="+runtimetest.Build(t))
	w.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := w.command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if w.command.ProcessState == nil {
			_ = syscall.Kill(-w.command.Process.Pid, syscall.SIGKILL)
			_ = w.command.Wait()
		}
	})
	return w
}

// write replaces a file like most editors do: with a new one that is renamed.
func (w *watched) write(name, source string) {
	w.t.Helper()
	path := filepath.Join(w.folder, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(path+".new", []byte(source), 0644); err != nil {
		w.t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		w.t.Fatal(err)
	}
}

// expect waits until each text appears, in this order.
func (w *watched) expect(texts ...string) {
	w.t.Helper()
	for _, text := range texts {
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			output, err := os.ReadFile(w.output)
			if err != nil {
				w.t.Fatal(err)
			}
			if i := strings.Index(string(output[w.read:]), text); i >= 0 {
				w.read += i + len(text)
				break
			}
			if time.Now().After(deadline) {
				w.t.Fatalf("%q didn't appear after\n%s\nbut\n%s", text, output[:w.read], output[w.read:])
			}
		}
	}
}

// stop sends a signal only to caja, and checks that nothing keeps running.
func (w *watched) stop(signal syscall.Signal) {
	w.t.Helper()
	if err := w.command.Process.Signal(signal); err != nil {
		w.t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := w.command.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 128+int(signal) {
		w.t.Errorf("it ended with %v", err)
	}
	if err := syscall.Kill(-w.command.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
		w.t.Errorf("a process is left behind: %v", err)
	}
	output, _ := os.ReadFile(w.output)
	if rest := string(output[w.read:]); strings.Contains(rest, "[watch]") {
		w.t.Errorf("unexpected at the end: %s", rest)
	}
}

func TestRunWatch(t *testing.T) {
	t.Parallel()
	const main = "import \"log\"\nimport \"./rates\"\nlog.info(\"rate\", rates.rate)\n"
	const ended = "[watch] the program ended. Waiting for a change\n"
	w := startWatching(t, map[string]string{"main.caja": main, "rates.caja": "const rate = 1\n"}, "run")
	w.expect("[INFO] rate 1\n", ended)
	w.write("main.caja", main+"log.info(\"more\", 5)\n")
	w.expect("[watch] main.caja changed\n", "[INFO] rate 1\n[INFO] more 5\n", ended)
	w.write("rates.caja", "const rate = 2\n")
	w.expect("[watch] rates.caja changed\n", "[INFO] rate 2\n", ended)
	// The new import comes first, and its file later.
	w.write("rates.caja", "import \"./base\"\nconst rate = base.base * 3\n")
	w.expect("[watch] rates.caja changed\n", "module './base' not found", "Waiting for a change\n")
	w.write("base.caja", "const base = 5\n")
	w.expect("[watch] base.caja changed\n", "[INFO] rate 15\n", ended)
	w.write("base.caja", "const base = \"a\"\n")
	w.expect("[watch] base.caja changed\n", "type error", "[watch] errors found while performing semantical analysis on input. Waiting for a change\n")
	w.write("base.caja", "const base = 6\n")
	w.expect("[watch] base.caja changed\n", "[INFO] rate 18\n", ended)
	w.write("base.caja", "const base = 1 / 0\n")
	w.expect("division by zero", "[watch] the program failed: exit status 1. Waiting for a change\n")
	w.stop(syscall.SIGINT)
}

// TestWatchStopsProgram checks a program that would never end.
func TestWatchStopsProgram(t *testing.T) {
	t.Parallel()
	const source = "import \"log\"\nimport \"time\"\nlog.info(\"start\", %d)\ntime.sleep(time.minutes(60))\n"
	w := startWatching(t, map[string]string{"main.caja": fmt.Sprintf(source, 1)}, "run")
	w.expect("[INFO] start 1\n")
	w.write("main.caja", "const = \n")
	w.expect("[watch] errors found while parsing input. The program from before the change is still running\n")
	w.write("main.caja", fmt.Sprintf(source, 2))
	w.expect("[watch] main.caja changed\n[INFO] start 2\n")
	w.stop(syscall.SIGTERM)
}

func TestListenWatch(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	const main = "import \"http\"\nimport \"./page\"\nconst router = http.newRouter()\nrouter.get(\"/\", page.show)\nhttp.listen(router, 80)\n"
	const page = "import \"http\"\nimport \"time\"\nconst show = fn(request: http.Request) -> http.Response {\n\ttime.sleep(time.milliseconds(%d))\n\treturn http.ok(\"%s\")\n}\n"
	w := startWatching(t, map[string]string{"main.caja": main, "page.caja": fmt.Sprintf(page, 1000, "one")}, "listen", "--port", fmt.Sprint(port))
	get := func() (string, error) {
		response, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
		if err != nil {
			return "", err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		return string(body), err
	}
	expect := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			got, err := get()
			if got == want {
				return
			}
			if time.Now().After(deadline) {
				output, _ := os.ReadFile(w.output)
				t.Fatalf("got %q, %v, want %q\n%s", got, err, want, output)
			}
		}
	}
	expect("one")

	// A request that is running gets its answer.
	answer := make(chan string)
	go func() {
		body, err := get()
		answer <- fmt.Sprint(body, err)
	}()
	time.Sleep(200 * time.Millisecond)
	w.write("page.caja", fmt.Sprintf(page, 0, "two"))
	if got := <-answer; got != "one<nil>" {
		t.Errorf("the running request got %s", got)
	}
	w.expect("[watch] page.caja changed\n")
	expect("two")

	w.write("page.caja", "const show = 5\n")
	w.expect("[watch] page.caja changed\n", "The program from before the change is still running\n")
	if got, err := get(); got != "two" {
		t.Errorf("the last working server answers %q, %v", got, err)
	}
	w.write("page.caja", fmt.Sprintf(page, 0, "three"))
	w.expect("[watch] page.caja changed\n")
	expect("three")
	w.stop(syscall.SIGINT)
	if _, err := get(); err == nil {
		t.Error("it still answers")
	}
}

func TestWatchFlags(t *testing.T) {
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"--record", "a"}, "none of the others can be"},
		{[]string{"--replay", "a"}, "none of the others can be"},
		{nil, "failed to read file 'missing.caja'"},
	} {
		run, _ := NewRunCmd()
		listen, _ := NewListenCmd()
		for _, cmd := range []interface {
			SetArgs([]string)
			SetOut(io.Writer)
			SetErr(io.Writer)
			Execute() error
		}{run, listen} {
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(append(test.args, "--watch", "--file", "missing.caja"))
			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("%v: got %v", test.args, err)
			}
		}
	}
}

func TestAskWatch(t *testing.T) {
	t.Parallel()
	library, err := os.ReadFile(filepath.Join("..", "..", "domain", "index.caja"))
	if err != nil {
		t.Fatal(err)
	}
	const source = `import { domain, concepts, concept, rules, rule } from "@caja/domain"
type Trip struct { days Number }
const isShort = fn(trip: Trip) -> Boolean { return trip.days < %d }
const travel = domain("Travel") {
	concepts { concept(::Trip) }
	rules { rule(::isShort) }
}
`
	w := watchQuestion(t, map[string]string{
		"main.caja":                            fmt.Sprintf(source, 5),
		"node_modules/@caja/domain/index.caja": string(library),
	}, []string{"verify", "Trip", `{"days": 7}`}, "ask")
	w.expect("Not valid. It breaks 1 rule:\n  isShort\n", "[watch] exit code 4. Waiting for a change\n")
	w.write("main.caja", fmt.Sprintf(source, 10))
	w.expect("[watch] main.caja changed\n", "Valid. It follows 1 rule.\n", "[watch] the program ended. Waiting for a change\n")
	w.write("main.caja", "const a = 1\n")
	w.expect("[watch] main.caja has no domains to ask about.")
	w.stop(syscall.SIGINT)
}

// TestAskMistakes checks what caja itself refuses.
func TestAskMistakes(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "plain.caja")
	if err := os.WriteFile(path, []byte("const a = 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		arguments []string
		want      string
	}{
		{[]string{"-f", path}, "requires at least 1 arg(s), only received 0"},
		{[]string{"-f", path, "describe", "--json"}, path + " has no domains to ask about. A domain is a constant with the result of domain(...), from @caja/domain"},
		{[]string{"-w", "-f", path, "verify", "A", "-"}, "standard input can only be read once. Suggestion: use --file for the data with --watch"},
	} {
		ask, err := NewAskCmd()
		if err != nil {
			t.Fatal(err)
		}
		ask.SetArgs(test.arguments)
		ask.SetOut(io.Discard)
		ask.SetErr(io.Discard)
		if err := ask.Execute(); err == nil || err.Error() != test.want {
			t.Errorf("%q: got %v", test.arguments, err)
		}
	}
}
