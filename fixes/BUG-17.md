# BUG-17: `async` only works if the top level uses it too

- **Fixed in:** `aec1b0c` (fix(compiler): build async that is only used inside functions)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestAsyncOnlyInsideAFunction`

## The bug

A program that used `async`, `await` or `unwrap` only inside functions failed to build with `undefined: asyncTask`. The compiler adds that type when a flag is set, but each function is compiled with a context of its own, and the flag never got back to the program's.

## When it happens

```caja
import "log"
let double = fn(n: Number) -> Number { return n * 2 }
let run = fn(n: Number) -> Number {
	let task = async double(n) // undefined: asyncTask
	let result = unwrap task
	return result
}
log.info("result", run(4))
```

## The solution

The flag is now in the set that all functions of a program share, like the ones for the other helpers.
