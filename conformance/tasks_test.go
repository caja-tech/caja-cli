package conformance

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"caja-cli/internal/ilruntime/runtimetest"
)

// tasksProgram has what the tasks of a random program run. Some only compute,
// which other threads can do. The rest show in which order everything runs.
const tasksProgram = `import "log"
import "time"
import "array"
type Out struct {
	id Number
	items [Number]
	name String
}
let sum = fn(n: Number, total: Number) -> Number {
	if (n == 0) { return total }
	return sum(n - 1, total + n % 7)
}
let deep = fn(n: Number) -> Number {
	if (n == 0) { return 0 }
	return 1 + deep(n - 1)
}
let fib = fn(n: Number) -> Number {
	if (n < 2) { return n }
	return fib(n - 1) + fib(n - 2)
}
let known = memo fn(n: Number) -> Number { return sum(n, 1) }
let build = fn(n: Number, items: [Number]) -> [Number] {
	if (n == 0) { return items }
	return build(n - 1, array.push(items, n / 3))
}
let text = fn(n: Number, all: String) -> String {
	if (n == 0) { return all }
	if (n % 500 == 0) { return text(n - 1, all + "é${n}") }
	return text(n - 1, all)
}
let out = fn(id: Number, n: Number) -> Out {
	return Out{id: id, items: build(n % 50, []), name: text(n, "")}
}
let adder = fn(n: Number) -> fn(Number) -> Number {
	let by = sum(n, 0)
	return fn(x: Number) -> Number { return x + by }
}
let keep = fn(f: fn(Number) -> Number, n: Number) -> fn(Number) -> Number {
	let ignored = sum(n, 0)
	return f
}
let same = fn(f: fn(Number) -> Number, g: fn(Number) -> Number, n: Number) -> Boolean {
	let ignored = sum(n, 0)
	return f == g
}
let fails = fn(n: Number) -> Number {
	let none: [Number] = []
	return sum(n, 0) + none[n]
}
let tick = fn(name: String, wait: Number, left: Number) -> Number {
	if (left == 0) { return 0 }
	log.info("tick", "${name} ${left} ${sum(left * 37, 0)}")
	time.sleep(time.milliseconds(wait / 1000))
	return tick(name, wait, left - 1)
}
let twice = fn(n: Number) -> Number {
	let x = async sum(n, 1)
	let y = async fib(17 + n % 5)
	let a = unwrap x
	let b = unwrap y
	return a + b
}
let first = adder(3)
let second = adder(3)
`

// randomTasks makes a program whose output depends on the order of its tasks.
func randomTasks(seed uint64) string {
	random := rand.New(rand.NewPCG(seed, 0))
	var source strings.Builder
	source.WriteString(tasksProgram)
	// Many are near the 10,000 jumps and calls of a turn.
	size := func() int {
		sizes := []int{5, 900, 3333, 4999, 5000, 9998, 9999, 10000, 10001, 20000, 25000, 60000, 1 + random.IntN(90000)}
		return sizes[random.IntN(len(sizes))]
	}
	type task struct {
		id   int
		kind string
	}
	var tasks []task
	kinds := []string{"sum", "sum", "sum", "deep", "fib", "known", "build", "out", "text", "adder", "keep", "same", "tick", "tick", "tick", "twice", "sleep", "fails", "stream"}
	for id := range 3 + random.IntN(10) {
		kind := kinds[random.IntN(len(kinds))]
		if kind == "fails" && random.IntN(10) < 7 {
			kind = "sum"
		}
		call := map[string]string{
			"sum":   fmt.Sprintf("sum(%d, %d)", size(), id),
			"deep":  fmt.Sprintf("deep(%d)", size()),
			"fib":   fmt.Sprintf("fib(%d)", 5+random.IntN(19)),
			"known": "known(20000)",
			"build": fmt.Sprintf("build(%d, [])", size()%8000),
			"out":   fmt.Sprintf("out(%d, %d)", id, size()),
			"text":  fmt.Sprintf(`text(%d, "")`, size()),
			"adder": fmt.Sprintf("adder(%d)", size()),
			"keep":  fmt.Sprintf("keep(first, %d)", size()),
			"same":  fmt.Sprintf("same(first, %s, %d)", []string{"first", "second"}[random.IntN(2)], size()),
			"tick":  fmt.Sprintf(`tick("k%d", %d, %d)`, id, 3+random.IntN(300), 3+random.IntN(23)),
			"twice": fmt.Sprintf("twice(%d)", size()),
			"sleep": fmt.Sprintf("time.sleep(time.milliseconds(%d / 1000))", 1+random.IntN(900)),
			"fails": fmt.Sprintf("fails(%d)", size()),
		}[kind]
		if kind == "stream" {
			fmt.Fprintf(&source, "let r%d = [%d, %d, %d] |>> sum(1) |>> sum(%d)\nlog.info(\"stream\", r%d)\n", id, size(), size(), size(), id, id)
			continue
		}
		fmt.Fprintf(&source, "let t%d = async %s\n", id, call)
		tasks = append(tasks, task{id, kind})
		if random.IntN(4) == 0 {
			fmt.Fprintf(&source, "log.info(\"main\", sum(%d, %d))\n", size(), id)
		}
	}
	random.Shuffle(len(tasks), func(i, j int) { tasks[i], tasks[j] = tasks[j], tasks[i] })
	for _, task := range tasks {
		if random.IntN(8) == 0 {
			continue // Nobody waits for it.
		}
		if task.kind == "sleep" {
			fmt.Fprintf(&source, "await t%d\n", task.id)
			continue
		}
		result := map[string]string{"adder": "r%d(1)", "keep": "r%d == first"}[task.kind]
		if result == "" {
			result = "r%d"
		}
		fmt.Fprintf(&source, "let r%d = unwrap t%d\nlog.info(\"%s\", %s)\n", task.id, task.id, task.kind, fmt.Sprintf(result, task.id))
	}
	return source.String()
}

// runWith returns everything that a program shows with this many threads.
func runWith(t *testing.T, path string, threads int) string {
	t.Helper()
	var output bytes.Buffer
	command := exec.Command(runtimetest.Build(t), path)
	command.Env = append(os.Environ(), fmt.Sprintf("CAJA_THREADS=%d", threads))
	command.Stdout, command.Stderr = &output, &output
	_ = command.Run()
	return fmt.Sprintf("%scode %d", &output, command.ProcessState.ExitCode())
}

// TestTasksOnThreads checks that nobody can tell how many threads there are.
// CAJA_TASK_PROGRAMS sets how many random programs it tries.
func TestTasksOnThreads(t *testing.T) {
	count := 40
	if text := os.Getenv("CAJA_TASK_PROGRAMS"); text != "" {
		var err error
		if count, err = strconv.Atoi(text); err != nil {
			t.Fatal(err)
		}
	}
	for seed := range count {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			folder := t.TempDir()
			path := compile(t, folder, randomTasks(uint64(seed)))
			want := runWith(t, path, 1)
			for _, threads := range []int{2, 8} {
				if got := runWith(t, path, threads); got != want {
					source, _ := os.ReadFile(filepath.Join(folder, "main.caja"))
					t.Errorf("with %d threads:\n%s\nwith one:\n%s\nprogram:\n%s", threads, got, want, source[len(tasksProgram):])
				}
			}
		})
	}
}

func TestTasksAtTheLimits(t *testing.T) {
	const start = `import "log"
let deep = fn(n: Number) -> Number {
	if (n == 0) { return 0 }
	return 1 + deep(n - 1)
}
let forever = fn(n: Number) -> Number {
	if (n < 0) { return n }
	return forever(n + 1)
}
`
	for name, test := range map[string]struct{ source, want string }{
		// All tasks together may have a million calls.
		"calls of one": {"let a = async deep(400000)\nlet b = async deep(500000)\nlet x = unwrap a\nlet y = unwrap b\nlog.info(\"sum\", x + y)\n", "[INFO] sum 900000\ncode 0"},
		"calls of all": {"let a = async deep(600000)\nlet b = async deep(600000)\nlet x = unwrap a\nlet y = unwrap b\nlog.info(\"sum\", x + y)\n", "too many nested calls"},
		// The program doesn't wait for it, and neither may its threads.
		"never ends": {"let a = async forever(0)\nlet b = async deep(50000)\nlet y = unwrap b\nlog.info(\"b\", y)\n", "[INFO] b 50000\ncode 0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := compile(t, t.TempDir(), start+test.source)
			want := runWith(t, path, 1)
			if !strings.Contains(want, test.want) {
				t.Fatalf("got %s, want %s", want, test.want)
			}
			for _, threads := range []int{2, 8} {
				begin := time.Now()
				if got := runWith(t, path, threads); got != want {
					t.Errorf("with %d threads:\n%s\nwith one:\n%s", threads, got, want)
				}
				if passed := time.Since(begin); passed > 20*time.Second {
					t.Errorf("with %d threads, it took %v", threads, passed)
				}
			}
		})
	}
}
