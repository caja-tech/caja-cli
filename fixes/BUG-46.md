# BUG-46: `log.export` prints arrays and maps inside of `Data`

- **Fixed in:** `cfb90c0` (fix(compiler): export plain JSON, and build a program that only uses math.rand)
- **Where:** `internal/pipeline/compiler/builtins.go`
- **Test:** `TestLogExportWritesPlainJSON`

## The bug

The generated code keeps an array or a map in a Go struct with a field `Data`. `log.export` printed that struct instead of what is in it, at any depth. The fields of Caja structs had a capital letter, unlike in `http.toJSON`.

## When it happens

```caja
import "log"
log.export([1, 2]) // printed {"Data":[1,2]}
```

## The solution

`log.export` prints the same JSON as `http.toJSON`. The CSV file of `--export` was right, and hasn't changed.
