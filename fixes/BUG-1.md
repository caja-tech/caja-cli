# BUG-1: struct fields and map pairs are evaluated in a random order

- **Fixed in:** `b2b4063` (fix(compiler): evaluate struct fields and map pairs in source order)
- **Where:** `internal/pipeline/compiler/transpiler.go` and `internal/pipeline/analyzer/analyzer.go`
- **Test:** `TestLiteralsAreEvaluatedInSourceOrder`, `TestStructLiteralFieldsAreAnalyzedInSourceOrder`

## The bug

The values inside a struct literal or a map literal should be evaluated in the order they are written. Instead, the order was random, and it could change every time the program was built.

The parser stores the content of both literals in a Go map. Go deliberately gives a different order each time a map is looped over. Two stages looped over it directly:

- The **compiler** wrote the fields to the generated Go code in that random order, so the program ran them in that order.
- The **analyzer** checked them in that random order, so a rule that depends on what comes first, such as "don't use a moved variable", gave random answers.

It goes unnoticed while the values have no side effects, because the resulting struct or map is the same.

## When it happens

**1. Values that print or have another effect.** These two lines could come out in either order:

```caja
import "log"
type Point struct {
	x Number
	y Number
}
let show = fn(n: Number) -> Number {
	log.info("evaluating", n)
	return n
}
let p = Point { x: show(1), y: show(2) }
```

**2. Map literals**, for both keys and values:

```caja
let m = {show(1): show(2), show(3): show(4)}
```

**3. A valid program that was sometimes rejected.** `a` reads `xs` before `b` moves it, so this is correct. When the analyzer happened to look at `b` first, it reported `use of moved variable 'xs'`:

```caja
type Pair struct {
	a [Number]
	b [Number]
}
let xs = [1]
let pair = Pair { a: xs, b: move xs }
```

## The solution

Two methods in `internal/pipeline/ast/inspect.go` return the content in the order it was written, using each node's position: `StructLiteral.FieldNames()` and `MapLiteral.Keys()`. The analyzer and the compiler now loop over those.

New code that visits a struct or map literal must use them too, and never range over `Fields` or `Pairs` when the order matters.
