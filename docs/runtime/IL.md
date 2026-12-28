# Caja IL, version 1

Status: **draft**, implemented up to phase 3 of [PLAN.md](PLAN.md): the whole language except concurrency, and the built-ins `log`, `array.len`, `array.push` and `map.containsKey`, `delete`, `keys` and `values`.

Caja IL is the typed, human-readable intermediate language between the Caja compiler (Go) and the Caja runtime (Rust).

```
.caja → lexer → parser → analyzer → IL generator → .cajail → verifier → interpreter
        └──────────────── Go: caja ─────────────┘            └─── Rust: caja-rt ───┘
```

## 1. Goals

Caja programs are executable specifications that people and agents consult as an oracle. In priority order, the IL must be:

1. **Exact.** The same program and inputs give the same answer on every machine.
2. **Readable.** Names, types and source lines survive, so a result can be traced back to a rule.
3. **Simple to verify.** The runtime rejects malformed IL before running any of it.
4. **Fast enough,** without blocking a JIT later. Typed registers exist partly for that reason.

Not in version 1: a binary encoding, a JIT, multi-threaded execution, separately compiled modules.

## 2. File format

- UTF-8 text, extension `.cajail`, one instruction or directive per line.
- `;` starts a comment that runs to the end of the line. Comments never affect behaviour.
- One file holds the **whole program**: every imported module is linked in by the compiler.
- Directives start with `.`, functions and globals with `@`, registers with `%`.
- Labels are identifiers followed by `:` and are local to their function.

```
.il 1                          ; required first line: format version
.file 0 "pricing.caja"         ; source file table
.needs log                     ; effects the program uses (section 9)
.entry @main                   ; function to run

.type struct pricing.Customer { name: String, age: Number }
.type union pricing.Payer = pricing.Customer | pricing.Company
.global @pricing.rate: Number
```

A runtime must refuse a file whose `.il` version it doesn't support.

### Names

Symbols are qualified by module: `@pricing.discount`. The compiler gives each module a unique name, because two files may share a base name. Functions with no name of their own are numbered under their parent: `@pricing.discount.fn1`.

A register keeps its Caja variable name (`%total`). Temporaries are numbered (`%1`). When an inner block redeclares a name, the compiler adds a numeric suffix (`%total.2`). A field name never starts with a digit, so `%total.2.price` is the field `price` of `%total.2`.

## 3. Functions

```
.func @pricing.discount(%total: Number) -> Number
  .reg %limit: Number
  .reg %big: Boolean
  .reg %factor: Number
  .reg %result: Number
  .loc 0 4
  const %limit, 100
  gt %big, %total, %limit
  brfalse %big, small
  .loc 0 5
  const %factor, 0.9
  mul %result, %total, %factor
  ret %result
small:
  .loc 0 7
  ret %total
.end
```

- Parameters are registers. Every other register is declared with `.reg` and has one fixed type.
- Registers may be assigned more than once; this is not SSA.
- The destination register always comes first.
- `.loc FILE LINE` applies to the instructions after it, until the next `.loc`.
- Every path must end in `ret`, `tailcall`, `trap` or a jump. A `Nothing` function uses `ret` with no operand.
- `.func memo @name(...)` marks a memoized function (section 7).

Top-level statements become `@main`. Those of imported modules come first, each module after the ones it imports. A file is one module however many times, and by whatever path, it is imported. `@main` keeps every top-level variable in a register, and also stores those that a function reads in a `.global`.

 If the script returns a value, or ends with an expression that has one, `@main` returns it and the runtime prints its text form. An early `return` ends the script and gives its result in the same way. `@main` may also end with a plain `ret` on some paths: the script then has no result and nothing is printed. If the values it returns have different types, its result is `Any`. No function may call `@main`.

## 4. Types

| IL type | Meaning |
|---|---|
| `Number` | Decimal number, section 5 |
| `String` | Immutable Unicode text. Length and indexes count code points |
| `Boolean` | `true` or `false` |
| `Date` | Calendar date with no time zone |
| `Instant`, `Duration` | Nanosecond point in time, nanosecond span |
| `Script` | Validated JavaScript; accepted wherever `String` is |
| `[T]` | Array |
| `map[K]V` | Map; `K` is `String`, `Number`, or `Any` for a key checked at runtime |
| `T?` | `T` or `nil`; `T??` is the same as `T?`. A nullable map is `(map[K]V)?`, since `map[K]V?` has nullable values |
| `fn(A, B) -> R` | Function value |
| `Task<T>` | Result of `async` |
| `Cell<T>` | Shared variable, section 8. Never visible in Caja source |
| `Active<T>` | Reactive variable, section 11 |
| `Any` | Any value; carries its real type at runtime |
| `Nothing` | No value; only valid as a return type |
| `pricing.Customer` | Named struct or union |

How Caja types map to these:

- **Generics are erased.** A type parameter becomes `Any`, and the compiler emits `check` where a concrete type comes back out. A function that goes into something generic, or comes out of it, is wrapped if its type doesn't fit: `fn(Number) -> String` isn't an `fn(Any) -> Any`, because it can't take any value. The wrapper has no `.loc`, so the call stack in an error skips it.
- **Enums disappear.** A member becomes a constant, with a comment naming it: `const %p, "padding" ; CSSProperty.Padding`.
- **Type aliases disappear.** Only structs and unions are declared.
- **Constraints become code.** `define Adult constraints Customer with: ...` compiles to a call to the predicate, then either the value or `nil`.
- **Structs used as map keys** are replaced by the `String` that their `key` function returns. The map doesn't keep the struct, so the compiler rejects `map.keys` on one.

## 5. Number

`Number` is an IEEE 754-2008 **decimal128** value, restricted to finite numbers: 34 significant digits, with exponents from -6143 to 6144.

- `add`, `sub` and `mul` are exact whenever the result fits in 34 digits. So `0.1 + 0.2 == 0.3` is `true`.
- Results that don't fit, such as `1 / 3`, are rounded to 34 digits, **half to even**. No finite decimal format can store them exactly.
- There is no NaN, infinity or negative zero. Division by zero, overflow and undefined results such as `sqrt(-1)` **trap**. A result closer to zero than 1e-6143 becomes zero.
- `1.0` and `1` are the same value. They compare equal, print the same and are the same map key.
- `mod` takes the sign of the dividend: `-7 % 3` is `-1`.
- `pow` works for any base with a whole exponent, and for positive bases with any exponent. `0 ^ 0` is `1`; zero to a negative power is a division by zero.
- `pow`, `math.sqrt` and `math.log` return the exact result rounded to 34 digits, half to even.
- `math.round` rounds halves **away from zero**, as it does today: `2.5` gives `3`, `-2.5` gives `-3`.
- `math.PI` is `3.141592653589793238462643383279503`; `math.E` is `2.718281828459045235360287471352662`.

**Literals** are copied from the source text, never through a binary float. A literal with more than 34 significant digits is a compile error.

**Text form:** no trailing zeros and no exponent for magnitudes from 1e-10 up to, but not including, 1e34 (`1000000`, not `1e+06`). Outside that range it is scientific: `1.5e40`.

**Integers:** where an integer is required, such as an array index, a fractional value traps.

## 6. Values and memory

Caja has value semantics: after `let b = a`, changing `b` never changes `a`. The runtime gets this from **reference counting with copy-on-write**, without a tracing garbage collector.

- `copy`, and every instruction that stores a value or passes it on, shares it and increments its count.
- If that is the register's **last read**, the value is moved out of it instead. The verifier works this out, so nothing in the file says so.
- A write to a value with a count above 1 clones that level first.
- A value is freed as soon as its count reaches zero. Freeing must not recurse on the native stack, or a long linked structure would crash the runtime.

Moving affects speed only: it lets a value with one owner be changed in place. Caja's `move x` therefore needs no instruction. The analyzer makes sure that it is the last use of `x`, and `move a.b` is an ordinary read, which leaves `a` as it was.

**Cycles.** Structs, arrays and maps cannot form cycles, because writes copy. Closures can:

- A function that refers to itself holds a *weak* reference to itself, so ordinary recursion doesn't leak.
- Assigning a closure to a variable it captured (`g = h`, where `h` calls `g`) does create a cycle through a `Cell`. Version 1 allows that memory to stay allocated until the program exits.

## 7. Instructions

`%d` is the destination. Operands are registers unless shown otherwise.

### Constants and moves

| Instruction | Effect |
|---|---|
| `const %d, LITERAL` | Number (`-` allowed), `"string"`, `true`, `false`, `nil` or `date"2026-12-28"` |
| `copy %d, %a` | Share |
| `gload %d, @g` / `gstore @g, %a` | Read or write a global. Reading one before it is written traps |

String literals support `\"`, `\\`, `\n`, `\r`, `\t` and `\u{HEX}`.

### Arithmetic, comparison, logic

| Instruction | Operands |
|---|---|
| `add` `sub` `mul` `div` `mod` `pow` `%d, %a, %b` | Number |
| `neg %d, %a` | Number |
| `lt` `le` `gt` `ge` `%d, %a, %b` | Number |
| `eq` `ne` `%d, %a, %b` | Any two values, compared by content |
| `not %d, %a`, `xor %d, %a, %b` | Boolean |
| `text %d, %a` | Text form of any value (section 12) |
| `concat %d, %a, %b, ...` | Two or more strings |

`and` and `or` short-circuit, so they compile to branches. String interpolation compiles to `text` and `concat`.

Functions compare by identity: equal only if they are the same closure value, or the same function without captures.

### Control flow

| Instruction | Effect |
|---|---|
| `jmp LABEL` | Jump |
| `brtrue %c, LABEL` / `brfalse %c, LABEL` | Jump on a Boolean, otherwise continue |
| `brnil %a, LABEL` | Jump if nil |
| `ret` / `ret %a` | Return |
| `trap "message"` | Stop with an error (section 12) |

### Calls

| Instruction | Effect |
|---|---|
| `call %d, @f(%a, ...)` | Call a known function |
| `callv %d, %f(%a, ...)` | Call a function value |
| `tailcall @f(%a, ...)` | Replace the current frame |
| `native %d, string.len(%a)` | Pure built-in: same inputs, same result, no effects |
| `sys %d, time.now()` | Built-in with an outside effect (section 9) |

For a callee that returns `Nothing`, the destination is `_`: `sys _, log.info(%m, %v)`.

Arguments are evaluated left to right, and struct and map literals in source order. Named arguments, pipes (`|>`, `?>`) and `x.f()` calls are resolved by the compiler and leave no trace in the IL.

Call depth is limited only by 1,000,000 frames and 16,000,000 registers in total (512 MB). Frames live on the heap, so exceeding either is an ordinary trap.

The compiler uses `tailcall` only when a function calls itself, because a replaced frame disappears from the call stack that an error shows.

**Memo functions** keep one cache per function. Keys are the full argument values compared by content, not a hash alone, so two different inputs can never share a result. What the function captured is part of the key; for a `Cell`, that is the value it holds at the time of the call. A memo function never uses `tailcall`, because each call has a result to keep.

### Structs, arrays, maps

| Instruction | Effect |
|---|---|
| `struct %d, T { name: %a, age: %b }` | Every field is required |
| `array %d, [%a, %b]` | May be empty |
| `map %d, { %k: %v, ... }` | A later duplicate key wins |
| `get %d, %a.inner.items[%i]` | Read through a path |
| `set %a.inner.items[%i], %v` | Write through a path |

Both take a whole path. For `set`, that way each level is unshared in place. Loading the inner value into a register first would raise its count and force a copy on every write.

- An array index outside `0 .. len-1`, or a fractional one, traps for both `get` and `set`.
- A **missing map key** traps, for every `V`, except as the last step of `set`, which adds it. See decision D1 in section 13.
- A path may start at a register that holds a `Cell<T>`; it then reads or changes the shared value.
- A path may go through a `T?`; it traps if there is a `nil`. For `a?.b`, the compiler tests with `brnil` first.
- `map.keys` and `map.values`, and map printing, use **sorted key order**: numbers by value, strings by code point.

### Types at runtime

| Instruction | Effect |
|---|---|
| `is %d, %a, T` | Boolean: is the value a `T`? |
| `check %d, %a, T` | Same value typed as `T`; traps on a mismatch |

The verifier rejects both if no value of `%a`'s type can be a `T`.

`check` looks inside: every element of an `[Any]` is tested before it becomes a `[Number]`. A register's type is therefore always true, and reading needs no test. Whatever the type of `%a` already guarantees isn't tested again, so going from `[Number]?` to `[Number]` only looks for `nil`. Caja's `animal is Cat`, which yields `Cat?`, compiles to `is`, a branch and `check`.

## 8. Closures

```
closure %f, @pricing.discount.fn1 [%rate, %cell]
```

The target function declares what it captures before its parameters:

```
.func @pricing.discount.fn1 [%rate: Number, %cell: Cell<Number>] (%x: Number) -> Number
```

- A variable that is never reassigned after capture is captured **by value**.
- A variable that is reassigned lives in a `Cell`, because the closure must see the later value. This matches current behaviour.
- The analyzer already forbids a closure from writing to a captured variable, so only the declaring function writes to a cell.
- Cell instructions: `cell %d, %a` creates, `cellget %d, %c` reads, `cellset %c, %a` writes. `cell %d` creates one with no value yet, for a function that uses the variable it is assigned to; reading that traps.
- `Cell` and `Active` are types of registers, captures and globals only, never of parameters, results, or parts of another type.
- A function can `call` or `tailcall` itself by name even if it has captures: the new call gets the same ones. Any other function with captures needs a closure and `callv`.
- Top-level variables are globals, so using one is not a capture.
- `self` in a capture list is a weak reference to the closure being created, for recursion: `closure %f, @main.fact [self]`.

## 9. Built-ins

A built-in is `native` or `sys`, and never both. The split is what makes a program checkable: with no `sys`, its result depends only on its inputs.

| Kind | Members |
|---|---|
| `native` | `string.*`, `array.*`, `map.*`, `cast.to`, `js.raw`; `math.*` except `rand`; `date.*` except `today`; `time.*` except `now`, `since`, `sleep`; JSON conversion and response helpers in `http` |
| `sys` | See below |

| Effect in `.needs` | Calls |
|---|---|
| `log` | `log.info`, `log.warn`, `log.error`, `log.export` |
| `time` | `time.now`, `time.since`, `time.sleep`, `date.today` |
| `rand` | `math.rand` |
| `fs` | `doc.write` |
| `http` | `http.listen`, client requests, rate and concurrency limiters |

The verifier rejects a `sys` call whose effect isn't listed in `.needs`. Version 1 allows every listed effect; a later version can let the user deny some.

Because `Router` and `Client` hold outside state, they are opaque runtime values, not ordinary structs.

### Date patterns

`time.format` and `time.parse` describe a date's text with these parts. They are case-sensitive.

| Part | Meaning | Example |
|---|---|---|
| `YYYY` | Year, 4 digits | `2026` |
| `MM` | Month, 2 digits | `12` |
| `DD` | Day, 2 digits | `28` |
| `HH` | Hour, 00 to 23 | `13` |
| `mm` | Minute, 2 digits | `40` |
| `ss` | Second, 2 digits | `05` |
| `SSS` | Milliseconds, 3 digits | `007` |

- Spaces and punctuation stand for themselves: `DD/MM/YYYY HH:mm`.
- Text in square brackets is copied as is: `YYYY-MM-DD[T]HH:mm:ss`.
- Any other letter, any digit outside brackets, an unclosed bracket, or a pattern with no part is an **invalid pattern** and traps. The message shows the letter style, so an old `2006-01-02` pattern fails clearly instead of printing the same text for every date.
- `time.parse` still gives `nil` when the pattern is valid but the text doesn't match it.
- Month names, weekday names, 12-hour clocks and time zones are not in version 1.

## 10. Tasks

| Instruction | Effect |
|---|---|
| `spawn %t, @f(%a, ...)` | Start a task; gives `Task<T>` |
| `wait %t` | Block until it finishes |
| `result %d, %t` | Block, then read its value; may be repeated |
| `stream %d, %src, [%f1, safe %f2]` | Run each array element through the stages |

`async expr` compiles to a function holding the expression, plus a `spawn`. `await a & b` is one `wait` per task.

**Scheduling** is one thread with a fixed order:

- Ready tasks sit in a first-in, first-out queue. `spawn` adds the new task at the back and the current task continues.
- A task gives up its turn when it blocks, or after 10,000 instructions, and then goes to the back of the queue.
- A `sys` call that must wait parks only its own task.
- Sleeping tasks wake in deadline order, then in the order they went to sleep.

With the same inputs and the same `sys` results, the interleaving is therefore always the same. The order in which network replies arrive is outside this guarantee.

**Streams** give each stage one task and pass one element at a time between neighbours, so output order equals input order. A `safe` stage drops `nil` elements. A join stage (`(f & g) |>> h`) is a stage function that spawns one task per branch.

**Failures.** A trap inside a task is stored in it and raised again by `wait` or `result`. When `@main` returns, unfinished tasks are dropped. If a finished task failed and nobody waited for it, the program reports the error and exits with code 1.

## 11. Reactive variables

| Instruction | Effect |
|---|---|
| `active %d, %a` | Create a source variable |
| `react %d, %f [%x, %y]` | Create a derived variable: `%f` applied to the current values |
| `aget %d, %x` / `aset %x, %a` | Read; write and update everything that depends on it |

`aset` finishes all updates before the next instruction. Each dependent is recomputed **once**, after everything it depends on. When several are ready, the one created first goes first.

The function of a derived variable only takes the `react` arguments. If the call has others, as in `sum(react a, extra)`, the compiler makes a function that captures them, so each update uses their latest value.

## 12. Errors and text

A trap reports the message, the Caja location and the Caja call stack on standard error, and exits with code 1:

```
error: division by zero
    at pricing.discount (pricing.caja:4)
    at main (pricing.caja:12)
```

A stack of more than 21 calls shows the 10 innermost and the 10 outermost. Exit code 2 means that the program never ran: wrong usage, or a missing or invalid file.

The conformance suite fixes the wording of each message: `division by zero`, `number too large`, `result is undefined`, `too many nested calls`, `index out of range`, `index must be a whole number`, `key not found`, `value is nil`, `expected T, found ...`, `a variable is read before it has a value`, `invalid date pattern`.

The verifier reports the IL line instead, because its errors mean a compiler bug or a hand-edited file.

The text form used by `text`, `log.*` and printed results:

| Value | Form |
|---|---|
| Number | Section 5 |
| String | As is, without quotes |
| Array | `[1, 2]` |
| Map | `{a: 1, b: 2}`, sorted keys |
| Struct | `Customer { name: Ana, age: 20 }`: declared field order and spelling |
| Date | `2026-12-28` |
| Instant | `2026-12-28 13:40:00` |
| Duration | `1h30m0s` |
| Function | `fn pricing.discount`, its name in the IL |
| Nothing there | `nil` |

## 13. Differences from the Go backend

Each difference below was checked by running the current backend, except the three marked "from the code". They need a changelog entry when IL becomes the default.

| Case | Go backend today | IL |
|---|---|---|
| `a + b` with `0.1` and `0.2` in variables | `0.30000000000000004` | `0.3` |
| `log.info` of `1000000` | `1e+06` | `1000000` |
| `1 / 3` | `0.3333333333333333` (about 16 digits) | 34 digits |
| The literal `9007199254740993` | `9.007199254740992e+15` | `9007199254740993` |
| `1 / 0` | `+Inf` | Trap |
| `(-8) ^ 0.5` | `NaN` | Trap |
| `return "x"` inside a top-level `if` | Stops and prints nothing | Stops and prints `x` |
| Order in which struct fields and map pairs are evaluated | Changes from build to build | As written |
| `arr[i]` with `i = 1.9` | Element 1 | Trap |
| `p?.x = 5` when `p` is `nil` | Crashes | Does nothing, and doesn't evaluate the value |
| `array.push(move box.items, 2)` | Also changes `box` | Leaves `box` as it was |
| Giving an `Adult?` parameter, result, field or element a plain `Customer` | Doesn't build | Checks the constraint |
| Copying a generic struct that holds a struct, then changing the inner one | Changes both | Changes one |
| A `memo` function inside a function, calling itself | Doesn't build | Works |
| A struct as the key in `map.containsKey` or `map.delete` | Doesn't build | Works |
| `xs[0] = 9` on an `active` array | Doesn't update what depends on it | Updates it, like any other write |
| One file imported by two different paths | Runs twice | Runs once |
| Two different files imported by the same relative path, from different folders | One replaces the other | Compile error |
| Two equal structs or arrays, `==` | `false`; `true` only while they share storage | `true` |
| `m["zzz"]`, key missing, on `map[String]Number` | `0` | Trap |
| `map.keys` of keys 1, 2, 10 | `[1, 10, 2]` | `[1, 2, 10]` |
| Printed struct fields | `Out { Inner: ... }` | `Out { inner: ... }` |
| Printed `Date` (from the code) | `2026-12-28 00:00:00` | `2026-12-28` |
| Date patterns in `time.format` and `time.parse` (from the code) | `2006-01-02` | `YYYY-MM-DD`; the old style traps |
| Memo with arrays or structs (from the code) | 64-bit hash, collisions possible | Compared by content |

### Decisions

- **D1. Missing map keys (decided: trap).** On the Go backend, `m["zzz"]` on `map[String]Number` returns `0`. In an oracle that can hide a mistake as a plausible answer, so the IL traps. Programs that rely on the default must check with `map.containsKey` first.
- **D2. Date patterns (decided: letters).** `time.format` and `time.parse` use `YYYY-MM-DD` patterns (section 9) instead of Go's reference date (`2006-01-02`), which reads like a real date to anyone who doesn't know Go. Existing calls must be updated.

## 14. What the verifier checks

Before anything runs:

1. The version is supported, and every name, label and type resolves.
2. Every operand has the type its instruction needs. `T` is accepted where `T?`, `Any` or a union containing `T` is expected, also inside arrays and maps; the reverse needs `check`.
3. Every register is assigned before it is read, on every path.
4. Calls match the target's parameters, captures and return type.
5. No path runs off the end of a function.
6. Every `native` and `sys` name exists, is used with the right instruction, and is covered by `.needs`.

A verified program can still trap, but it can never crash the runtime or read invalid memory.
