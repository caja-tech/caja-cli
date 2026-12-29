# BUG-42: A generic function with its type arguments isn't a value

- **Fixed in:** `41a3fa8` (fix(compiler): let generic functions take functions, be values and use what is around them)
- **Where:** `internal/pipeline/analyzer/generics.go`, `internal/pipeline/compiler/generics.go`
- **Test:** `TestGenericFunctionWithTypeArgumentsAsAValue`, `TestTypeArgumentsWithoutACall`

## The bug

The parser accepts `same::<Number>` without a call, but the analyzer didn't know it and gave it no type, and the generated code left out the type arguments.

## When it happens

```caja
let same = fn<T>(v: T) -> T { return v }
let g = same::<Number> // doesn't build
g(3)
```

## The solution

It is an ordinary function of the type that the arguments give, here `fn(Number) -> Number`. The wrong number of type arguments, an unknown type and a name that isn't a generic function are errors.
