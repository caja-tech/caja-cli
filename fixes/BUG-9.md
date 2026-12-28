# BUG-9: writing an element of an `active` array or map doesn't update what depends on it

- **Fixed in:** `90ed3ed` (fix(compiler): update reactive variables when an element is written)
- **Where:** `internal/pipeline/compiler/transpiler.go` (`writeInto`) and `internal/pipeline/analyzer/analyzer.go`
- **Tests:** `TestWritingAnElementUpdatesReactiveVariables` and `TestElementsOfActiveVariablesHaveTypes`

## The bug

Assigning a whole new value to an `active` variable updates every variable that reacts to it. A write to one element changed the array in place without telling anyone, so the dependents kept their old value.

Two related problems had the same cause, which is that `active` arrays and maps weren't recognised as arrays and maps when they were indexed:

- The write also changed other variables holding the same array.
- The analyzer didn't know the type of an element. It let a String be written to an array of Numbers, which then failed in `go build`, and some reads failed while the program ran, with `cannot index into value of type ...`.

## When it happens

**1. A write to an element:**

```caja
let head = fn(xs: [Number]) -> Number { return xs[0] }
let active xs = [1, 2]
let active h = head(react xs)
xs[0] = 9
log.info("h", h) // printed 1, should be 9
```

**2. A map, or something deeper inside:**

```caja
let active prices = {"a": 1}
prices["a"] = 5 // dependents kept 1

let active grid = [[1, 2], [3, 4]]
grid[1][0] = 8 // dependents kept 3
```

**3. A write of the wrong type:**

```caja
let active xs = [1, 2]
xs[0] = "a" // the error came from Go instead of Caja
```

## The solution

A write to part of an `active` variable now takes its contents, copies them if another variable shares them, changes the copy, and stores it the same way an ordinary assignment does. That last step is what updates the dependents. In the generated Go, `xs[0] = 9` becomes:

```go
_value := 9.0
_active := xs.Get()
if _active.cajaShared {
	_active = _active.cajaClone()
}
_active.Data[int(0.0)] = _value
xs.Set(_active)
```

The analyzer and the compiler now look at what an `active` variable holds when it is indexed.
