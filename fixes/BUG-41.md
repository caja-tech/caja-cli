# BUG-41: A generic function doesn't take a function

- **Fixed in:** `41a3fa8` (fix(compiler): let generic functions take functions, be values and use what is around them)
- **Where:** `internal/pipeline/compiler/generics.go`
- **Test:** `TestFunctionAsATypeArgument`

## The bug

Every type parameter was `comparable` in Go, because the key of a map has to be. Functions aren't comparable there, so none could be given to a generic function: `func(float64) float64 does not satisfy comparable`.

## When it happens

```caja
let same = fn<T>(v: T) -> T { return v }
let one = fn(n: Number) -> Number { return n + 1 }
let f = same(one) // doesn't build
```

## The solution

Only a type parameter that is the key of a map is `comparable`, in the function itself, in a struct that it uses or in a function that it calls. All others are `any`.
