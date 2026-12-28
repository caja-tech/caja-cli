# BUG-6: a `memo` function inside another function doesn't build

- **Fixed in:** `1872c81` (fix(compiler): build memo functions declared inside a function)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestMemoInsideAFunction`

## The bug

A `memo` function keeps its results in a cache. The compiler declared that cache at the top of the generated Go file, but a function's code is generated separately and had no access to that part of the file. The declaration was silently dropped, and the build failed with:

```
undefined: _memo_slow
```

## When it happens

**1. A `memo` function declared inside a function:**

```caja
let make = fn(k: Number) -> Number {
	let double = memo fn(n: Number) -> Number { return n * k }
	return double(2) // didn't build
}
```

**2. The same, when it calls itself:**

```caja
let run = fn(k: Number) -> Number {
	let slow = memo fn(n: Number) -> Number {
		if (n == 0) { return k }
		return slow(n - 1) + 1
	}
	return slow(10) // didn't build
}
```

A `memo` function at the top level of a file always worked.

## The solution

Inside a function, the cache is now declared right next to the `memo` function, so every call of the enclosing function starts with an empty one.

That is also needed for correct results. In the first example, `double(2)` depends on `k`. With one cache for the whole program, `make(4)` would return the result remembered from `make(3)`.
