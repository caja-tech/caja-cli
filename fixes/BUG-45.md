# BUG-45: A variable that nothing uses doesn't build in a function

- **Fixed in:** `cf2b329` (fix(compiler): build a function with a variable that nothing uses)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestUnusedVariableInAFunction`

## The bug

Go rejects a local variable that nothing uses. Caja doesn't, and the compiler only handled it at the top level, so the build failed with `declared and not used`.

## When it happens

```caja
let f = fn(n: Number) -> Number {
	let unused = n + 1
	return n
}
```

## The solution

The generated code of a block uses each variable once, in a way that does nothing.
