# BUG-15: `cast.to` with a struct that can be nil doesn't build

- **Fixed in:** `2feaa77` (fix(compiler): build cast.to with a struct that can be nil)
- **Where:** `internal/pipeline/compiler/builtins.go`
- **Test:** `TestCastOfANullableStruct`

## The bug

If the value could be nil, `cast.to` read what its pointer points to. That is right for a `Number?`, but a struct is always a pointer, so the result had the wrong Go type:

```
cannot use v (variable of type Pet) as *Pet value in return statement
```

## When it happens

```caja
import "cast"
type Pet struct {
	name String
	friend Pet?
}
let tom = Pet { name: "Tom", friend: nil }
let friend = cast.to(tom.friend, tom) // didn't build
```

## The solution

`cast.to` only reads through the pointer if the type without nil isn't a pointer itself.
