# BUG-16: `cast.to` gives Go's text for nil, arrays and more

- **Fixed in:** `363b51e` (fix(compiler): use the fallback of cast.to for nil, and Caja's text for the rest)
- **Where:** `internal/pipeline/compiler/builtins.go`
- **Test:** `TestCastToText`

## The bug

With a `String` as the fallback, `cast.to` used Go's own formatting for everything that wasn't a text or a date. So nil became the text `<nil>` instead of the fallback, and other values showed how the generated Go stores them.

## When it happens

```caja
import "log"
import "cast"
import "http"
import "time"
let data = http.parseJSON("{\"name\": null}")
log.info("nil", cast.to(nil, "none")) // <nil>
log.info("null", cast.to(data["name"], "none")) // <nil>
log.info("array", cast.to([1, 2], "none")) // &{[1 2] false}
log.info("instant", cast.to(time.unix(0, 0), "none")) // 1970-01-01 00:00:00 +0000 UTC
```

## The solution

Nil gives the fallback. Arrays, maps, structs, instants and values of type `Any` become the same text that `log` prints: `[1, 2]` and `1970-01-01 00:00:00`. A `Date` stays `2026-12-28`, also when its type is only known at runtime.
