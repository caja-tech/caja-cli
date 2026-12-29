# BUG-40: The analyzer accepts operators on a value that can be nil

- **Fixed in:** `ee1aedf` (fix(analyzer): reject operators on a value that can be nil)
- **Where:** `internal/pipeline/analyzer/analyzer.go`
- **Test:** `TestOperatorsOnAValueThatCanBeNil`, `TestValueThatCanBeNilThroughASafePipe`

## The bug

A type that can be nil, such as the `Number?` of `p?.x`, answers `Type()` with the type of its value. The checks of arithmetic, comparisons, conditions and array indexes only looked at that, so they took a `Number?` for a `Number`. The program then failed in the Go build with `mismatched types *float64 and untyped float`, or stopped at run time in the Caja runtime. Arguments and assignments already rejected such a value.

## When it happens

```caja
type Point struct {
	x Number
}
let p: Point? = Point { x: 1 }
let y = p?.x + 1 // passed the analyzer
```

## The solution

It is a type error: `operator '+' requires a value that can't be nil, got Number?`. The same goes for conditions and indexes. `==` and `!=` still accept such a value. To work with it, call a function with a safe pipe, which only runs if there is a value:

```caja
let inc = fn(n: Number) -> Number { return n + 1 }
let y = p?.x ?> inc // 2, or nil if p is nil
```

Checking for nil in an `if` first doesn't change the type of the variable, so it is an error inside of the `if` as well. Commit `1cc952d` first made these operators stop the program at run time, and this one replaced that.
