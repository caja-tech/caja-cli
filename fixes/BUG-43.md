# BUG-43: A generic function can't use the variables around it

- **Fixed in:** `41a3fa8` (fix(compiler): let generic functions take functions, be values and use what is around them)
- **Where:** `internal/pipeline/compiler/generics.go`
- **Test:** `TestGenericFunctionUsesTheVariablesAroundIt`

## The bug

Go only has generic functions outside of any other, where they can't see the variables of the function that contains them in Caja. BUG-30 made that a clear error, but it is valid Caja.

## When it happens

```caja
let outer = fn(n: Number) -> Number {
	let get = fn<T>(v: T) -> Number { return n } // error
	return get("a")
}
```

## The solution

Such a function is made by another one outside, which gets the variables and the type parameters around it. A variable that changes is given by its address, so the function sees the changes. If the inner function has a type parameter with the same name as one around it that it also needs, an error asks for another name.

BUG-44 changed one part of this: using a variable that changes is an error now.
