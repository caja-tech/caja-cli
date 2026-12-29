# BUG-11: a program that only uses `http.parseJSON` doesn't build

- **Fixed in:** `7b7ce8c` (fix(compiler): build programs that only use http.parseJSON)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestParseJSONIsTheOnlyUseOfHTTP`

## The bug

The Go helpers for JSON use the package `reflect`, but `http.parseJSON` didn't ask for it to be imported. The build failed with an error about code the user never wrote:

```
undefined: reflect
```

## When it happens

**1. `http.parseJSON` and nothing else that needs `reflect`.** Any call of `log` hides the bug, because it imports the package too:

```caja
import "http"
let data = http.parseJSON("{}") // didn't build
```

**2. A `memo` function with an array, map or struct as a parameter, in a program that uses `http`:**

```caja
import "http"
let first = memo fn(xs: [Number]) -> Number { return xs[0] }
let response = http.ok("a") // didn't build
```

## The solution

`reflect` is now imported whenever the generated code contains the JSON helpers, whatever the reason they are there.
