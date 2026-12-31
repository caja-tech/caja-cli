package conformance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCollections runs the tests of @caja/collections, which are programs next
// to it.
func TestCollections(t *testing.T) {
	programs, err := filepath.Glob(filepath.Join("..", "collections", "tests", "*.caja"))
	if err != nil || len(programs) == 0 {
		t.Fatalf("no programs: %v", err)
	}
	for _, path := range programs {
		t.Run(filepath.Base(path), func(t *testing.T) {
			t.Parallel()
			want, err := os.ReadFile(strings.TrimSuffix(path, ".caja") + ".stdout")
			if err != nil {
				t.Fatal(err)
			}
			got, stderr, err := run(t, path)
			if err != nil || stderr != "" || got != string(want) {
				t.Errorf("%v %s\n--- got\n%s--- want\n%s", err, stderr, got, want)
			}
		})
	}
}

// TestLargeCollections has so many values that a function which copies all of
// them in each step would take minutes.
func TestLargeCollections(t *testing.T) {
	t.Parallel()
	library, err := os.ReadFile(filepath.Join("..", "collections", "index.caja"))
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "collections.caja"), library, 0644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	stdout, stderr, err := runSource(t, folder, `import "array"
import "log"
import * from "./collections"
const upTo = fn(n: Number, made: [Number]) -> [Number] {
	if (n == 0) { return made }
	return upTo(n - 1, array.push(made, n * 7919 % 100003))
}
const smaller = fn(a: Number, b: Number) -> Boolean { return a < b }
const tens = fn(n: Number) -> Number { return n % 10 }
const itself = fn(n: Number) -> Number { return n }
const without = fn(set: Set<Number>, numbers: [Number]) -> Set<Number> {
	if (array.len(numbers) == 0) { return set }
	return without(remove(set, numbers[0]), array.tail(numbers))
}
const withoutKeys = fn(from: Dictionary<Number, Number>, numbers: [Number]) -> Dictionary<Number, Number> {
	if (array.len(numbers) == 0) { return from }
	return withoutKeys(removeKey(from, numbers[0]), array.tail(numbers))
}
const served = fn(queue: PriorityQueue<Number>, count: Number) -> Number {
	if (first(queue) == nil) { return count }
	return served(removeFirst(queue), count + 1)
}
# Two come in for each that goes.
const passed = fn(queue: Queue<Number>, stack: Stack<Number>, n: Number) -> Number {
	if (n == 0) { return array.len(queue.items) + array.len(stack.items) }
	return passed(dequeue(enqueue(enqueue(queue, n), n)), pop(push(push(stack, n), n)), n - 1)
}
const numbers = upTo(100000, [])
const set = setOf(numbers)
log.info("a", allDifferent(numbers) and array.len(distinct(numbers)) == set.size)
log.info("b", without(set, numbers).size + withoutKeys(indexBy(numbers, itself), numbers).size)
log.info("c", groupBy(numbers, tens).size)
log.info("d", served(priorityQueueOf(numbers, smaller), 0))
log.info("e", passed(queueOf([0]), stackOf([0]), 100000))
log.info("f", sortedBy(numbers, smaller)[0])
`)
	if want := "[INFO] a true\n[INFO] b 0\n[INFO] c 10\n[INFO] d 100000\n[INFO] e 200002\n[INFO] f 1\n"; err != nil || stdout != want {
		t.Errorf("%v %s\n%s", err, stderr, stdout)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("it took %v", took)
	}
}
