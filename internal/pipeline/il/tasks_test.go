package il_test

import (
	"strings"
	"testing"
)

func TestTasksGetTheValuesTheyRead(t *testing.T) {
	got, err := generate(t, `
let plus = fn(a: Number, b: Number) -> Number { return a + b }
let x = 1
let sum = async x.plus(x)
x = 2
let total = unwrap sum
await sum
`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  spawn %sum, @pricing.async(%x)\n",
		"  result %total, %sum\n",
		"  wait %sum\n",
		".func @pricing.async(%x: Number) -> Number\n",
		"  call %1, @pricing.plus(%x, %x)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "gload") {
		t.Errorf("the task reads a variable that may have changed:\n%s", got)
	}
}

func TestStreamStages(t *testing.T) {
	got, err := generate(t, `
let double = fn(a: Number) -> Number { return a * 2 }
let square = memo fn(a: Number) -> Number { return a * a }
let plus = fn(a: Number, b: Number) -> Number { return a + b }
let item = 1
let xs = [1, 2]
let ys = xs |>> double |>> square |>> plus(item) |>> (double & plus(item)) |>> plus
`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		// Only a function that takes the element as it is needs no other.
		"  closure %3, @pricing.double []\n",
		"  closure %4, @pricing.stage []\n",
		"  closure %5, @pricing.stage.2 [%item]\n",
		"  closure %6, @pricing.stage.3 [%item]\n",
		"  stream %7, %xs, [%3, %4, %5, %6]\n",
		"  result %ys, %7\n",
		"  call %1, @pricing.square(%item)\n",
		".func @pricing.stage.3 [%item: Number] (%item.2: Number) -> Number\n",
		"  spawn %1, @pricing.stage.3.branch(%item.2)\n",
		"  spawn %2, @pricing.stage.3.branch.2(%item, %item.2)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}
