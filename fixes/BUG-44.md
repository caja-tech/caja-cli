# BUG-44: A function can use a variable around it that changes

- **Fixed in:** `fa377de` (fix(analyzer): reject functions that capture a variable that changes)
- **Where:** `internal/pipeline/analyzer/purity.go`
- **Test:** `TestFunctionsOnlyCaptureWhatNeverChanges`

## The bug

Caja functions are pure: the same arguments give the same result. The analyzer only checked this for the variables of the top level. A function inside another one could read a variable that changed between two calls, or move it. At the top level, a function could call another one that was replaced later.

## When it happens

```caja
let outer = fn(n: Number) -> [Number] {
	let k = n
	let get = fn(v: Number) -> Number { return k }
	let a = get(1)
	k = 5
	return [a, get(1)] // outer(1) gave [1, 5]
}
```

## The solution

A function can use constants, parameters, and variables of the function around it that never change. Using one that is assigned again, written into or moved anywhere is an error, and so is using an `active` one:

```
pure functions cannot capture 'k', because it is assigned again on line 5. Suggestion: pass it as a parameter, or copy it into a const first
```

It doesn't matter if the change comes before the function. In that case, copy the value: `const now = k`.

This replaces the solutions of BUG-37 and of BUG-43 for variables that change. A `memo` function can't capture one any more, so its arguments are the whole key again.
