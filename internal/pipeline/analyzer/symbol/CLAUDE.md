# analyzer/symbol

## Purpose

Defines the symbol-table type hierarchy that `analyzer` builds while walking the AST and that `il` reads to decide what IL to emit. This is the analyzer's *output vocabulary* for types — the analyzer decides which symbol a name resolves to, and every symbol type here knows how to describe itself as a Caja type.

## Integration

- **Imports:** kept minimal and self-contained; it's a leaf-ish type-hierarchy package underneath `analyzer`.
- **Depended on by:** `internal/pipeline/analyzer` (produces symbols during scope resolution), `internal/pipeline/il` (`typeFor` turns symbols into the types of IL), `internal/lsp` (imports this directly for hover/signature-help type display).
- It has its own file rather than being folded into `analyzer`'s doc specifically because `il` and `lsp` consume it directly as a public contract — it isn't private analyzer plumbing.

## How it works

- `symbol.Symbol` is the core interface every type-representation implements.
- Concrete symbol types, one file each: `basic.go` (primitives), `array.go`, `map.go`, `struct.go`, `function.go`, `union.go`, `generic.go` / `constraint.go` (generics), `nullable.go` / `null.go` (optional types), `async.go` (async values), `builtin.go`, `module.go`.
- `symbol.GetStandardModule` resolves the built-in/standard-library module symbols (as opposed to user-imported `.caja` modules, which go through `analyzer`'s import resolution). `builtinDefaults` in `mcp.go` has the parameters that a call of a built-in can leave out.

## Gotchas / invariants

- A type parameter (`GenericSymbol`) has the type `GENERIC_OBJ`, not `ANY_OBJ`: nothing is known about its values, so it only fits itself, while `ANY_OBJ` fits everywhere. That holds inside of the function that declares it. Outside, a call finds out what it stands for (`Infer` in `infer.go`) and replaces it (`Substitute`). Generic functions among the arguments come last, because they depend on what the others say. Then the place of the call counts (`inferFromPlace` in the analyzer), and a type parameter of the result that is still unknown is an error. Only a value whose type is known while running, as from `http.parseJSON`, makes it Any.
- Some symbols are *wrappers* that forward `Type()` calls to an underlying symbol — notably nullable and async symbols. Any code that switches on `sym.Type()` to decide behavior (as `typeFor` in `il/generate.go` does) must check for these wrapper interfaces (`NullableSymbol`, `AsyncSymbol`) **first**, before falling through to a generic `Type()` switch, or it will silently treat a `Nullable<Number>` as a plain `Number`.
- This package defines *what a type is*, not *how it behaves when a program runs* — that is in `runtime/`, and [IL.md](../../../../docs/runtime/IL.md) specifies it.
