# BUG-21: A task sees changes made after `async`

- **Fixed in:** `df66f06` (fix(compiler): give a task the values its variables have at async)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestTasksGetTheValuesAtAsync`

## The bug

The code of the task read the variables itself, once it ran. It usually started after the lines below the `async`, so it saw what they had changed. The result depended on timing.

## When it happens

```caja
import "log"
let double = fn(n: Number) -> Number { return n * 2 }
let n = 1
let task = async double(n)
n = 50
let result = unwrap task
log.info("result", result) // 100 most of the time, and sometimes 2
```

## The solution

The variables in the expression are now copied before the task starts, so the result is always 2. This includes elements and fields that are written later, `active` variables and variables that hold a function. A function written inside the expression, or called by it, still sees the current value of the variables it uses itself.
