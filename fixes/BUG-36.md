# BUG-36: Functions can't be compared

- **Fixed in:** `dc80476` (fix(compiler): compare values by content and functions by identity)
- **Where:** `internal/pipeline/compiler/equality.go`
- **Test:** `TestEqualityOfFunctions`

## The bug

The analyzer accepts `f == g`, but Go only compares functions with nil: `invalid operation: f == g (func can only be compared to nil)`.

## When it happens

```caja
let f = fn(n: Number) -> Number { return n }
let g = f
let same = f == g
```

## The solution

Two functions are equal if they are the same value. Two that were made by separate runs of the same code are not. This is also how functions inside structs and arrays are compared.
