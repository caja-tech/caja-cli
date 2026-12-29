# BUG-22: A struct from a function can't be a key in a map literal

- **Fixed in:** `02c6f3c` (fix(analyzer): accept a struct from a function as a map key)
- **Where:** `internal/pipeline/analyzer/analyzer.go`
- **Test:** `TestStructFromAFunctionAsAMapKey`

## The bug

The analyzer has two symbols for a struct: an instance, for a struct literal, and the definition, for what a function takes or returns. The check of the first key of a map literal only knew the instance, so it rejected valid keys with `map key must be String, Number, or a Struct with a 'key fn(): String' property`.

## When it happens

```caja
type User struct {
	id Number
	key fn() -> String
}
let user = fn(name: String) -> User {
	return User { id: 1, key: fn() -> String { return name } }
}
let scores = {user("ana"): 2} // rejected
```

## The solution

The check accepts both symbols.
