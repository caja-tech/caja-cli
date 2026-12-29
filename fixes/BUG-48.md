# BUG-48: An active variable can't be used as a value

- **Fixed in:** `dfd1e1d` (fix(analyzer): read an active variable as its value)
- **Where:** `internal/pipeline/analyzer/analyzer.go`, `analyze`
- **Test:** `TestActiveVariablesAreReadAsTheirValue`, `conformance/reactive/active_as_value.caja`

## The bug

Reading an active variable gave the type `active Number` instead of `Number`. An active type accepts its plain type, but not the other way round, so whatever expected a plain value rejected it. Some errors named the same type twice, because they left out the word `active`:

```
type error: function declared to return Number, but body returns Number
```

A copy, as in `let y = x`, also got the active type. Then `react y` was accepted, and the program failed later with invalid IL.

## When it happens

```caja
let inc = fn(n: Number) -> Number { return n + 1 }
let active x = 1
let a = inc(x)       // argument 1 expected Number, got active Number
let b: Number = x    // cannot assign active Number to Number
let f = fn(n: Number) -> Number {
	let active k = n
	return k         // declared to return Number, but body returns Number
}
```

It also happened in pipes, method calls, struct fields, streams, and with an active function or struct.

## The solution

Reading an active variable gives the type of its value, everywhere. Only `react` looks at the variable itself. A copy is a plain variable. The error for a wrong result now names whole types, such as `[String]`, instead of `Array`.
