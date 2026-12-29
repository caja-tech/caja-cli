# BUG-19: A stream with a stage that returns nothing doesn't build

- **Fixed in:** `74441f7` (fix(compiler): build streams with a stage that returns nothing)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestStreamStagesThatReturnNothing`

## The bug

A stage's result went into a variable and a channel of its type. `Nothing` is no type in Go and the call has no value, so the build failed with `undefined: Nothing` and `(no value) used as value`.

## When it happens

```caja
import "log"
let say = fn(n: Number) -> Nothing { log.info("say", n) }
let ns = [1, 2]
ns |>> say // undefined: Nothing
```

## The solution

The stage calls the function and passes on nil, so the stream still gives one element for each call. `Nothing` inside another type, such as the array of the results, becomes Go's `any`.
