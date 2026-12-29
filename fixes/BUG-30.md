# BUG-30: A generic function inside another function doesn't build

- **Fixed in:** `94c1281` (fix(compiler): allow generic functions in functions and under other names)
- **Where:** `internal/pipeline/compiler/generics.go`
- **Test:** `TestGenericFunctionInsideAFunction`

## The bug

The generic function was dropped from the generated code, so every use of it failed with an undefined name.

## When it happens

```caja
let outer = fn(n: Number) -> Number {
	let same = fn<T>(v: T) -> T { return v }
	return same(n) // undefined: same
}
```

## The solution

It is declared outside of `main` under a name of its own, so two functions can each have a `same`. Such a function can't see the variables of the function around it, which Go has no way to express. Using one is now an error that says so and suggests a parameter.
