# BUG-39: A `memo` function doesn't keep the results of its tail calls

- **Fixed in:** `193f98f` (fix(compiler): keep the results of a memo function's tail calls)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestMemoKeepsTheResultsOfItsTailCalls`

## The bug

A function that ends by calling itself jumps back to its start instead. In a `memo` function that skipped the cache, so only the result of the first call was kept and the rest was computed again each time.

## When it happens

```caja
let down = memo fn(n: Number) -> Number {
	if (n == 0) {
		return 7
	}
	return down(n - 1)
}
down(2)
down(1) // computed again
```

## The solution

A `memo` function always calls itself through the cache. Such a recursion uses the stack, like one that isn't in tail position.
