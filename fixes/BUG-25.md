# BUG-25: A module's active variable can't be read through the module's name

- **Fixed in:** `598022e` (fix(compiler): read a module's active variable through its name)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestActiveVariableOfAModuleReadByAlias`

## The bug

An `active` variable is a cell in Go, and reading the variable reads what is in it. That was done for a name, such as one from `import { count }`, but not for `lib.count`, which gave the cell itself.

## When it happens

```caja
// lib.caja has: let active count = 1
import "log"
import "./lib"
log.info("sum", lib.count + 1) // mismatched types *cajaActive[float64] and untyped float
```

## The solution

Reading a member of a module reads the content of the cell if the member is active.
