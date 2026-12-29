# BUG-5: changing a copied generic struct also changes the original

- **Fixed in:** `8e13b6b` (fix(compiler): copy the structs inside a generic struct)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestCopiesOfGenericStructsAreIndependent`

## The bug

A copy of a struct shares its contents with the original until one of them is changed. For that to work, copying a struct marks everything inside it as shared, and a write to something shared makes its own copy first.

Fields whose type is a type parameter were left out. The compiler decides which fields to mark when it generates the struct type, and at that point it doesn't know whether `T` will be a number or another struct. So the inner struct was never marked, and a write through the copy changed both.

## When it happens

**1. A struct held by a generic struct:**

```caja
type Point struct {
	x Number
}
type Holder<T> struct {
	value T
}
let first = Holder::<Point> { value: Point { x: 1 } }
let second = first
second.value.x = 9
log.info("first", first.value.x) // printed 9, should be 1
```

**2. Any of several type parameters:**

```caja
type Pair<A, B> struct {
	first A
	second B
}
let one = Pair::<Point, Point> { first: Point { x: 1 }, second: Point { x: 1 } }
let two = one
two.second.x = 9 // also changed one
```

It didn't happen in a struct without type parameters, or in a field like `[T]`, because the compiler always knows that an array can be shared.

## The solution

For a field whose type is a type parameter, the generated code now checks at run time whether the value is one that can be shared, and marks it if so:

```go
if v, ok := any(s.Value).(cajaSharable); ok {
	v.cajaSetShared()
}
```
