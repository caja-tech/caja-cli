# Conformance suite

Small Caja programs with the exact result each one must have. Every backend must pass them, so they define what "the same behaviour" means while the [Caja runtime](../docs/runtime/PLAN.md) replaces the Go backend.

```
go test ./conformance
go test ./conformance -run 'TestGoBackend/numbers'
go test ./conformance -run 'TestILBackend/programs/numbers'
```

## Files

| File | Contents |
|---|---|
| `name.caja` | The program |
| `name.stdout` | Exactly what it prints. Missing means nothing |
| `name.trap` | The program must fail, and each line here must appear on standard error |
| `name.go.stdout`, `name.go.trap` | Used instead for the Go backend, when it behaves differently on purpose |
| `lib/` | Modules that programs import |

## Rules

- **Write expectations by hand from [IL.md](../docs/runtime/IL.md).** Copying what a backend prints only proves that it agrees with itself.
- Add `.go.*` files only for a difference listed in IL.md section 13. When they exist, both of them together replace the shared expectation.
- A program must give the same result every time: no current time, random numbers or network. Tests run in UTC, because the Go backend uses the time zone of the machine.
- What needs the network is tested in `http_test.go`, with servers on this machine.
- `il_pending.txt` lists the programs the IL backend can't compile yet. There are none now, so the file doesn't exist. Until a program leaves it, nothing runs its shared expectation if it also has `.go.*` files.

The IL tests build `caja-rt` with `cargo`, and are skipped if Rust isn't installed.
