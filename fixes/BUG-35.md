# BUG-35: `==` compares arrays, maps and structs by address

- **Fixed in:** `dc80476` (fix(compiler): compare values by content and functions by identity)
- **Where:** `internal/pipeline/compiler/equality.go`
- **Test:** `TestEqualityByContent`

## The bug

These values are pointers in Go, and `==` compared the pointers. Two arrays with the same items were not equal, and a copy stopped being equal to the original after the first write that changed nothing. Comparing `p?.x` with a number didn't build.

## When it happens

```caja
import "log"
log.info("arrays", [1, 2] == [1, 2]) // false
```

## The solution

`==` and `!=` compare numbers, strings and booleans as before, and everything else by content at any depth. Two structs are equal if they have the same type and equal fields.
