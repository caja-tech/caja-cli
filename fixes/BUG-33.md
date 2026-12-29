# BUG-33: A nullable type parameter doesn't build

- **Fixed in:** `a35b32b` (fix(compiler): build a nullable type parameter)
- **Where:** `internal/pipeline/compiler/generics.go`, `internal/pipeline/analyzer/generics.go`
- **Test:** `TestNullableOfATypeParameter`

## The bug

A `T?` is a pointer to a `T` in Go. A plain number given to one wasn't put behind a pointer. For a struct it was one pointer too many: outside of generic code a nullable struct is the same pointer as the struct itself.

## When it happens

```caja
type Opt<T> struct {
	value T?
}
let n = Opt::<Number> { value: 5 } // cannot use 5.0 as *float64 value in struct literal
```

## The solution

Values are converted where they enter or leave something generic: fields, arguments and results. A plain value given to a `T?` also says what `T` is. Go gets the type arguments of a call when it couldn't find them by itself, as in `none::<Point>()`.
