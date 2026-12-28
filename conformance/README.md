# Conformance suite

Small Caja programs with the exact result each one must have. Every backend must pass them, so they define what "the same behaviour" means while the [Caja runtime](../docs/runtime/PLAN.md) replaces the Go backend.

```
go test ./conformance
go test ./conformance -run 'TestGoBackend/numbers'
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
- A program must give the same result every time: no current time, random numbers or network.
- Until the IL backend exists, nothing runs the shared expectation of a program that also has `.go.*` files.
