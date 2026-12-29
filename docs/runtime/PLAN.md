# Caja runtime: implementation plan

The goal was to replace the Go backend with [Caja IL](IL.md) and a Rust runtime, without ever leaving `develop` in a broken state. All phases are done, except for trying the runtime on Linux, Windows and Intel Macs (phase 7).

## Rules that keep this under control

1. **The Go backend stayed the default until phase 7.** Phase 8 removed it.
2. **All phases are built on `feature/caja-runtime`, one at a time.** Each phase ends with its own commit, and the next one starts only when it is done. The branch is merged into `develop` when we decide to, not after every phase.
3. **A phase is done when its "Done when" list passes**, not when the code is written. The project has no CI yet, so that means running `go test ./...` and, in `runtime/`, `cargo test` and `cargo clippy --all-targets`.
4. **Unsupported features fail clearly.** The IL generator says `not supported yet: time.now (file:line)`. It never emits wrong IL.
5. **The spec changes first.** If the code needs to differ from `IL.md`, update `IL.md` in the same commit.

## Layout

| Path | Contents |
|---|---|
| `internal/pipeline/il/` | Go: IL model, text writer, generator from the analyzed AST |
| `runtime/` | Rust workspace: number, IL reader, verifier, interpreter, built-ins, `caja-rt` binary |
| `conformance/` | `.caja` programs with their expected output, run by both languages' tests |

## Overview

| Phase | Result | Depends on |
|---|---|---|
| 0. Foundations | Tests and tooling we can trust | - |
| 1. First program | `caja start` runs arithmetic and functions | 0 |
| 2. Data | Structs, arrays, maps, nullables, unions | 1 |
| 3. Full language | Closures, generics, memo, modules, reactive | 2 |
| 4. Pure built-ins | `string`, `math`, `array`, `map`, `date`, `cast`, JSON | 3 |
| 5. Concurrency | Scheduler, `async`, streams, joins | 3 |
| 6. Effects | Files, HTTP, limiters; web apps build | 4, 5 |
| 7. Distribution | Single executables, npm; IL becomes the default | 6 |
| 8. Clean-up | Go backend and toolchain download removed | 7 |

## Phase 0: Foundations (done)

- Set up the Rust workspace in `runtime/` with a pinned Rust version.
- Create the conformance suite: each program has an expected output, plus an optional separate one for the Go backend, used only for the differences in IL.md section 13.
- Write conformance programs for the existing language features. 28 of the 49 samples print nothing, so comparing their output would prove nothing.
- Keep number literals exact: the parser stores a `float64`, so the IL generator must use the token's original text.

**Done when** all tests are green, the Go backend passes the suite, and every listed difference has a test.

## Phase 1: First program (done)

- **Go:** IL model and text writer; generator for numbers, strings, booleans, `let`/`const`, assignment, `if`, functions, direct calls, tail calls, interpolation and `log.info`/`warn`/`error`.
- **Rust:** decimal128 numbers, IL reader, verifier, interpreter loop, traps with Caja locations.
- **CLI:** `caja build --backend il` writes `.cajail`; `caja start file.cajail` runs it; `caja run --backend il` does both.
- **Finding the runtime:** `caja` uses the path in `CAJA_RT` if it is set, for development, and otherwise looks for `caja-rt` (`caja-rt.exe` on Windows) next to its own executable, after resolving symbolic links. It never searches `PATH`, where it could pick up another version. If neither exists, or `CAJA_RT` points to nothing, the error names the path it tried.
- **Running it:** `caja start` passes through arguments, standard input, output and error, signals and the exit code.

**The decimal library:** `runtime/caja-rt/src/number.rs` does the arithmetic and all rounding itself, on 128-bit integers with a big-integer fallback. `dashu-float` 0.6.4 only provides `ln` and `exp`, at higher precision. We tried it for everything, and checking against Python's `decimal` found one sum rounded the wrong way, and its `pow` didn't finish on some inputs. `number_vectors.py` repeats that check.

**Pending programs:** `conformance/il_pending.txt` lists the programs the IL backend can't compile yet. A test fails if a listed program starts to compile, so each phase must shorten it. It is gone since phase 5: the backend compiles every program.

**Done when** the matching conformance programs pass, `0.1 + 0.2 == 0.3` with variables, a deep non-tail recursion traps instead of crashing, and random malformed IL never crashes the verifier.

This is the most important checkpoint: every layer exists, and changing the design is still cheap.

## Phase 2: Data (done)

- Structs, arrays, maps, nested `set`, indexing, equality by content, text forms.
- Reference counting, copy-on-write, `move`.
- Nullables and `?.`, unions and `is`, constraints, enums.
- Only `log` prints. A script's returned value or final expression isn't shown.
- The `array` and `map` built-ins that the data programs need: `len`, `push`, `containsKey`, `delete`, `keys`, `values`.

Generic structs, fields that hold a function, and structs as map keys need phase 3.

Watch for: the AST keeps struct fields and map pairs in Go maps, whose order is random. The generator must emit them in source order.

**Done when** the data programs pass, freeing a list a million items long doesn't overflow the stack, random programs give the same result as a model that never shares anything, and a leak check reports nothing.

## Phase 3: Full language (done)

- Closures, cells, recursive closures, function values.
- Generics, memo, named arguments, `|>` and `?>`, trailing blocks, UFCS.
- Imports: linking every module into one file with unique names.
- `active` and `react`.

Structs as map keys and fields that hold a function came with function values. Concurrency is the only part of the language that is left.

**Done when** all non-concurrent language programs pass and the only remaining "not supported" errors are for built-ins and concurrency.

## Phase 4: Pure built-ins (done)

- `string`, `array`, `map`, `math`, `date`, `cast`, `js.raw`, the pure part of `time`, the `http` response helpers, and JSON with exact numbers.
- `time.format` and `time.parse` use the letter patterns in IL.md section 9. The Go backend keeps its own style until it is removed, so their conformance programs run on the IL backend only.
- `string.format` accepts the verbs listed in IL.md section 9. Others are rejected at compile time, or trap if the format isn't a literal.
- One table of built-in signatures, `internal/pipeline/il/builtins.txt`, that Go and Rust both read. Tests compare it with the analyzer and with the runtime, and check that a conformance program calls each built-in.

**Done when** every `native` built-in has conformance tests, including empty input, non-ASCII text and boundary dates.

## Phase 5: Concurrency (done)

Can be done before or alongside phase 4.

- The scheduler: task queue, instruction budget, timers.
- `async`, `await`, `unwrap`, `|>>`, `?>>`, joins, `time.sleep`.
- Failures inside tasks.

**Done when** the concurrency programs pass, 1,000 repeated runs produce identical output, a task in a long loop doesn't starve the others, and 100,000 waiting tasks run without trouble.

## Phase 6: Effects (done)

In three parts, each with its own commit:

1. **Files, clock and export (done):** `doc.write`, `log.export`, `time.now`, `time.since`, `date.today`, `math.rand`. Then `@caja/ui`, `@caja/js` and `@caja/siriguela` must build the `web-app` template.
2. **HTTP (done):** server, routing, static files, middleware, timeouts, client.
3. **Limiters (done):** rate, concurrency and Redis-backed distributed limits.

**Done when** the existing HTTP tests pass against the IL backend, and the `web-app` template produces the same files from both backends apart from the listed differences.

## Phase 7: Distribution (written, but not tried on all systems)

- `caja build` makes one executable from the runtime plus the program's IL. `--emit-il` also writes the `.cajail` file. A web app gets no executable: its files are the result.
- Cross-compiling picks a prebuilt runtime for the target, from the npm package of the same version. It checks the package's checksum, and keeps the runtime in `~/.caja/runtime`.
- npm platform packages ship `caja` and `caja-rt` together. The release workflow builds the runtime on each system, and runs a built program there before it publishes anything.
- Make IL the default. The Go backend stays available as `--backend go` for one release. (Phase 8 came before that release, so no release has the option.)

**Tried:** macOS on Apple silicon, where built programs run, pass `codesign --verify --strict`, and can be signed again.

**Still to try:** the runtime itself on Linux, Windows and Intel Macs, the release workflow, Windows antivirus warnings, and signing with a certificate from Apple or for Windows.

Main risk: macOS on Apple silicon requires signed executables, and adding data to a signed file can invalidate its signature. Try this first, on real machines, before building the rest. Windows signing and antivirus warnings need the same early check.

**Done when** a built program runs on clean macOS, Linux and Windows machines with no Go, Rust or Caja installed, and the changelog lists the differences.

## Phase 8: Clean-up (done)

- Remove the Go transpiler, `internal/toolchain`, `--backend` and `--emit-go`.
- Run the tests of the Go backend on the runtime. They are in `conformance/` now, with its samples.
- Update every `CLAUDE.md` that describes the Go backend.

**Done when** nothing in the repository downloads or runs a Go toolchain on the user's machine.

## Later, not part of this plan

- **Trace mode:** `caja start --trace` shows which source lines and values produced a result. This would help agents use Caja as an oracle, and it can start any time after phase 3.
- Permissions: let users deny effects.
- Record and replay of `sys` results.
- Binary IL, multi-threaded execution, and a JIT.
