# BUG-40: Operators don't build on a value that can be nil

- **Fixed in:** `1cc952d` (fix(compiler): allow operators on a value that can be nil)
- **Where:** `internal/pipeline/compiler/generics.go`, `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestOperatorsOnAValueThatCanBeNil`

## The bug

The analyzer accepts a value that can be nil, such as `p?.x`, in arithmetic, comparisons, conditions and indexes. In Go it is a pointer, which none of these take: `mismatched types *float64 and untyped float`. Checking it for nil first didn't help.

## When it happens

```caja
type Point struct {
	x Number
}
let p: Point? = Point { x: 1 }
let y = p?.x
if (y != nil) {
	let z = y + 1 // doesn't build
}
```

## The solution

The value is taken out of the pointer where it is needed. If it is nil there, the program stops with `value is nil` and the line, as in the Caja runtime. `==` and `!=` still compare with nil.
