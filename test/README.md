# @caja/test

Checks for [Caja](https://www.cajalang.com) programs: say what a function should give, and hear exactly what is different if it doesn't. It's written in ordinary Caja.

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
$ caja test
failed  cart.test.caja
    [INFO] ok Prices: the total counts every piece
    [ERROR] failed Prices: a discount is taken off the price
        expected 99, got 100
    [ERROR] failed Prices: a total stays below 100
        sample 20 breaks it: Item { name: Item 20, price: 20, quantity: 6 }
    error: 2 of 3 tests failed

1 of 1 file failed
```

This package isn't on npm yet, so link this folder into `node_modules/@caja/test` by hand.

## Checks

| Function | What it checks |
|---|---|
| `expect(actual, toBe: value)` | Both are equal. Structs, lists and maps are if what is in them is |
| `expectNot(actual, toBe: value)` | They are different |
| `expectTrue(condition, because: "...")` | Anything else. The text says what is wrong |
| `always(make, holds, samples: 100)` | `holds` is true for every sample. `make` gets the numbers from 0 |

- **Another type is a compile error,** as in `expect(1, toBe: "1")`.
- **All checks of a test count,** also after one that failed.
- **Samples are the same every time,** so a failure can be repeated.
- **Generators and rules of a [domain](../domain/README.md) fit as they are,** if the rule takes one value: `always(makeInvoice, isPayable)`.
- **A check is a value.** A function that returns a `Check` is a check of your own:

```
const expectPrice = fn(item: Item, price: Number) -> Check {
	return expectTrue(item.price == price, because: "${item.name} costs ${item.price}, not ${price}")
}
```

## Running them

`caja test` runs every `*.test.caja` in the folder and below it. `caja run -f cart.test.caja` runs one alone. Each file ends with `report([...])`, which prints the results and makes the program fail if a test did. A file without `report` passes, so don't forget it.

- **`caja release`** builds an executable only if the tests of the program pass.
- **A test without checks fails,** and so does a report without tests.
- **An error stops the whole file,** as in a division by zero. It says the line, but no test in the file is reported. Other files still run.
