# BUG-10: names that mean something in Go don't build

- **Fixed in:** `fd510fd` (fix(compiler): accept names that mean something in Go)
- **Where:** `internal/pipeline/compiler/names.go` and `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestNamesThatMeanSomethingInGo`

## The bug

Names were copied to the generated Go as they were. A valid Caja name can mean something else there, and then the build failed with an error about code the user never wrote:

```
syntax error: unexpected go, expected name
```

## When it happens

**1. Go keywords that aren't Caja keywords:** `go`, `chan`, `select`, `range`, `defer`, `switch`, `func`, `var`, `map`, `for`, `case`, `default`, `package`, `interface` and a few more.

```caja
let range = 10 // didn't build
let area = fn(func: Number) -> Number { return func * 2 } // didn't build
```

**2. Names that the generated code uses itself**, such as `fmt`, `strings`, `time`, `math`, `string` or `append`. These only failed if the program also needed what they replaced:

```caja
let math = 1
let rest = 7 % 4 // didn't build, because % uses Go's math package
```

**3. A parameter called `key` or `result` in a `memo` function**, because the code around it had variables with those names.

## The solution

Names on a list of reserved words get an underscore at the end in the generated Go: `go` becomes `go_`. So that this can't clash with a `go_` in the same program, that one becomes `go__`, and so on. Nothing changes in Caja: the names in errors and in the editor are the ones in the source.

The variables around a `memo` function are now `_key` and `_result`.

Every name on the list was tried as a variable, a parameter, a function, a generic function, a type parameter and a constraint. Structs and unions don't need this, because their names start with a capital letter and no reserved word does.
