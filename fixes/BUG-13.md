# BUG-13: `date.parse` accepts any text

- **Fixed in:** `7944d30` (fix(compiler): reject invalid dates in date.parse)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestParseOfAnInvalidDate`

## The bug

`date.parse` ignored the error when the text wasn't a date, and returned January 1 of the year 1. The mistake only showed up later, as a wrong result.

## When it happens

```caja
import "log"
import "date"
log.info("year", date.year(date.parse("junk"))) // 1
log.info("year", date.year(date.parse("28/12/2026"))) // 1
log.info("year", date.year(date.parse("2026-02-30"))) // 1
```

Date literals, such as `'2026-02-30'`, weren't affected: they are checked when the program is compiled.

## The solution

The program stops with an error on the line of the call:

```
error: invalid date '28/12/2026': write it like 2026-12-28
```

To handle invalid text without stopping, use `cast.to(text, fallback)` with a `Date` as the fallback.
