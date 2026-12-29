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
| `lib/` | Modules that programs import |
| `samples/` | Larger programs, one folder each, which the Go tests here run or compile. The language server's tests read them too |
| `language_test.go`, `fixes_test.go` | Programs written inside the test. `fixes_test.go` has one test for each bug in [fixes](../fixes) |
| `samples_http_test.go`, `http_test.go`, `webapp_test.go` | Servers, clients and web apps |

## Rules

- **Write expectations by hand from [IL.md](../docs/runtime/IL.md).** Copying what the runtime prints only proves that it agrees with itself.
- A program must give the same result every time: no current time, random numbers or network.
- What needs the network is tested in `http_test.go`, with servers on this machine.

The tests build `caja-rt` with `cargo`, and are skipped if Rust isn't installed.
