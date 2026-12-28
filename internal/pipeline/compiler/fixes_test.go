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
