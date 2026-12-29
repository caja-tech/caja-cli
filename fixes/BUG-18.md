# BUG-18: `async` with a function that returns nothing doesn't build

- **Fixed in:** `a22ed51` (fix(compiler): build async with a function that returns nothing)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestAsyncWithAFunctionThatReturnsNothing`

## The bug

The generated code stored the result of the call in the task. A function that returns `Nothing` has no result in Go, so the build failed with `(no value) used as value`.

## When it happens

```caja
import "log"
let say = fn(text: String) -> Nothing { log.info("say", text) }
let task = async say("hi") // say("hi") (no value) used as value
await task
```

## The solution

Such a call is now a statement of its own in the task. `unwrap` of the task only waits.
