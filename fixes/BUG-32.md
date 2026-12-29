# BUG-32: Generic functions don't work with generic structs

- **Fixed in:** `08da661` (fix(analyzer): support generic structs in generic functions)
- **Where:** `internal/pipeline/analyzer/generics.go`, `internal/pipeline/analyzer/symbol/struct.go`
- **Test:** `TestGenericFunctionWithAGenericStruct`, `TestGenericStructsWithOtherTypeArgumentsDiffer`

## The bug

Filling in the type parameters of a function lost those of the structs in its types, so `Box<T>` became a `Box` without type arguments. Five more things were wrong around it:

- The type arguments of a struct were not used to infer the ones of a function.
- A struct from another module lost the module it came from.
- A generic struct with a field of its own type only had the fields above that one when it was reached through it.
- `Box<Number>` was accepted where a `Box<String>` was needed, and failed in the Go build.
- `[v, v]` in a generic function made two items that shared one struct, so changing one changed the other.

## When it happens

```caja
type Box<T> struct {
	value T
}
let open = fn<T>(b: Box<T>) -> T { return b.value }
open(Box::<Number> { value: 3 }) // cannot use generic type Box[T any] without instantiation
```

## The solution

The type arguments of a struct are filled in, inferred and compared like any other part of a type, and error messages show them. A value of a generic type is marked as shared when it gets a second owner.
