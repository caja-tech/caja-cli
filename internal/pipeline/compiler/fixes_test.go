package compiler_test

import (
	"strings"
	"testing"
)

// The tests in this file reproduce the bugs described in fixes/.

func expectOutput(t *testing.T, source, want string) {
	t.Helper()
	got := runCajaSource(t, source)
	if strings.TrimSpace(got) != strings.TrimSpace(want) {
		t.Errorf("got:\n%s\nwant:\n%s\nsource:\n%s", got, want, source)
	}
}

// BUG-1. The order used to change from build to build, so one run proves
// little: each literal here has six parts, which leaves a 1 in 518,400 chance
// of passing by accident.
func TestLiteralsAreEvaluatedInSourceOrder(t *testing.T) {
	expectOutput(t, `import "log"
type Point struct {
	a Number
	b Number
	c Number
	d Number
	e Number
	f Number
}
let show = fn(n: Number) -> Number {
	log.info("step", n)
	return n
}
let point = Point { f: show(1), b: show(2), e: show(3),
	a: show(4), d: show(5), c: show(6) }
let names = {show(17): show(18), show(13): show(14),
	show(15): show(16)}
log.info("done", point.a + names[13])
`, `[INFO] step 1
[INFO] step 2
[INFO] step 3
[INFO] step 4
[INFO] step 5
[INFO] step 6
[INFO] step 17
[INFO] step 18
[INFO] step 13
[INFO] step 14
[INFO] step 15
[INFO] step 16
[INFO] done 18
`)
}

// BUG-2.
func TestMoveLeavesOtherOwnersAlone(t *testing.T) {
	expectOutput(t, `import "log"
import "array"
type Box struct {
	items [Number]
}
let box = Box { items: [1, 2] }
log.info("pushed", array.push(move box.items, 3))
log.info("box", box.items)
log.info("popped", array.pop(move box.items))
log.info("box", box.items)
let lists = [[1], [2]]
let first = move lists[0]
first[0] = 9
log.info("first", first)
log.info("lists", lists)
let a = [1, 2]
let b = a
log.info("pushed", array.push(move b, 3))
log.info("a", a)
let c = a
log.info("popped", array.pop(move c))
log.info("a", a)
`, `[INFO] pushed [1, 2, 3]
[INFO] box [1, 2]
[INFO] popped [1]
[INFO] box [1, 2]
[INFO] first [9]
[INFO] lists [[1], [2]]
[INFO] pushed [1, 2, 3]
[INFO] a [1, 2]
[INFO] popped [1]
[INFO] a [1, 2]
`)
}

// BUG-3.
func TestSafeWritesToNilDoNothing(t *testing.T) {
	expectOutput(t, `import "log"
type Node struct {
	value Number
	next Node?
	tags [String]
}
let show = fn(n: Number) -> Number {
	log.info("evaluated", n)
	return n
}
let none: Node? = nil
none?.value = show(1)
none?.next?.value = show(2)
none?.next?.next?.value = show(3)
none?.tags[0] = "x"
log.info("none", none == nil)

let node: Node? = Node { value: 1, next: Node { value: 2, next: nil, tags: ["a"] }, tags: ["b"] }
let before = node
node?.value = show(10)
node?.next?.value = show(20)
node?.next?.next?.value = show(30)
node?.next?.tags[0] = "c"
log.info("value", node?.value)
log.info("next", node?.next?.value)
log.info("tags", node?.next?.tags)
log.info("before", before?.value)
log.info("before", before?.next?.value)
log.info("before", before?.next?.tags)
`, `[INFO] none true
[INFO] evaluated 10
[INFO] evaluated 20
[INFO] value 10
[INFO] next 20
[INFO] tags [c]
[INFO] before 1
[INFO] before 2
[INFO] before [a]
`)
}
