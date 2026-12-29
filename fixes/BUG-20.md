# BUG-20: Errors inside a task or a stream name the wrong line

- **Fixed in:** `24a3b83` (fix(compiler): name the line that failed in a task or a stream)
- **Where:** `internal/pipeline/compiler/transpiler.go`, `internal/pipeline/compiler/builtins.go`
- **Test:** `TestErrorsInTasksNameTheLineThatFailed`

## The bug

An error in a function called by a task, a stage or a join named the line with the `async` or the stream instead of the line that failed. The runtime looks for the innermost call that belongs to a `.caja` file. The function that catches the error was written inside the generated block, which is marked with the line of the `async`, and it's the innermost one.

## When it happens

```caja
import "log"
let pick = fn(i: Number) -> Number {
	let xs = [1, 2]
	return xs[i] // the error is here, on line 4
}
let task = async pick(5) // but it named line 6
let n = unwrap task
log.info("n", n)
```

## The solution

The errors are now caught by a helper of the runtime, `caja_catch_async_panic`, which belongs to no `.caja` file.
