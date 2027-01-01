# Caja CLI

A command-line toolchain for the Caja language: parses/analyzes `.caja` scripts and compiles them to a readable intermediate language (IL), which the Caja runtime runs. Distributed as `@caja/cli` via npm.

This file is a map into the per-package `CLAUDE.md` files that document *why* each package exists, *how* it works, and *how* it fits with the rest of the system. Read the linked file for the package you're actually touching — this file only covers the shape of the whole system.

## The core pipeline

```
lexer → parser → ast (shared vocabulary) → analyzer → il → caja-rt (the runtime)
```

- **[internal/pipeline/lexer](internal/pipeline/lexer/CLAUDE.md)** — source text → token stream.
- **[internal/pipeline/parser](internal/pipeline/parser/CLAUDE.md)** — tokens → AST (Pratt parser; desugars pipe operators here).
- **[internal/pipeline/ast](internal/pipeline/ast/CLAUDE.md)** — the node types every other stage shares, plus control-flow-shape helpers (`guarantee.go`).
- **[internal/pipeline/analyzer](internal/pipeline/analyzer/CLAUDE.md)** — semantic analysis: scopes, types, purity, move semantics, import resolution.
  - **[internal/pipeline/analyzer/symbol](internal/pipeline/analyzer/symbol/CLAUDE.md)** — the type/symbol hierarchy the analyzer produces and the IL generator reads.
- **[internal/pipeline/il](internal/pipeline/il/generate.go)** — generates IL from the analyzed AST. [docs/runtime/IL.md](docs/runtime/IL.md) specifies the language, and `builtins.txt` is the one list of built-ins, which the runtime reads too.
  `shape.go` makes the value of `::name`, with its JSON Schema, and `reader.go` the functions that read JSON for it. `annotation.go` makes the functions behind `@name(...)`, and checks that they are pure. `effects.go` finds what a program touches outside of itself, for `caja check`. `constants.go` finds the constants of a type, for `reflection.constants`. `inside.go` makes the functions that find the parts of a value, for `inside` of a shape. `shared.go` compiles `shared.update`, and checks that its function only computes. `options.go` finds the options that a program can be started with, and `held.go` makes the functions that call others with `reflection.Value`s. `oracle.go` writes the function that answers questions about the domains of a program, and refuses rules, laws and actions with effects.
- **[runtime](runtime)** — `caja-rt`, in Rust: reads, verifies and runs IL.

Two cross-cutting support packages sit underneath/beside that chain:

- **[internal/pipeline/environment](internal/pipeline/environment/CLAUDE.md)** — the `ObjectType` tags for types, and the record of the modules a program imports.
- **[internal/pipeline/modules](internal/pipeline/modules/CLAUDE.md)** — resolves and loads imported `.caja` files (Node-style resolution), used by the analyzer during import handling.

## What consumes the pipeline

- **[internal/script](internal/script/CLAUDE.md)** — the orchestration facade (`ParseWithDir`) that runs lexer→parser→analyzer in one call. Used by the CLI's `run` and `build` commands.
- **[internal/lsp](internal/lsp/CLAUDE.md)** — the Language Server Protocol implementation. Re-implements the parse+analyze sequence itself (rather than calling `internal/script`) because it needs cancellable, per-keystroke re-analysis. Powers the VS Code extension.
  - **[internal/lsp/posmap](internal/lsp/posmap/CLAUDE.md)** — the one place Caja's byte-based source coordinates become LSP's UTF-16 positions.
- **[internal/watch](internal/watch/watch.go)** — notices when a program's main file or an imported module changes, for `--watch`.
- **[internal/file](internal/file/CLAUDE.md)** — the `.caja` extension / `main.caja` naming constants, shared across the CLI and modules.
- **[internal/project](internal/project/CLAUDE.md)** — reads/writes `cajaproj.yml`, the manifest a `caja init`-scaffolded project (web-app, http-api) declares its type in, letting `build`/`run`/`serve`/`listen` auto-discover the entry file and branch behavior by type.
- **[internal/text](internal/text/CLAUDE.md)** — trivial substring helper; test-only, not load-bearing production code.

## The Caja runtime

Programs run on a runtime written in Rust, so users need no other tools. Read [docs/runtime/PLAN.md](docs/runtime/PLAN.md) for the phases, [docs/runtime/PLAN-2.md](docs/runtime/PLAN-2.md) for what comes next, and [docs/runtime/IL.md](docs/runtime/IL.md) for the language it runs.

- **[internal/ilruntime](internal/ilruntime/ilruntime.go)** — finds `caja-rt` (`CAJA_RT`, or next to `caja`) and runs it, for `start`, `run`, `build`, `serve` and `listen`. For `build --os/--arch` it downloads the runtime for another system from npm.
- **[internal/bundle](internal/bundle/bundle.go)** — puts a program's IL into a copy of `caja-rt`, which makes the executable that `caja build` writes. Signs it again on macOS.
- **[runtime](runtime)** — the Rust workspace: reader, verifier and interpreter. Run `cargo test` from inside it. `fuse.rs` joins instructions while loading, to run faster. `items.rs` lets a part of an array use the memory of the whole. `trace.rs` writes the events of `--trace`, `explain.rs` finds the causes for `--explain`, `recording.rs` has `--record` and `--replay`, `workers.rs` the threads of a server, and `errands.rs` those that compute for tasks. `jobs.rs` ends a task and everything it started, after a time limit or when it is cancelled. `restart.rs` has what a program leaves for the next one with `--watch`. `memory.rs` has the memory that threads share, and whose turn it is to change it. `ask.rs` reads a question from the command line and prints the answer, `mcp.rs` has the protocol for agents, for `mcp.listen` and `mcp.handler`, and `http/guard.rs` decides who may ask a server.
- **[domain](domain/README.md)** — the npm package `@caja/domain`, written in Caja: what a domain is, how questions are answered, the tools of `exposeMCP`, the routes of `exposeHTTP`, and the universe that both keep in memory. `il/oracle.go` relies on its `Domain`, `answer`, `rule`, `law`, `action`, `generator` and `description`; change both together, with the version in both.
- **[collections](collections/README.md)** — the npm package `@caja/collections`, in ordinary Caja: sets, dictionaries, stacks, queues and functions for lists. Its tests are the programs in `collections/tests`, which `conformance/collections_test.go` runs. It will move to a repository of its own, so nothing here may depend on it.
- **[test](test/README.md)** — the npm package `@caja/test`, in ordinary Caja: checks for programs. `caja test` runs them without knowing it. Its own tests are in `test/tests`, and `conformance/test_library_test.go` runs those. [docs/test/DESIGN.md](docs/test/DESIGN.md) says why it is as it is. It will move to a repository of its own too.
- **[benchmarks](benchmarks/main.go)** — `go run ./benchmarks` measures the speed of the runtime, and compares it with another one.
- **[conformance](conformance/README.md)** — programs with hand-written expected results, and all other tests that run whole programs.

## The composition root and the client

- **[cmd/cli](cmd/cli/CLAUDE.md)** — the Cobra-based `caja` binary: `init`, `run`, `test`, `ask`, `check`, `build`, `release`, `serve`, `listen`, `lsp` subcommands, wiring together everything above.
- **[editors](editors/CLAUDE.md)** — the VS Code extension (TypeScript, not Go). Talks to `internal/lsp` indirectly by spawning `caja lsp` as a subprocess over stdio.

## Orienting yourself

- If you're changing language syntax: start at `parser`, check `ast` for the node shape, then `analyzer` for semantics, then `il` for the code it becomes. A new instruction or built-in also needs `docs/runtime/IL.md` and `runtime`.
- If you're changing IDE behavior: start at `lsp`; it has its own parse/analyze path independent of `internal/script`.
- If you're changing CLI UX: start at `cmd/cli`; the actual work is delegated to `internal/script` or `internal/ilruntime`.
- After an implementation's own tests pass, run `/refine` to run the refactor-then-test loop (`.claude/agents/refactor-agent.md` + `.claude/agents/test-agent.md`) before considering the change done.
