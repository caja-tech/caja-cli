# BUG-37: A `memo` function ignores changes of what it captures

- **Fixed in:** `bdbe35d` (fix(compiler): key memo results by content and by what changes)
- **Where:** `internal/pipeline/compiler/memo.go`
- **Test:** `TestMemoSeesChangesOfWhatItCaptures`

## The bug

Results were kept by the arguments only. After a captured variable changed, the function still returned the result for the old value.

## When it happens

```caja
let run = fn(k: Number) -> [Number] {
	let rate = k
	let scale = memo fn(n: Number) -> Number { return n * rate }
	let a = scale(5)
	rate = 3
	return [a, scale(5)] // [10, 10] for run(2) instead of [10, 15]
}
```

## The solution

The captured variables that something writes to, and the active ones, are part of the key. The others can't change, so they cost nothing.

BUG-44 replaced this: capturing a variable that changes is an error now.
