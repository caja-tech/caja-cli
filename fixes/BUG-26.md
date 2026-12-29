# BUG-26: An active variable in an array or map literal doesn't build

- **Fixed in:** `2ac9f74` (fix(analyzer): put the value of an active variable in a literal)
- **Where:** `internal/pipeline/analyzer/analyzer.go`
- **Test:** `TestActiveVariableInALiteral`

## The bug

The analyzer gave the literal the type of its first item. For an active variable that was an array of active values, while the generated code put plain values in it.

## When it happens

```caja
let active count = 1
let xs = [count, 2] // cannot use count.Get() (value of type float64) as *cajaActive[float64]
```

## The solution

An item that is an active variable counts as the type it holds. The literal has the value of that moment, and later changes of the variable don't reach it.
