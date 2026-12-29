# BUG-24: A script that ends in an `if` doesn't build

- **Fixed in:** `dbe5c1d` (fix(compiler): build a script that ends in an if)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestScriptThatEndsInAnIf`

## The bug

`caja run` prints the value of the last expression of a script. An `if` is an expression in Caja, so it was assigned to a variable to print it, which Go doesn't allow: `syntax error: unexpected if, expected expression`.

## When it happens

```caja
import "log"
let x = 1
if (x > 0) {
	log.info("positive", x)
}
```

## The solution

An `if` at the end of a script runs like any other and prints nothing by itself.
