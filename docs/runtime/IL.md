# Caja IL, version 1

Status: **draft**, implemented up to phase 6 of [PLAN.md](PLAN.md): the whole language and every built-in.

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
.oracle @main.oracle           ; answers questions, if there are domains
.refuse log 0 12               ; line 12 of file 0 uses log, so it can't

.type struct pricing.Customer { name: String, age: Number }
.type union pricing.Payer = pricing.Customer | pricing.Company
.global @pricing.rate: Number
```

A runtime must refuse a file whose `.il` version it doesn't support.

### Programs in one file

`caja build` copies the runtime for the target and puts the IL in it, as text. The runtime has a slot in its data: the marker `caja program at` with a zero byte, then where the IL starts in the file, and how many bytes it has, as 64-bit numbers that start with the lowest byte. While the first is 0, the file is only the runtime.

On Linux and Windows, the IL goes after the end of the runtime. On macOS it goes at the end of the last segment, and the file gets a new ad-hoc signature, since Apple silicon only runs signed files. All arguments of such a program are its own: they ask a question (see below).

### Questions

A program that uses the package `@caja/domain` can have an oracle: a function that takes a question and returns an answer.

```
.oracle @main.oracle
.refuse log 0 12
.func @main.oracle(%question: String) -> index.Answer
```

With arguments after the file, as in `caja-rt shop.cajail verify Order '{...}'`, the runtime runs the entry, which makes the domains, and then the oracle. Its result must be a struct with exactly the fields `code: Number, text: String, data: String, notes: String?`: the exit code, the answer for people, the same as JSON, and more for people. The notes go to standard error, because the text can be the content of a file. The question is JSON too:

```
{"ask":"verify","name":"Order","data":"{...}","count":1,"seed":1,"isInvalid":false,"breaks":null}
```

`ask` is `describe`, `verify`, `run`, `generate` or `universe`. For the last one, `data` is the text of the file, and the name can be missing. A first argument that begins with `--` is no question, but an option of the program (section 9). The runtime only reads the command line. Everything about domains is in the package, and the compiler writes the oracle, which calls the function `answer` of the package with `@reflection.constants.Domain`.

A question must change nothing. `.refuse` has an effect (section 9), a file and a line: one for each line that the entry or the oracle can reach and that does more than use the clock or random numbers, or prepare something for others, such as a router or tools. If there is any, the runtime names them and doesn't start. While it answers, `mcp.listen` and `http.serve` return at once, and every other `sys` call traps as well.

A rule, an action or a generator is held to that in any program: the compiler refuses one that can reach another `sys` call.

### Names

Symbols are qualified by module: `@pricing.discount`. The compiler gives each module a unique name, because two files may share a base name. Functions with no name of their own are numbered under their parent: `@pricing.discount.fn1`.

A struct can end with hidden fields, as in `.type struct t.A { name: String, hidden notes: [Any] }`. They are fields like any other, but the text form and JSON leave them out. Two values are still only equal if their hidden fields are too.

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

Only `log` prints. A `return` at the top level ends the script; its value, like that of an expression used as a statement, is computed and then dropped. `@main` therefore has the result `Nothing`, and no function may call it.

## 4. Types

| IL type | Meaning |
|---|---|
| `Number` | Decimal number, section 5 |
| `String` | Immutable Unicode text. Length and indexes count code points |
| `Boolean` | `true` or `false` |
| `Date` | Calendar date with no time zone, from year 0 to 9999 |
| `Instant` | Nanosecond point in time, in UTC, in the same years |
| `Duration` | Nanosecond span, up to 10,000 years either way |
| `[T]` | Array |
| `map[K]V` | Map; `K` is `String`, `Number`, or `Any` for a key checked at runtime |
| `T?` | `T` or `nil`; `T??` is the same as `T?`. A nullable map is `(map[K]V)?`, since `map[K]V?` has nullable values |
| `fn(A, B) -> R` | Function value |
| `Task<T>` | Result of `async`. `T` can be `Nothing` |
| `Cell<T>` | Shared variable, section 8. Never visible in Caja source |
| `Active<T>` | Reactive variable, section 11 |
| `Shared<T>` | Shared memory, section 9. Like the two before it, it's never a part of another type |
| `Any` | Any value; carries its real type at runtime |
| `Nothing` | No value; only valid as a return type |
| `pricing.Customer` | Named struct or union |

How Caja types map to these:

- **Generics are erased.** A type parameter becomes `Any`, and the compiler emits `check` where a concrete type comes back out. A function that goes into something generic, or comes out of it, is wrapped if its type doesn't fit: `fn(Number) -> String` isn't an `fn(Any) -> Any`, because it can't take any value. The wrapper has no `.loc`, so the call stack in an error skips it.
- **Enums disappear.** A member becomes a constant, with a comment naming it: `const %p, "padding" ; CSSProperty.Padding`.
- **`Script` disappears.** The compiler validates the text in `js.raw("...")`, which then is a `String` constant.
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
- `math.log(x, base)` is undefined unless both are positive and `base` isn't `1`.
- `math.round` rounds halves **away from zero**, as it does today: `2.5` gives `3`, `-2.5` gives `-3`.
- `math.PI` is `3.141592653589793238462643383279503`; `math.E` is `2.718281828459045235360287471352662`. These and the other constants of `math` compile to `const`, with all 34 digits.

**Literals** are copied from the source text, never through a binary float. A literal with more than 34 significant digits is a compile error.

**Text form:** no trailing zeros and no exponent for magnitudes from 1e-10 up to, but not including, 1e34 (`1000000`, not `1e+06`). Outside that range it is scientific: `1.5e40`.

**Integers:** where an integer is required, such as an array index or a number of days, a fractional value traps.

**From text:** `cast.to` and JSON read `12`, `-0.5` or `1.5e40`. Digits past the 34th are rounded, half to even.

## 6. Values and memory

Caja has value semantics: after `let b = a`, changing `b` never changes `a`. The runtime gets this from **reference counting with copy-on-write**, without a tracing garbage collector.

- `copy`, and every instruction that stores a value or passes it on, shares it and increments its count.
- If that is the register's **last read**, the value is moved out of it instead. The verifier works this out, so nothing in the file says so.
- A write to a value with a count above 1 clones that level first.
- All threads count in the same way, so they can share values without copying them.
- A value is freed as soon as its count reaches zero. Freeing must not recurse on the native stack, or a long linked structure would crash the runtime.

Moving affects speed only: it lets a value with one owner be changed in place. Caja's `move x` therefore needs no instruction. The analyzer makes sure that it is the last use of `x`, and `move a.b` is an ordinary read, which leaves `a` as it was.

**Cycles.** Structs, arrays and maps cannot form cycles, because writes copy. Closures can:

- A function that refers to itself holds a *weak* reference to itself, so ordinary recursion doesn't leak.
- A closure in a `Cell` that it captured would be a cycle, and that memory would stay allocated until the program exits. Caja source can't make one, because a function can't use a variable that changes.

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
| `lt` `le` `gt` `ge` `%d, %a, %b` | Two Numbers or two Strings. Strings are ordered by their Unicode code points, so `"Z"` comes before `"a"`, and an empty one before all others |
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

Call depth is limited only by 1,000,000 frames and 16,000,000 registers (512 MB), counted over all tasks together. Frames live on the heap, so exceeding either is an ordinary trap.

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
- A **missing map key** traps, for every `V`, except as the last step of `set`, which adds it, and in the value of `cast.to` (section 9). See decision D1 in section 13.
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

- Everything a Caja function captures is captured **by value**. The analyzer rejects a function that uses a variable around it that changes, since functions are pure.
- Only the function that the compiler makes for a derived variable (section 11) may need a later value. A variable that it uses and that is reassigned lives in a `Cell`, and only the declaring function writes to that.
- Cell instructions: `cell %d, %a` creates, `cellget %d, %c` reads, `cellset %c, %a` writes. `cell %d` creates one with no value yet, for a function that uses the variable it is assigned to; reading that traps.
- `Cell` and `Active` are types of registers, captures and globals only, never of parameters, results, or parts of another type.
- A function can `call` or `tailcall` itself by name even if it has captures: the new call gets the same ones. Any other function with captures needs a closure and `callv`.
- Top-level variables are globals, so using one is not a capture.
- `self` in a capture list is a weak reference to the closure being created, for recursion: `closure %f, @main.fact [self]`.

## 9. Built-ins

A built-in is `native` or `sys`, and never both. The split is what makes a program checkable: with no `sys`, its result depends only on its inputs.

[`builtins.txt`](../../internal/pipeline/il/builtins.txt) lists each one with its type. The compiler and the runtime both read that file, so they can't disagree. A line with `needs` is a `sys` call. Some need two effects, such as `http.folder`.

| Effect in `.needs` | Calls |
|---|---|
| `log` | `log.info`, `log.warn`, `log.error`, `log.export` |
| `time` | `time.now`, `time.since`, `time.sleep`, `date.today` |
| `rand` | `math.rand` |
| `fs.read` | `http.folder` |
| `fs.write` | `doc.write` |
| `http` | Everything a router, a client or a limiter does, and `mcp.prepare` and `mcp.respond` |
| `redis` | `http.limitSharedRate` |
| `mcp` | `mcp.listen` |
| `shared` | `shared.new`, `shared.read`, `shared.startUpdate`, `shared.endUpdate` |
| `options` | `options.file`, `options.refuse` |
| `program` | `program.fail` |
| `restart` | `restart.kept`, `restart.keep`, `restart.replace`, `restart.tell` |

The verifier rejects a `sys` call whose effect isn't listed in `.needs`. `.needs` can list more than the program uses.

`caja check` shows the effects of a program, and the source lines that have them, without running it. A line counts if the entry function can lead to it through calls and closures, so an unused function of a module doesn't count. What a function of the compiler does, such as the one for `http.listen`, belongs to the line that uses it. A program whose only effects are `log`, `fs.write` and `shared` learns nothing from outside, so its result is the same each time.

`Router`, `Client`, `Limiter`, `Pass` and `Tools` are types of their own, with no fields: only the calls in the sections on HTTP and on tools below use them. Any other value that has a router shares it. `http.Request` and `http.Response` are ordinary structs, which the compiler declares when a program uses them. A program with `.needs http` must declare both, with exactly the fields in the `http` module, since the runtime makes and reads them. The response helpers (`http.ok`, `http.text`, `http.json`, `http.notFound`, `http.badRequest`, `http.serverError`) compile to a `struct` instruction.

A built-in used as a value, as in `let up = string.toUpper`, becomes a function that calls it. That works for the modules whose functions have a type in the compiler: `string`, `array`, `map`, `math` and `http`, but not `date`, `time` or `log`.

### Effects

- `time.now()` never goes back while a program runs, even if somebody changes the clock of the machine. Like every instant, it is in UTC, and so is the day that `date.today()` gives.
- `math.rand()` gives a number from 0 up to 1, without 1, with 18 decimals. The numbers are different in each run, and not meant for passwords or keys.
- `doc.write(path, text)` writes a UTF-8 file, and replaces one that exists. It makes the folders it needs. The path is relative to the folder that the program was started in.
- `log.export(value)` prints a value as JSON, like `http.toJSON`. With `caja run --export data.csv`, or the variable `CAJA_EXPORT_PATH`, it also adds a row to that CSV file: one cell for each element of an array, otherwise a single cell. Cells hold the text form (section 12). The first value replaces an older file. If the program fails later, the rows before that stay.
- A file that can't be written traps.

### Shared memory

`Shared<T>` holds one value that all threads of a server have together. They have the same one and not copies, so reading it takes the same time however large it is.

| Call | Effect |
|---|---|
| `shared.new(%a)` | Give memory with this value |
| `shared.read(%s)` | Give the value as it is now. It never waits for an update |
| `shared.startUpdate(%s)` | Wait until it is this task's turn to change the value, and give the value |
| `shared.endUpdate(%s, %a)` | Put the new value there, and end the turn |

- `shared.update(s, change)` in Caja is a `shared.startUpdate`, a call of `change`, and a `shared.endUpdate`. Its result is the new value.
- **Turns** go to the tasks in the order in which they asked, whatever their thread. So no change gets lost, and no function has to run again because another was faster.
- **Between the two, a task can only compute.** It can ask for the time and random numbers, note something for the next program, and start tasks to help it, but any other `sys` traps. The tasks are held to the same, and so are those that they start. It can only wait for these tasks, and not for one that began before. So nobody waits for a task that waits itself, and two updates can't wait for each other. The compiler already refuses a `change` that names such a function. Only for one that it can't know, such as a parameter, does the program find out while it runs.
- **If the task ends before** `shared.endUpdate`, by a trap, a time limit or because it was cancelled, the value stays as it was, and it is the next one's turn.
- An update makes a new value, and whoever has read the old one keeps that. For a list, only the list itself is copied, and not what is in it: about 1 ms for 100,000 elements.
- In Caja, only a constant at the top level can have this type, and only `shared.read` and `shared.update` can use it. Its value has to be data of a known type: no functions, tasks, routers or `Any`.
- A trace shows it like other built-ins. A recording doesn't mention it, because a replay does the same.

### The end of a program

`program.fail(%reason)` ends the program with exit code 1 and `error: reason`, without a list of calls. That counts for the whole program, also from a task, a stream or a request to a server.

`program.testFiles()` isn't in IL: the compiler puts its value there. That is the number of files with tests that passed before `caja release` built the program, and `nil` otherwise.

### Options of a program

Whoever starts a program can give it files by name, as in `./shop --universe data.json` or `--universe=data.json`.

| Call | Effect |
|---|---|
| `options.file(%name)` | Give the text of the file for `--name`, or `nil` if there is none |
| `options.refuse(%name, %reason)` | End the program with exit code 1 and `error: --universe data.json: reason`, without a list of calls |

- `.option "universe"` declares one. The compiler writes a line for each that the entry can lead to, so in Caja the name has to be a literal text: small letters, digits, and single `-` between them.
- The runtime reads the files before the program runs. An unknown option, a missing file and one that can't be read end it with exit code 2, and the message lists the options that there are.
- A recording has the text of the files, so a replay needs none.
- With `caja run` and `caja listen`, options of the program come after `--`. `caja start` takes them right after the file.

### The next program

With `caja run --watch`, another program takes over when the source changes. This one can leave texts for it:

| Call | Effect |
|---|---|
| `restart.keep(%name, %text)` | Leave a text, after those with the same name |
| `restart.replace(%name, %texts)` | Leave these, instead of all with this name |
| `restart.kept(%name)` | Give the texts that the programs before this one left. What this one leaves isn't among them |
| `restart.tell(%text)` | Write `[watch] text` to standard error |

- They are in the file of `--keep`, an option of the runtime. Without it, `kept` gives an empty array, and the others do nothing.
- A text is there as soon as the call is done, so it doesn't matter how the program ends.
- **Between `shared.startUpdate` and `shared.endUpdate`,** they only count once the shared value changes. If the task ends before that, nothing is left. Only the task with the update can do this, and not those that help it.
- `--keep` doesn't work with `--record` or `--replay`.

### HTTP

| In Caja | In IL |
|---|---|
| `router.get(path, handler)`, and `post`, `put`, `delete`, `patch` | `http.route(%router, "GET", %path, %handler)` |
| `router.static(prefix, folder)` | `http.folder` |
| `router.use(middleware)` | `http.use` |
| `client.get(path)`, `client.post(path, body)` and the others | `http.send(%client, "GET", %path, %body)`, with an empty body where there is none |
| `http.listen(router, port, host, tokenVariable, isPublic, onlyOwnSite)` | A call to `@http.listen`, which the compiler adds. It puts the middleware around each handler, the first one outermost, and passes the result to `http.serve` |
| `http.rateLimiter(perSecond, burst, key)` | A call to `@http.rateLimiter`, which the compiler adds. It makes a limiter with `http.limitRate`, and returns middleware around it |
| `http.concurrencyLimiter(most, key)` | The same with `http.limitConcurrency` |
| `http.distributedRateLimiter(most, seconds, key)` | The same with `http.limitSharedRate` |
| `http.reportErrors(seconds)` | A call to `@http.reportErrors`, which the compiler adds. It returns middleware that calls the handler with `http.attempt` |
| `mcp.handler(tools, instructions, seconds)` | A call to `@mcp.handler`, which the compiler adds. It calls `mcp.prepare` once, and returns a handler that calls `mcp.respond` |

**Serving.** `http.serve` starts the server and parks its task until the server stops. Each request is a task of its own (section 10), so one that waits doesn't hold up the others. The threads that read and write sockets never run Caja code. The variable `CAJA_HTTP_PORT` replaces the port.

**Who can ask.** `http.serve` also gets the address to listen on, the name of a variable, and two switches. In Caja they have default values: `"0.0.0.0"`, `""`, `false` and `false`, which let everybody ask.

- **Address:** an IP address of this machine, or `localhost`. `0.0.0.0` and `::` stand for all addresses, of both kinds.
- **Token:** if the variable holds one, a request needs `Authorization: Bearer` with it, and gets status 401 otherwise. It has at least 16 visible ASCII characters. The program never sees it: only the name of the variable is a value, and the header is removed from the request. If there is a name, but no token, `http.serve` traps for an address that others can reach, unless `isPublic` is `true`.
- **`onlyOwnSite`:** a request whose `Origin` isn't the server itself gets status 403. So does one whose `Host` isn't this machine, if the server is local and has no token, because a website can have a name that leads to this machine.

These checks only need the headers, so they come before the body is read, and before any route or middleware. The body of a refusal is `{"error": "..."}`.

**Threads.** A server answers requests on several threads: as many as the machine runs at the same time, or as `CAJA_THREADS` says, from 1 to 256. A request stays on the thread that began it, which has the fewest open requests at that moment.

- Each thread has the whole program, and a copy of the handlers and of the globals they can reach. Limiters are the exception: all threads count in the same one, exactly.
- Section 10 holds for the tasks of one thread. Between threads there is no order, as there is none between requests.
- `memo` functions keep their results per thread.
- The task that called `http.serve` stays on the first thread, with all others that the program started. A task that a request left behind goes on until the program ends, and its failure counts like any other.
- The first thread answers the requests itself if they could see a difference: when a handler can reach a variable, a task or a router that may change, or starts a server; when a task other than the first one called `http.serve`, and they reach a variable that has no value yet or can get another one; and in a trace, a recording or a replay, which need one order.

- A trap in a handler goes to stderr, and the client gets status 500. The same happens for a status outside 200 to 599, or a header with a line break. The server goes on.
- **`http.attempt(%handler, %request, %seconds)`** calls the handler as a task of its own. If that fails, or takes longer, the result is a response with status 500 and `{"error": "..."}`, with the message that also goes to stderr. A replay has no limit, as it takes another time.
- **Paths:** `:name` stands for one part, `:name*` at the end for all the rest. A path that ends with `/` also matches everything below it, so `/` matches every path. The most specific route wins, whatever the order. Two routes that match the same paths, or overlap without one being more specific, trap in `http.listen`.
- A `GET` route also answers `HEAD`. If a path only has other methods, the answer is 405 with `Allow`; if it has nothing, 404. A path with `//`, `.` or `..`, or that only exists with a `/` at the end, is redirected.
- **Request:** the names of headers are written like `X-Request-Id`, and `Host` is left out. `query` and `headers` have the first value of each name, `queryAll` and `headersAll` have all. Bytes that aren't UTF-8 become `U+FFFD`. `ip` is the address of the connection, or, only if `CAJA_TRUST_PROXY` is set, the first one in `X-Forwarded-For`, or `X-Real-Ip`.
- **Response:** without a `Content-Type`, it is HTML or XML if the body starts like that, otherwise plain text.
- **Folders:** `index.html` stands for its folder. Names that start with a dot give 404, and so does a folder without `index.html`. Single ranges and `If-Modified-Since` work. Middleware doesn't apply. A route for the same path goes first.
- **Limits:** 64 KB of headers, 64 MB of body and 1024 connections at a time; 5 seconds for the headers, 15 for the body, 15 for each 64 KB of the answer, and 60 between requests.
- **Stopping:** on Ctrl+C or `SIGTERM`, a server takes no more connections, and finishes the requests it has. `http.serve` then returns, and the program goes on after `http.listen`. If a request isn't answered after 10 seconds, the program ends with an error instead. A second signal, at least a second after the first, ends it at once, with code 128 plus the signal's number. A program without a server ends at the first signal, as usual.

**Requests.** `http.newClient(url, headers)` traps if the URL isn't `http` or `https`, or a header is invalid. `http.send` parks its task until the answer is there. The result is `nil` if there is no complete answer within 15 seconds, or its certificate isn't valid. Any status is an answer. Up to 10 redirects are followed; a request that goes on to another server doesn't take the client's headers there, since they can hold keys.

**Limiters.** The middleware of a limiter calls `key` with the request, and `http.admit(%limiter, %key)` gives a `Pass`. If `http.refusal(%pass)` isn't `nil`, that is the response, with status 429. Otherwise the handler runs, and `http.finish(%pass, %response)` adds the limiter's headers. Requests with different keys don't affect each other. A limiter used for several routes counts them together.

- `http.limitRate(perSecond, burst)` allows `burst` requests at once, and gives back `perSecond` of them each second, also when that is a fraction. It uses real time.
- `http.limitConcurrency(most)` allows `most` requests to run at the same time. A request makes room when it ends, even with an error.
- `http.limitSharedRate(most, seconds)` allows `most` requests from the first one until that many seconds later. Redis keeps the count, at the `host:port` in `CAJA_REDIS_ADDR`, so several servers can share it. The task is parked until the answer is there. If there is none within 200 milliseconds, or no address, the request may go on, and gets no headers. The key in Redis is `caja:ratelimit:most:seconds:key`.
- **Headers:** `X-RateLimit-Limit`, `X-RateLimit-Remaining` and `X-RateLimit-Reset` (the seconds until all requests are back), or `X-Concurrency-Limit` and `X-Concurrency-Remaining`. A refusal because of a rate also has `Retry-After`, of at least 1 second.
- A rate that isn't more than 0 traps, and so does any other number that isn't whole and at least 1.

### Text, arrays and maps

- Positions count from 0, and characters are code points. A range includes its start and excludes its end.
- `string.charAt` and `string.substring` trap outside of the text. `array.slice` gives an empty array for a range that isn't inside the array.
- `array.tail`, `array.pop` and `array.slice` of a long array don't copy it: the result uses the same memory until one of the two changes. Going through an array with `array.tail` takes a time that grows with its length only.
- `array.head` and `array.last` of an empty array trap. `array.pop` and `array.tail` of one give an empty array.
- `string.split` with an empty separator gives the characters. Without a match, it gives the whole text.
- `string.replace` replaces every match. An empty search matches before each character and at the end.
- `string.toUpper` and `string.toLower` change one character into one, so the length stays the same: `ß`, which would become `SS`, is left as it is.
- `string.trim` removes Unicode white space at both ends.

### string.format

The format holds exactly one part that starts with `%`, which the value replaces. `%%` stands for `%`.

| Part | Value |
|---|---|
| `%s`, `%v` | Any; its text form (section 12) |
| `%d` | A whole number, with all its digits |
| `%f`, `%.2f` | A number with that many decimals, 6 if not given, rounded half to even |
| `%t` | A Boolean |

Between `%` and the letter there can be, in this order: `-` to align left, `+` to show the sign of a positive number, `0` to fill a number with zeros instead of spaces, a width in characters, and for `f` a `.` and the number of decimals. Width and decimals go up to 1000.

Anything else is an **invalid format**: a compile error if the format is a literal, otherwise a trap. A value of the wrong kind traps.

### cast.to

`cast.to(value, fallback)` gives a value of the fallback's type.

| Fallback | Result |
|---|---|
| String | The value's text form |
| Number, Boolean, Date | The value, if it already has that type; otherwise its text form, read as one |
| Any other type | The value, if it already has that type |

In every other case, and for `nil`, the result is the fallback. The same goes for a map key that is missing anywhere in `value`, as in `cast.to(parsed["address"]["city"], "unknown")`: the compiler tests each one with `map.containsKey` before it reads it. Only keys in the call itself count, so after `let city = parsed["city"]` it is too late. An index outside an array still traps, and so does a key of something that isn't a map. Text is read whole, without spaces around it: a Number as in section 5, also with a leading `+`; a Boolean as `true`, `True`, `TRUE`, `t`, `T` or `1`, and likewise for `false`; a Date as `2026-12-28`.

The last row compiles to `is` and `check`, and the others to `cast.to`.

### Reflection

`::Name` gives the shape of a type, and `::name` that of a function. Both are ordinary structs, which the compiler declares when a program uses them:

```
.type struct reflection.Field { name: String, kind: String, id: String, hidden annotations: (fn() -> [Any])? }
.type struct reflection.Shape { name: String, id: String, parts: [String], fields: [reflection.Field], schema: String, read: fn(String) -> reflection.Reading, inside: fn(Any) -> [reflection.Part], hold: fn(Any) -> reflection.Reading, hidden annotations: (fn() -> [Any])? }
.type struct reflection.FunctionShape { name: String, parameters: [reflection.Field], result: String, resultId: String, effects: [String], schema: String, call: fn(String) -> reflection.Reading, callHeld: fn({String: [reflection.Value]}) -> reflection.Reading, hidden annotations: (fn() -> [Any])? }
.type struct reflection.Reading { value: Any, problem: String? }
.type struct reflection.Part { path: String, id: String, json: String, value: reflection.Value }
.type struct reflection.Constant { name: String, kind: String, value: Any, hidden annotations: (fn() -> [Any])? }
.type struct reflection.JSON { text: String }
.type struct reflection.Value { id: String, hidden held: Any }
```

The compiler knows everything in them, so a shape compiles to `const`, `array`, `struct` and `closure` instructions. `schema` is a JSON Schema (2020-12) of the JSON that `http.toJSON` writes for a value of the type, or of an object with the arguments of the function. A parameter with a default value isn't required.

`id` and `resultId` tell types with the same name apart. They are like `kind` and `result`, but with the module in front of each declared name: `[shop.Order]`. `(shop.Order)?` is one that can be `nil`. `parts` has the same for every declared type that a value can have inside, at any depth.

`hold` gives a `reflection.Value`: data together with the `id` of its type, or a problem for something that isn't data, such as a function. `callHeld` calls the function with such values. A parameter that is a list gets all values under its name, and any other needs exactly one. Their `id` has to be that of the parameter, or of its elements.

`inside` gives those values: each value of a declared type inside of one, in the order of the fields. `path` is where it is, such as `.items[1].price`, so that it can go behind a name. `value` can be given to `callHeld`. One value can be there with several types, such as a union and its variant, or a constrained type and the one below it. Keys of a map count, except for structs, of which a map only has the text.

`effects` has the effects of the function (section 9), also through others that it calls. They are known only when all of the code is, so the shape calls a function such as `@shop.total.effects`, which returns them. For a function without effects there is just an empty array.

If a program uses `@caja/domain`, the text of its `@description` is in the schema too, as `description`. The one above a field counts before that of its type.

| Type | Schema |
|---|---|
| Number, String, Boolean | `{"type":"number"}`, and likewise |
| Date | `{"type":"string","format":"date"}` |
| Instant | `{"type":"string","format":"date-time"}` |
| Duration | `{"type":"integer","description":"nanoseconds"}` |
| `T?` | `{"anyOf":[...,{"type":"null"}]}` |
| Array | `{"type":"array","items":...}` |
| Map | `{"type":"object","additionalProperties":...}`, with `propertyNames` for the values of an enum |
| Struct | An object with its name as `title`, all fields in `required`, and no others allowed |
| Enum | A string with its values |
| Union | `anyOf` with its variants |
| Constrained type | Its base type, with its own name as `title`. What the constraint checks is left out |
| `Any`, `reflection.JSON` | `{}` |
| Function, router, client | `{"not":{}}`, which no JSON fits |

Structs are written in place, except for one that can hold another of its own type. That is in `$defs`, and every use refers to it.

`read` turns JSON into a value of the type, and `call` reads the arguments of the function from an object and calls it. A `Reading` has the value, or the problem: what is wrong and where, such as `lines[2].price: expected a Number, got a String`. A function can also return `nil` without a problem.

The compiler writes a function for each type that has to be read, such as `@reflection.reader.shop_Order`. It takes a value of type `Any` and returns a `Reading`. Nothing in it is special: a constraint is a `call` of its predicate, and a type that contains itself is a function that calls itself.

Reading is strict:

- An object has exactly the fields of the struct. One with the type `T?` must be there too, and can be `null`. Only a parameter with a default value can be missing.
- A repeated key is a problem, and so is a number with more than 34 digits.
- A date or an instant must exist, and be written as `http.toJSON` does. A map with numbers as keys must have those as Caja writes them, so `1.0` isn't a key.
- A constraint is checked after everything inside of the value, so its predicate only gets values that fit the base type.
- Exactly one struct of a union must fit.
- `Any` takes everything, as `http.parseJSON` reads it. So does `reflection.JSON`, whose `text` is that value as `http.toJSON` writes it.
- A function, a `Script`, a router and a client can't be read.

These functions use the built-ins of `json`, which a Caja program can't call:

| Built-in | Result |
|---|---|
| `json.problem(text)` | What is wrong with the text, or `nil` |
| `json.parse(text)` | The value in it. Traps if there is a problem |
| `json.fields(value, owner, required, optional)` | Why the value isn't an object with these fields, or `nil` |
| `json.choice(value, name, choices)` | Why the value isn't one of these strings, or `nil` |
| `json.expected(wanted, value)` | `expected a Number, got a String` |
| `json.show(value)` | The value for a message; `an object` or `an array` for those |
| `json.tidy(problem)` | The problem without a `.` or `: ` in front, which is there while it isn't known what contains the value |
| `json.toDate`, `json.toInstant`, `json.toDuration`, `json.toNumber` | The value, or `nil`. The last one is for keys |

`annotations` makes what the `@name(...)` above the item give, in that order. The compiler writes one function for each item, such as `@shop.Order.annotations` or `@shop.Order.total.annotations`, and it is `nil` for an item without any. `reflection.annotation::<Description>(shape)` compiles to a call of `@reflection.annotation.Description`, which runs that function and returns the first value of the wanted type. So an annotation runs each time that a program looks for one, and never otherwise.

The compiler refuses an annotation if its function can reach a `sys` instruction, also when no shape has it. In that case, the function isn't in the IL.

`reflection.constants::<Order>()` compiles to a call of `@reflection.constants.Order`, which returns a `reflection.Constant` for each constant of that type. It reads their globals, so it traps if one of them has no value yet. They are those of the main file and of the files of the project that it imports, module by module. A constant in a package isn't there, nor a `private` one, nor one that only names another.

`http.toJSON` writes a `reflection.JSON` as its text, without quotes. It traps if that isn't JSON, which can only be one that the program made by itself.

### Dates and times

- `date.new` accepts any whole month and day, and counts on from there: month 13 is January of the next year, and day 0 is the last day of the previous month.
- `date.parse` reads `2026-12-28` and traps on anything else, because its result can't be `nil`. `cast.to(text, fallback)` doesn't trap.
- `date.diffDays(start, end)` is positive when `end` is later. `date.weekday` is 0 on Sunday.
- A date or an instant outside the years 0 to 9999, or a duration over 10,000 years, traps.
- **Instants are in UTC**, so a program gives the same result on every machine.
- `time.unix(seconds, nanoseconds)` takes whole numbers. `time.unixSeconds` and `time.unixMilli` round down.
- `time.hours`, `time.minutes`, `time.seconds` and `time.milliseconds` accept fractions, and drop what is below a nanosecond. `time.toMilliseconds` drops the fraction of a millisecond; the others keep theirs.
- `time.parseDuration` reads what the text form shows, such as `1h30m0s`, `-1.5h` or `300ms`, and gives `nil` for anything else. The units are `h`, `m`, `s`, `ms`, `us` or `µs`, and `ns`. `0` needs no unit.

### JSON

`http.toJSON` writes no spaces.

| Value | JSON |
|---|---|
| Number, Boolean, `nil` | The number with all its digits, `true` or `false`, `null` |
| String | A string. `<`, `>`, `&`, U+2028 and U+2029 are escaped, so that it is safe inside an HTML page |
| Array | An array |
| Map, struct | An object, with sorted keys |
| Date | `"2026-12-28"` |
| Instant | `"2026-12-28T13:40:00Z"` |
| Duration | Its nanoseconds, a number |
| Function | Traps |

`http.parseJSON` reads an object, since its result is a `map[String]Any`, and traps on anything else or on invalid JSON. When a key is repeated, the last one counts. `http.tryParseJSON` gives `nil` where the other traps.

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
- `time.parse` still gives `nil` when the pattern is valid but the text doesn't match it, or isn't a real date. Parts the pattern doesn't have are those of year 0, January 1, midnight. A part that appears twice must have the same value both times.
- Month names, weekday names, 12-hour clocks and time zones are not in version 1.

### Tools for agents

`mcp.listen(tools, instructions, timeoutSeconds)` answers agents over [MCP](https://modelcontextprotocol.io), on standard input and output. It parks its task until the input ends and every call has its answer, and then returns.

```
.type struct mcp.Answer { text: String, data: String?, isError: Boolean }
.type struct mcp.Tool { name: String, description: String, schema: String, isReadOnly: Boolean, call: fn(String) -> mcp.Answer }
```

They are ordinary structs. A program with `.needs mcp` must declare both, with exactly these fields, since the runtime reads them. `mcp.tool(shape, description)` is a call to `@mcp.tool`, which the compiler adds. It makes the tool for a `reflection.FunctionShape`: a problem with the arguments becomes an answer with `isError`, a `String` is the text itself, and any other result is JSON. `data` is `{"result": ...}`, and `isReadOnly` says that the function has no effects.

- **Tools:** a name has 1 to 64 ASCII letters, digits, `_` or `-`, and belongs to one tool. `schema` is a JSON Schema with `"type": "object"`. `mcp.listen` traps for anything else. The runtime doesn't check arguments against it: `call` gets them as they came, if they're an object.
- **Calls:** each one is a task, on the threads and by the rules of **Threads** in the section on HTTP. It ends with everything it started when it takes longer than `timeoutSeconds`, from 0.001 to 86400, or when the agent cancels it.
- A trap in a call goes to stderr, and is the answer of that call too. The same happens if `data` isn't a JSON object.
- **Printing:** a program with `.needs mcp` writes everything from `log` to stderr, from its start on. A line on standard output that isn't a message would confuse the agent.
- **Stopping:** the end of the input, Ctrl+C or `SIGTERM`. A signal doesn't wait for calls that still run.
- Only one `mcp.listen` can run at a time. It traps in a recording and a replay, which don't have when a call was cancelled or took too long.

**Over HTTP,** a route answers the same messages. `mcp.prepare(tools, instructions, timeoutSeconds)` checks the tools and gives `Tools`. `mcp.respond(%tools, %list, %request)` answers one `http.Request` with those tools and the same list, and parks its task until every call in it has its answer. It differs in this:

- Each request stands alone, also in the older versions. There are no sessions, and nobody is told about changed tools.
- In the current version, the headers `MCP-Protocol-Version`, `Mcp-Method` and, for a call, `Mcp-Name` must say the same as the body. Otherwise the error is -32020.
- The status is 200 for an answer, also if a tool failed. It is 202 without a body if there is nothing to answer, 400 for a message that can't be read or has the wrong version or headers, and 404 for an unknown method. Older versions get 200 for the last one.
- `log` keeps writing to standard output, since the program doesn't need `mcp`.
- `mcp.prepare` traps in a recording and a replay too.

## 10. Tasks

| Instruction | Effect |
|---|---|
| `spawn %t, @f(%a, ...)`, `spawn %t, %f(%a, ...)` | Start a task that calls the function; gives `Task<T>` |
| `wait %t` | Block until the task finishes |
| `result %d, %t` | Block, then read its value; may be repeated |
| `stream %t, %items, [%f1, safe %f2]` | Start running each element through the stages; gives `Task<[T]>` |

`async expr` compiles to a function that holds the expression, and a `spawn`. The whole expression runs in the task, including its arguments. The variables of the same file that it reads are passed to the function, so they have the value they had at `async`, whatever changes later. A function it calls still sees the current value of the variables that function uses. `await a & b` is one `wait` per task, and `unwrap` is `result`.

`Task<Nothing>` is the type of a task without a result: it only works with `wait`. A memo function can't be spawned, and as a stage it doesn't keep its results, so the compiler wraps it in a function that calls it.

**Scheduling** is as on one thread, with a fixed order:

- Ready tasks sit in a first-in, first-out queue. `spawn` adds the new task at the back and the current task continues.
- A task gives up its turn when it blocks, or after 10,000 jumps and calls, and then goes to the back of the queue. Every loop contains a jump or a call, so no task can keep the others waiting.
- When a task finishes, the ones that wait for it join the queue in the order they began to wait.
- `time.sleep` parks only its own task. A duration of zero or less doesn't wait at all.

**Sleeping tasks** wake in the order of their deadlines, then in the order they went to sleep. The deadlines are on a clock of the program's own, or small differences in speed would change the order between runs. That clock counts 10 nanoseconds for each jump and call, and goes straight to the next deadline when no task is ready. The task still waits in real time: it never wakes before its duration has passed, but it can wake later while others are busy.

With the same inputs and the same `sys` results, the interleaving is therefore always the same. The order in which network replies arrive is outside this guarantee.

**Threads.** Other threads may compute for a task, but nothing a program does or shows depends on that. `CAJA_THREADS` says how many there are in all; without it, as many as the machine runs at the same time.

- Every task starts on the first thread. If it is still running when its turn ends, a helper can go on with a copy of it, while the others have their turns. The task keeps its place in the queue, and takes over what the helper did one turn at a time.
- That is only for tasks that just compute: the calls they are in, and all functions these can reach, use no `sys`, tasks, streams, `memo` functions or reactive variables, and only globals that get their value once. The task must also be cheap to copy, compared to the time it has already had.
- If a helper meets an error, or a result that a copy can't stand for, such as a closure that holds values, the first thread does the work again.
- A trace, a recording and a replay use one thread.

**Streams** run each stage as tasks of their own. A stage handles one element at a time and holds its result until the next stage takes it, so the output order equals the input order, and different stages can work at the same time. When several stages can start, the last one goes first. A `safe` stage drops `nil` elements.

`xs |>> f |>> g(10)` compiles to a `stream` and a `result`. A stage with more arguments becomes a function that takes the element and captures the variables that the arguments use, with the value they have at the start. A join stage (`(f & g) |>> h`) is a function that spawns one task per branch.

**Failures.** A trap inside a task is stored in it, and raised again by `wait` and `result`. The error then lists the calls of the task, followed by those of the task that waited. If a stage fails, the other stages of its stream stop, and the stream has failed. When `@main` returns, unfinished tasks are dropped. If a task failed and nobody waited for it, the program reports the first such error and exits with code 1. If every task waits for another, the program traps.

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

The conformance suite fixes the wording of each message: `division by zero`, `number too large`, `result is undefined`, `too many nested calls`, `index out of range: 3 of 2 items`, `index must be a whole number`, `key not found: "zzz"`, `value is nil`, `expected T, found ...`, `a variable is read before it has a value`, `the array is empty`, `expected a whole number, found ...`, `invalid date pattern ...`, `invalid date ...`, `date out of range`, `duration out of range`, `invalid format ...`, `invalid JSON ...`, `a function has no JSON form`, `a task has no JSON form`, `too many tasks`, `every task is waiting for another`, `cannot write '...': ...`.

The verifier reports the IL line instead, because its errors mean a compiler bug or a hand-edited file.

The text form used by `text` and `log.*`:

| Value | Form |
|---|---|
| Number | Section 5 |
| String | As is, without quotes |
| Array | `[1, 2]` |
| Map | `{a: 1, b: 2}`, sorted keys |
| Struct | `Customer { name: Ana, age: 20 }`: declared field order and spelling |
| Date | `2026-12-28` |
| Instant | `2026-12-28 13:40:00`, and a fraction if there is one: `2026-12-28 13:40:00.5` |
| Duration | `1h30m0s`, `1.5s`, `250ms`, `10µs`, `1ns`, `0s` |
| Function | `fn pricing.discount`, its name in the IL |
| Task | `task` |
| Nothing there | `nil` |

## 13. Decisions

- **D1. A missing map key traps.** For `m["zzz"]` on `map[String]Number`, a default such as `0` could hide a mistake as a plausible answer, which is the last thing an oracle should do. Programs that need a default must check with `map.containsKey` first, or give a fallback with `cast.to`.
- **D2. Date patterns use letters.** `time.format` and `time.parse` use patterns such as `YYYY-MM-DD` (section 9), which nobody can mistake for a real date.

## 14. What the verifier checks

Before anything runs:

1. The version is supported, and every name, label and type resolves.
2. Every operand has the type its instruction needs. `T` is accepted where `T?`, `Any` or a union containing `T` is expected, also inside arrays and maps; the reverse needs `check`.
3. Every register is assigned before it is read, on every path.
4. Calls match the target's parameters, captures and return type.
5. No path runs off the end of a function.
6. Every `native` and `sys` name is in `builtins.txt`, is used with the right instruction, and is covered by `.needs`.

A verified program can still trap, but it can never crash the runtime or read invalid memory.

## 15. Traces

With `--trace`, the runtime writes down what a program does: one event on each line, in the order in which they happen. It goes to standard error, or to the file in `--trace-file`, and never changes the output or the exit code.

```
pricing.caja:5     call pricing.discount(age = 70, total = 150)
pricing.caja:2       age >= 65 is true
pricing.caja:2       return 30  # total * 0.2
pricing.caja:5     log.info("discount", 30)
```

First comes the Caja location, in a column as wide as the longest file name and seven more. Then comes `task 2: ` if a task does it, two spaces for each call that is still running (up to 20), and the event:

| Event | Text | When |
|---|---|---|
| `call` | `call f(a = 1)` | Before the first instruction of a function |
| `tailcall` | `call again f(a = 1)` | The same for `tailcall`, which replaces the running call |
| `start` | `start task 2: f(a = 1)` | A task begins: with `async`, for each stage of a stream and element, or for a request |
| `return` | `return 30  # total * 0.2` | A function ends |
| | `return 30  # kept from an earlier call` | A `memo` function didn't have to run |
| `branch` | `age >= 65 is true` | A condition decides what runs next, also in `and`, `or` and `?>` |
| `assign` | `x = 3  # a + b` | A variable, or a part of one, gets a value. For an `active` one, also when it is updated |
| `builtin` | `log.info("a", 3)`, `array.len([1]) gives 1` | After a built-in ends. If the task has to wait for the result, once before and once after, with `...` for the arguments |
| `error` | `error: division by zero` | A task fails |

After `#` is the expression that gave the value, put together from the instructions. It is left out if it says nothing new. `...` stands for a part that has several possible origins.

Values are written as in section 12, but strings have quotes and escapes as in JSON, also inside other values. Values and expressions longer than 200 bytes are cut and end with `...`.

- Functions made by the compiler, which have no `.loc`, and registers with a number for a name are left out. A name such as `x.2`, for the second variable called `x`, is written as `x`.
- `--trace=json` writes a JSON object on each line. `event` is the name in the table. `in`, `file`, `line`, `task` (0 for the program itself) and `depth` say where. The others are `function`, `arguments`, `started` (the new task), `value`, `from`, `kept`, `condition`, `result`, `variable` and `message`. Values are strings in the form above, so numbers stay exact.
- `--trace-only=<name>` keeps what happens in the functions with that name, and calls of them. The module can be left out: `discount` or `pricing.discount`.
- After 10,000 events the trace ends with `The trace stops here, after 10000 events. --trace-limit allows more.`, or `{"event":"cut","after":10000}`. The program goes on. `--trace-limit=<count>` changes the number.

### Explanations

`--explain` and `--explain=json` write, for each call of a `log` built-in and for each failure, only the events that led to it:

```
pricing.caja:5     log.info("discount", 30)  because
  pricing.caja:5     call pricing.discount(age = 70, total = 150)
  pricing.caja:2       age >= 65 is true
  pricing.caja:2       return 30  # total * 0.2
```

The events are in the order in which they happened. If there are more than 100, only the last 100 are shown, after a line such as `  ... 20 earlier events`. A value without causes, such as a constant, has no `because`. In JSON, the event has two more members: `left_out`, a count, and `because`, a list of events.

An event has these causes, and all of theirs:

- What gave the values that it uses. A result comes from its `return`, a parameter from the argument, and a variable from its last `assign`.
- The last decision that it depends on. A `branch` matters until its two ways meet again. After that, it still matters for each variable that one of the ways could have changed, **even if the other way was taken**.
- The `call` or `start` of the function it happens in.

An array, map or struct counts as one value: reading one element leads to what gave the whole, and to every later change of any part of it. The result of a stream leads to its elements and to the result of its last stage for each of them. A result that a `memo` function kept leads to the call that computed it.

A failure uses the values that the failed instruction reads. A task that fails because it waited for another isn't explained a second time.

`--trace-only` leaves out events, but not what led to them. The events to remember are limited to 200,000, or to `--trace-limit`. After that, nothing more is explained, and a line says so.

A trace or an explanation shows the values the program handles, **including passwords and personal data**. Treat it like the data itself.

## 16. Recordings

`--record=<path>` keeps everything that a program learns from outside, and `--replay=<path>` runs it again with that. A replay takes nothing from outside and changes nothing there: it reads no clock, writes no file, opens no port, sends no request and doesn't wait. It only prints what the program logs, and the trace if there is one.

A recording has a JSON object on each line. The first one names the form of the file, the version of the runtime, and a hash of the program:

```
{"caja_recording":1,"runtime":"1.4.0","program":"6504fb7f15e51c2c"}
{"call":"math.rand","place":"p.caja:8","arguments":[],"result":"0.486636848632881075"}
{"call":"log.info","place":"p.caja:16","arguments":["a","0.486636848632881075"]}
{"event":"end"}
```

- **Questions** have an answer from outside: `time.now`, `time.since`, `date.today`, `math.rand`, `http.send`, `http.serve`, and `http.admit` of a limiter that counts requests over time. `result` is what the call gave. `error` is there instead if it failed. If the answer comes later, `id` says which event has it.
- **Actions** have no answer: `log.*`, `doc.write` and `time.sleep`.
- A call that is a part of answering a request has its number in `request`. Requests count from 1.
- **Events** are `request`, `response`, `answer` (without a response if there was none), `decision` (of a shared limiter), `stopped` (a server), `wait` (how long no task could run) and `end`, with the `error` that ended the program. `look` counts how often the program had looked for events. That says exactly when something arrived.
- The other `sys` calls, such as `http.route`, only build something inside of the program, so they aren't recorded.

Each line is written at once. If the program is killed, everything until then can be replayed.

**Differences.** A program that hasn't changed does exactly the same again. After a change, or with another version of the runtime, only the order counts: of the requests, and of the calls that belong to the same one. Something arrives when the program has nothing else to do, or asks a question that came later. Then:

- If it asks another question than the recorded one, or with other arguments, the replay stops and shows both. The answer would be to something else.
- If it does something else, answers a request in another way, or ends in another way, that goes to standard error, and the replay goes on. Of `log`, `doc` and `time`, only the first difference of each is shown, for the program itself and for each request.

A replay ends with exit code 3 if anything was different, and otherwise like the program: 0, or 1 for a trap. Code 3 also says that a recording couldn't be written completely.

**What a recording doesn't have:** files that `router.static` sends, because the program never sees them, and the headers of `http.newClient`, because they often hold keys. It does have the text of requests, responses, files and logs, **including passwords and personal data**. On macOS and Linux, only its owner can read the file.
