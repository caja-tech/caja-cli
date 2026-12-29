# BUG-2: pushing to a moved array also changes other variables

- **Fixed in:** `3655cac` (fix(compiler): keep other owners of an array intact when it is moved)
- **Where:** `internal/pipeline/compiler/builtins.go`
- **Test:** `TestMoveLeavesOtherOwnersAlone`

## The bug

Values in Caja behave like copies: changing one variable never changes another. To make that cheap, the compiler shares the data and copies it only when someone changes it.

`move` says "I don't need this variable any more", so `array.push(move a, 1)` can add to the array in place without a copy. Two mistakes made it skip the copy when it was still needed:

- **Moving a part of something.** In `move box.items`, `box` still holds the array and can still be used. The compiler treated the array as if nobody else had it.
- **Moving one of two owners.** After `let b = a`, both variables share the array. `move b` gives up `b` only, but `array.push` and `array.pop` changed the shared array without checking whether it was shared.

The result was wrong data with no error, which makes this the most serious of these bugs.

## When it happens

**1. Moving a struct's field:**

```caja
import "array"
type Box struct {
	items [Number]
}
let box = Box { items: [1, 2] }
let more = array.push(move box.items, 3)
box.items // was [1, 2, 3], should be [1, 2]
```

**2. Moving an element of an array:**

```caja
let lists = [[1], [2]]
let first = move lists[0]
first[0] = 9
lists // was [[9], [2]], should be [[1], [2]]
```

**3. Moving a variable that shares its array with another one:**

```caja
let a = [1, 2]
let b = a
let more = array.push(move b, 3)
a // was [1, 2, 3], should be [1, 2]
```

`array.pop` had the same problem in cases 1 and 3.

## The solution

- `isOwned` now treats `move` as giving up ownership only when it is applied to a variable, or to a value that was just created. `move box.items` is an ordinary read, so the value is marked as shared.
- `caja_array_push_owned` and `caja_array_pop_owned` check whether the array is shared, and make a copy if it is.

Moving a variable that is the only owner still changes the array in place, so the fast case stays fast.
