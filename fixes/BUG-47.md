# BUG-47: A program that only uses `math.rand` doesn't build

- **Fixed in:** `cfb90c0` (fix(compiler): export plain JSON, and build a program that only uses math.rand)
- **Where:** `internal/pipeline/compiler/builtins.go`
- **Test:** `TestRandomNumbersWithoutOtherMath`

## The bug

Go has its random numbers in another package than the rest of `math`. The generated code imported both, and Go rejects an import that nothing uses: `"math" imported and not used`.

## When it happens

```caja
import "log"
import "math"
log.info("number", math.rand())
```

## The solution

The generated code always uses something of `math` in such a program.
