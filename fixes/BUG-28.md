# BUG-28: The compiler crashes on a built-in used as a value inside a function

- **Fixed in:** `32e4e44` (fix(compiler): accept a built-in as a value inside a function)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestBuiltInAsAValueInsideAFunction`

## The bug

A built-in used as a value needs a Go function outside of `main` (see BUG-14). The code inside a function had no access to the place where those are written, and `caja` stopped with a nil pointer panic.

## When it happens

```caja
import "math"
let apply = fn(n: Number) -> Number {
	let g = math.abs // panic: runtime error: invalid memory address or nil pointer dereference
	return g(n)
}
```

## The solution

The functions inside a program share that place with the top level.
