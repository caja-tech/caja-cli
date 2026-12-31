# script

## Purpose

A thin orchestration facade over the front-end pipeline: turns raw `.caja` source text into a validated AST + environment in one call. It exists so the CLI doesn't need to know how to wire lexer → parser → analyzer itself.

## Integration

- **Imports:** `internal/pipeline/lexer`, `internal/pipeline/parser`, `internal/pipeline/ast`, `internal/pipeline/environment`, `internal/pipeline/analyzer`.
- **Depended on by:** `generateIL` in `cmd/cli/il.go`, which every command that compiles a script goes through.
- Contrast with `internal/lsp`, which needs cancellable per-keystroke re-analysis and so re-implements this same lexer→parser→analyzer sequence itself rather than calling into `script` — if you change the sequencing here, check whether `internal/lsp` needs the same change made independently.

## How it works

- `ParseWithDir(input, baseDir, filePath string) (*ast.Program, *environment.Environment, *analyzer.Analyzer, error)` runs the lexer, then the parser, then the analyzer in sequence, short-circuiting with an error if either the parser or the analyzer reports errors.
- `Parse` is the same with a writer for the errors. `caja ask ... serve` and `caja run --watch` need it, as their standard output belongs to a protocol.

## Gotchas / invariants

- `ParseWithDir` doesn't return raw diagnostics to the caller — the parser and analyzer print their own errors to stdout/stderr via `WriteErrors(w)` as a side effect *before* this function returns, and the caller only gets back a generic wrapped error. If you're changing error-reporting/formatting, the actual diagnostic text lives in the parser/analyzer, not here — this package just decides *whether* to short-circuit, not *what* gets printed.
