# BUG-34: An empty literal inside of another value doesn't build

- **Fixed in:** `c29ee47` (fix(analyzer): type an empty literal inside of another value)
- **Where:** `internal/pipeline/analyzer/analyzer.go`, `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestEmptyLiteralInAnotherValue`

## The bug

An empty array or map only got its type from a declared variable, a returned value or an argument. In a struct field, a map argument, an assignment to a field or another array, it became an array of anything, which Go doesn't accept as an array of something. `[[], [1]]` had the same problem.

## When it happens

```caja
type Post struct {
	tags [String]
}
let p = Post { tags: [] } // cannot use *cajaArray[any] as *cajaArray[string]
```

## The solution

The type that a literal is needed as reaches the literals inside of it. In an array or a map without such a type, an item that isn't empty decides.
