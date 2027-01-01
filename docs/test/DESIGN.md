# @caja/test: checks for Caja programs

**Status:** implemented, in [test](../../test/README.md).

## The goal

Say what a program should do, next to the program, and hear exactly what is different if it doesn't. The same for people and agents: an agent that changes a rule needs to know at once what it broke.

`@caja/domain` answers questions about the rules. `@caja/test` checks that the rules are the ones we meant.

## An example

`cart.test.caja`, next to `cart.caja`:

```
import { test, suite, expect, always, report } from "@caja/test"
import * from "./cart"

const mug = Item { name: "Mug", price: 12.5, quantity: 2 }

const prices = suite("Prices") {
	test("the total counts every piece") {
		expect(totalOf(mug), toBe: 25)
	}
	test("a discount is taken off the price") {
		expect(withDiscount(100, 10), toBe: 90)
		expect(withDiscount(100, 0), toBe: 99)
	}
	test("a total stays below 100") {
		always(makeItem, item => totalOf(item) < 100)
	}
}

report([prices])
```

```
ok      Prices: the total counts every piece
failed  Prices: a discount is taken off the price
          expected 99, got 100
failed  Prices: a total stays below 100
          sample 20 breaks it: Item { name: Item 20, price: 20, quantity: 6 }
1 passed, 2 failed
```

`report` writes these as `log` lines, so each starts with `[INFO]` or `[ERROR]`. `caja test` shows them below the name of the file.

## The functions

| Function | What it checks |
|---|---|
| `expect(actual, toBe: value)` | Both are equal. Structs, lists and maps are compared by their content |
| `expectNot(actual, toBe: value)` | They are different |
| `expectTrue(condition, because: "...")` | Something else, with a text that says what is wrong |
| `always(make, holds, samples: 100)` | `holds` is true for every sample. `make` gets the numbers from 0, like a generator of a domain |

- **Another type is a compile error.** `expect(1, toBe: "1")` doesn't compile.
- **A check is a value, not an action.** It says what is wrong, or nothing. So a function that returns a `Check` is a check of your own.
- **All checks of a test count,** also after one that failed.
- **Samples are the same every time.** A failure can be repeated, and the number of the sample is enough to find it.
- **Generators and rules of a domain fit as they are:** `always(makeInvoice, isPayable)`.

## Running the tests

`caja test` runs every `*.test.caja` in the folder and below it, several at the same time. It ends with exit code 1 if one of them fails. `caja test cart.test.caja` runs one file.

The command only runs programs and looks at their exit codes. It doesn't know the library, as the compiler doesn't know `exposeMCP`. A file also works alone, with `caja run -f cart.test.caja`.

## What Caja needs for it

**1. A way to end with a failure.** The small version ends with exit code 0 even if tests failed, because a program couldn't choose that. The built-in `program.fail("2 tests failed")` prints the text as an error and ends with exit code 1. Programs of other kinds can use it too.

**2. The command `caja test`.**

## What it can't do at first

- **An error stops the whole file.** The blocks of `suite` and `test` are lists, so Caja computes all checks before `report` runs. If one divides by zero, the program ends with that error and its line, and no test is reported. Other files still run.
- **It can't check that something fails** with an error, for the same reason. Rules that return `false` or `nil` can be checked.
- **No line numbers** for a failed check. The name of the test has to be enough.

The first would be better if each test were a function that runs later: the report could go as far as the error, and name the test. Caja has such blocks, as in `test("a") => { return [expect(1, toBe: 1)] }`, but every test would need the `return` and the list. To go on after an error, or to check for one, a program would also need a way to catch it.

## Decided

1. **`program.fail`** is a built-in. Without one, `caja test` would have to read the output.
2. **An error may stop a file** in the first version, because it names the line.
3. **The names** are `expect(..., toBe: ...)` and `always`.
