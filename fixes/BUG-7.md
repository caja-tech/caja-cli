# BUG-7: `map.containsKey` and `map.delete` don't build with a struct key

- **Fixed in:** `e7e3694` (fix(compiler): accept struct keys in map.containsKey and map.delete)
- **Where:** `internal/pipeline/compiler/builtins.go`
- **Test:** `TestStructKeysInMapFunctions`

## The bug

A struct can be a map key if it has a `key` function that returns a String. The map stores that String, so everything that uses a struct as a key has to call `key` first. Map literals, `m[k]` and `m[k] = v` did. `map.containsKey` and `map.delete` passed the struct itself, and the build failed with:

```
type *User of ana does not match inferred type string for K
```

## When it happens

```caja
import "map"
type User struct {
	id Number
	key fn() -> String
}
let ana = User { id: 1, key: fn() -> String { return "ana" } }
let scores = {ana: 10}

let known = map.containsKey(scores, ana) // didn't build
let fewer = map.delete(scores, ana) // didn't build
let also = scores.containsKey(ana) // didn't build
let piped = scores |> map.containsKey(ana) // didn't build
```

## The solution

Both functions now call `key` when their second argument is a struct, as the other uses do. All the ways to call them go through the same code, so dot calls and pipes work too.
