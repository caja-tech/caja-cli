# Conformance suite

Small Caja programs with the exact result each one must have, and the other tests that run whole programs on the Caja runtime.

```
go test ./conformance
go test ./conformance -run 'TestPrograms/numbers'
```

## Files

| File | Contents |
|---|---|
| `name.caja` | The program |
| `name.stdout` | Exactly what it prints. Missing means nothing |
| `name.trap` | The program must fail, and each line here must appear on standard error |
| `name.trace` | Exactly what `--trace` writes. Optional |
| `name.explain` | Exactly what `--explain` writes. Optional |
| `name.effects` | What `caja check` must find, without the lines that log: `time main.caja:3`. Missing means nothing |
| `lib/` | Modules that programs import |
| `samples/` | Larger programs, one folder each, which only have to run or compile. The language server's tests read them too |
| `programs/` | Programs like those people write: prices, the life of an order, an API |
| `programs_test.go` | The API in `programs/lib`, and what the compiler must refuse |
| `samples_test.go` | Runs every sample, except that it only compiles the ones that need a server |
| `fixes_test.go` | One test for each bug in [fixes](../fixes), with the program inside the test |
| `samples_http_test.go`, `http_test.go`, `webapp_test.go` | Servers, clients, web apps and the `@caja/js` package |
| `collections_test.go` | The programs of [@caja/collections](../collections), and how long it takes with many values |
| `threads_test.go` | Servers that answer on several threads |
| `shared_test.go` | Shared memory that all threads of a server change at the same time |
| `test_library_test.go` | [@caja/test](../test), and `program.fail` in tasks and streams |
| `options_test.go` | Files that a program is started with, as in `--data prices.json` |
| `universe_test.go`, `living_universe_test.go` | Checking a file with a universe, and adding to one over MCP and HTTP, by many at once |
| `tasks_test.go` | Random programs with tasks, which must give the same with any number of threads. `CAJA_TASK_PROGRAMS=1000` tries more of them |
| `replay_test.go` | Recordings of servers, and of programs that changed since |

## Rules

- **Write expectations by hand from [IL.md](../docs/runtime/IL.md).** Copying what the runtime prints only proves that it agrees with itself.
- Every program also runs with `--trace` and with `--explain`, which must not change what it does. It is also recorded and replayed, and both runs must have the same trace.
- A program must give the same result every time: no current time, random numbers or network.
- What needs the network is tested in `http_test.go`, with servers on this machine.

The tests build `caja-rt` with `cargo`, and are skipped if Rust isn't installed.
