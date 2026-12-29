# environment

## Purpose

What the analyzer and the IL generator share about a program: the `ObjectType` tags, and which modules it imports. Nothing here runs anything; the values of a running program live in the Rust runtime.

## Integration

- **Imports:** `internal/pipeline/ast` only.
- **Depended on by:** `analyzer` (and its `symbol` package), `il`, `internal/script` and `internal/lsp`.

## How it works

- `ObjectType` and its constants (`NUMBER_OBJ`, `ANY_OBJ`, ...) are what `symbol.Symbol.Type()` returns.
- `NewEnvironment(baseDir, fileName, isModule)` makes the record of one file. `ModuleASTs`, `ModuleAnalyzers`, `ModuleFilePaths` and `ModuleIDs` are filled in by the analyzer while it resolves imports, and read by `il`.

## Gotchas / invariants

- The analyzer shares these maps **by reference** between a file and everything it imports, so that a nested import ends up in the maps of the entry script. Don't copy them.
