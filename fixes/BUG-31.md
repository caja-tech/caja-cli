# BUG-31: A generic function can't get another name

- **Fixed in:** `94c1281` (fix(compiler): allow generic functions in functions and under other names)
- **Where:** `internal/pipeline/compiler/generics.go`
- **Test:** `TestGenericFunctionUnderAnotherName`

## The bug

Go has no values that are generic functions. A variable for one was declared with the type parameter in its type, which failed with `undefined: T`.

## When it happens

```caja
import "array"
let size = array.len // undefined: T
let same = fn<T>(v: T) -> T { return v }
let other = same     // undefined: T
```

## The solution

The new name becomes a generic function that calls the first one. Giving such a name another function later isn't possible, and is an error that names the variable.
