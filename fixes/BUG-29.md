# BUG-29: A generic function can't use anything else from the top level

- **Fixed in:** `4a7f023` (fix(compiler): let generic functions use the top level)
- **Where:** `internal/pipeline/compiler/declarations.go`
- **Test:** `TestGenericFunctionUsesTheTopLevel`

## The bug

Go only allows generic functions outside of `main`, and everything else at the top level of a program was inside. A generic function could call other generic functions and built-ins, but no ordinary function, constant or constraint.

## When it happens

```caja
let inc = fn(n: Number) -> Number { return n + 1 }
let f = fn<T>(v: T) -> Number { return inc(1) } // undefined: inc
```

## The solution

The names that code outside of `main` uses are declared outside as well, and get their value at the same point as before. The others stay local.
