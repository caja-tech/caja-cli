# BUG-23: A safe pipe into a function that gives a plain value doesn't build

- **Fixed in:** `63e4d7f` (fix(compiler): build a safe pipe into a function that gives a plain value)
- **Where:** `internal/pipeline/compiler/transpiler.go`, `internal/pipeline/analyzer/analyzer.go`
- **Test:** `TestSafePipeIntoAFunctionThatGivesAPlainValue`

## The bug

The result of `?>` can be nil, so it is a pointer in Go. A function that returns a `Number`, `String` or `Boolean` gives a plain value, and the generated code returned that where a pointer was needed. A function that returns nothing has no value at all, and didn't build either.

## When it happens

```caja
type Point struct {
	x Number
}
let size = fn(p: Point) -> Number { return p.x }
let p: Point? = Point { x: 1 }
let s = p ?> size // cannot use size(_val) (value of type float64) as *float64 value
```

## The solution

A plain result is put behind a pointer. A safe pipe into a function that returns nothing is a statement that calls it only if there is a value.
