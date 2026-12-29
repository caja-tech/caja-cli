# BUG-27: An empty literal given to a generic function doesn't build

- **Fixed in:** `d1d1450` (fix(analyzer): type an empty literal given to a generic function)
- **Where:** `internal/pipeline/analyzer/analyzer.go`, `internal/pipeline/compiler/builtins.go`
- **Test:** `TestEmptyLiteralAsAGenericArgument`

## The bug

An empty literal takes the type that its place asks for. In a call to a generic function that was a type parameter of the function, `T`, which means nothing outside of it. `array.len([])` failed with `undefined: T`, and `array.push([], 1)` was rejected with `conflicting types for T: T and Number`.

## When it happens

```caja
import "array"
let size = array.len([])
let numbers = array.push([], 1)
```

## The solution

Empty literals are left out when the type arguments are inferred, and get their type afterwards: `[]` in `array.push([], 1)` is a `[Number]`. A type parameter that nothing gives is `Any`.
