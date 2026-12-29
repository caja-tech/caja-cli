# BUG-12: `http.toJSON` writes dates and instants as `{}`

- **Fixed in:** `33c0397` (fix(compiler): write dates and instants in http.toJSON)
- **Where:** `internal/pipeline/compiler/builtins.go` and `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestToJSONOfDatesAndInstants`

## The bug

A `Date` and an `Instant` are both a `time.Time` in the generated Go, which is a struct with only private fields. `http.toJSON` and `http.json` write a struct's public fields, so the value was silently lost.

## When it happens

Anywhere in the value, also inside structs, arrays and maps:

```caja
import "log"
import "http"
import "time"
type Order struct {
	due Date
}
log.info("order", http.toJSON(Order { due: '2026-12-28' })) // {"due":{}}
log.info("now", http.toJSON(time.now())) // {}
```

## The solution

A `Date` is written as `"2026-12-28"`, and an `Instant` in the usual RFC 3339 form, `"2026-12-28T13:40:00Z"`.

To tell them apart when the program runs, every `Date` now has a time zone value of its own, `cajaDateZone`, that no `Instant` has. It is UTC under another identity, so calculations stay the same.

This also fixes `date.today()`. It used the time zone of the machine while other dates used UTC, so it was never equal to the same day written as a literal.
