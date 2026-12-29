# BUG-38: A `memo` function can return the result of other arguments

- **Fixed in:** `bdbe35d` (fix(compiler): key memo results by content and by what changes)
- **Where:** `internal/pipeline/compiler/memo.go`
- **Test:** `TestMemoTellsArgumentsApart`

## The bug

An argument that is an array, a map or a struct was turned into JSON, and a 64-bit hash of that was the key. JSON has no functions, so for a struct with a function in it the text was always empty, and every such struct had the same key. Two other values could also have the same hash, which is very unlikely.

## When it happens

```caja
type User struct {
	id Number
	key fn() -> String
}
let idOf = memo fn(u: User) -> Number { return u.id }
idOf(User { id: 1, key: fn() -> String { return "a" } }) // 1
idOf(User { id: 2, key: fn() -> String { return "b" } }) // 1
```

## The solution

The key is the whole content of the arguments, in a form that is only the same for equal values. Functions are told apart by identity.
