# BUG-14: built-ins used as values don't build

- **Fixed in:** `134d89e` (fix(compiler): build programs that use a built-in as a value)
- **Where:** `internal/pipeline/compiler/builtins.go` and `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestBuiltinsAsValues`

## The bug

A built-in that wasn't called right away was translated to a Go function with the same name, such as `string.ToUpper`. That only exists by luck: `math.sqrt` worked, because Go has a `math.Sqrt`, and almost everything else failed.

```
undefined: string.ToUpper
```

## When it happens

```caja
import "string"
import "array"
import { trim } from "string"
let apply = fn(f: fn(String) -> String, text: String) -> String { return f(text) }
let a = apply(string.toUpper, "a") // didn't build
let b = apply(trim, " a ") // didn't build
let functions = [string.toLower] // didn't build
```

## The solution

The compiler writes a small Go function that calls the built-in, and uses that function as the value. Built-ins with type parameters, such as `array.len`, become Go functions with type parameters.

Two limits stay:

- The functions of `date`, `time` and `log`, and `cast.to`, have no type that describes them as a value. They give a clear error now: `date.year can't be used as a value: call it inside a function instead`.
- `let size = array.len` still doesn't build, because nothing says what its type parameter is. The same is true for a generic function written in Caja. Passing `array.len` to a parameter with a full type works.
