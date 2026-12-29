# Caja runtime: the next features

This continues [PLAN.md](PLAN.md), whose phases 0 to 8 are implemented. It covers trace mode, permissions, record and replay, multi-threading, binary IL and a JIT. The rules of the first plan still apply: one phase at a time, each with its own commit, `IL.md` changes in the same commit, and a phase is done when its "Done when" list passes.

**Status:** phase 9 is implemented. The rest is proposed.

## Overview

| Phase | Result | Depends on | Size |
|---|---|---|---|
| 9. Trace mode | See which lines and values produced a result | - | Large |
| 10. Permissions | The user decides what a program may touch | - | Small |
| 11. Record and replay | Repeat a run exactly, without the outside world | 10 | Medium |
| 12. A faster interpreter | Benchmarks, and the cheap improvements | - | Medium |
| 13. Multi-threading | Servers and pure tasks use every core | 11, 12 | Large |
| 14. Binary IL | Only if loading is slow (see the numbers) | 12 | Small |
| 15. JIT | Only if phase 12 isn't enough | 12 | Very large |

The first three make Caja a better oracle, which is its purpose. The rest is about speed. Phase 12 wasn't on the list of features, but the measurements below say it should come before a JIT.

## What we measured

On an Apple silicon Mac, with the release build of `caja-rt` from phase 8. Times are the best of 5 runs, including the start of the process.

| Program | Time |
|---|---|
| One `log.info` | 4.1 ms |
| Imports `@caja/ui` and `@caja/siriguela`: 8,272 lines, 195 KB of IL | 8.6 ms |
| `fib(30)`, about 1.3 million calls | 257 ms |
| A tail-recursive sum, 10 million rounds | 1,088 ms |

Where the time goes, from about one second of samples of each program:

| | `fib` | Sum |
|---|---|---|
| `Number` arithmetic | 22% | 45% |
| Copying and dropping values | 38% | 34% |
| Choosing and running instructions, calls | 40% | 21% |

- **Binary IL can save about 4 ms** on a large program, and less in practice, since a binary file has to be verified too.
- **A JIT mostly removes the last row.** If that row cost nothing, `fib` would be 1.7 times as fast and the sum 1.3 times. More than that takes better numbers and values, which the interpreter can have too.

These are two small programs, not a benchmark suite. Phase 12 starts with one.

## Phase 9: Trace mode

`caja run --trace` shows what a program does, and `caja run --explain` answers "why is this the result?". For a program such as

```
let discount = fn(age: Number, total: Number) -> Number {
	if (age >= 65) { return total * 0.2 }
	return 0
}
log.info("discount", discount(70, 150))
```

`--explain` shows:

```
pricing.caja:5     log.info("discount", 30)  because
  pricing.caja:5     call pricing.discount(age = 70, total = 150)
  pricing.caja:2       age >= 65 is true
  pricing.caja:2       return 30  # total * 0.2
```

**Part 1: events.** Implemented, see section 15 of [IL.md](IL.md). `--trace` writes what happened, in order: calls with arguments, values given to variables, branches taken, results, built-ins, and which task did it.

- The loader keeps the names of registers, which the compact program drops today.
- The interpreter gets a tracing version of its loop from the same source, chosen when the program starts. A normal run must not become slower.
- Compiler-made functions and numbered registers are left out, as in error traces.
- `--trace=json` writes one JSON object per line for agents. The trace goes to standard error or, with `--trace-file`, to a file, so it never mixes with the program's output.
- Limits: a maximum number of events, long values cut short, and `--trace-only <function>`. A trace that was cut says so.

**Part 2: explain.** Implemented, see section 15 as well. `--explain` shows only what led to each logged value.

- Each register also remembers the event that gave its value, and each event the ones it used. Going back from a `log.info` gives the answer.
- A branch counts as a cause of what runs inside it. The runtime works that out from the labels of a function.
- Caja helps here: functions are pure and values are never changed behind a variable's back, so there are few hidden causes.
- First version: an array, map or struct counts as one value. An element read from it leads to where the whole was made, or where it was last written.
- For a trap, it explains the values in the instruction that failed.

A trace can show passwords and personal data that the program handles. The documentation must say so.

**Done when** each event kind has a conformance program with a hand-written trace, the same program gives the same trace each time, output and exit code are the same with and without it, the benchmarks don't slow down without it, and `--explain` names the right lines for branches, loops by recursion, streams, `active` variables and a trap.

Main risk: size. A million calls make millions of events, and `--explain` has to keep them in memory. Start with a limit and a clear message.

## Phase 10: Permissions

An **effect** is anything a program does or learns outside itself. The IL already lists them: `log`, `time`, `rand`, `fs` and `http`, in `.needs`. Today everything listed is allowed. This phase lets the user refuse:

```
caja run -f rules.caja --allow log
caja run -f site.caja --allow log,fs=dist
caja run -f api.caja --allow log,http=listen:8080,http=api.example.com
```

- `caja check -f rules.caja` prints the effects a program needs, and the lines that use them, without running it. That is useful by itself: a program that only needs `log` gives the same answer every time.
- An effect that isn't allowed at all is refused **before anything runs**, with exit code 2 and the line that needs it. `.needs` makes that possible.
- A path, port or host is only known when the program runs, so breaking such a limit traps.
- `cajaproj.yml` can have a `permissions` list. `--allow` replaces it.
- `caja-rt` enforces it, not `caja`, so `caja start` and built executables have it too. Those read `CAJA_ALLOW`, because all their arguments belong to the program.

To get right:

- **`router.static` reads files, but only needs `http` today.** It must also need `fs`, for reading. Split `fs` into `fs.read` and `fs.write`.
- A path is compared after resolving `..` and symbolic links.
- A redirect must be checked again, since it can lead to another host.
- Redis, for shared limits, is a connection as well.
- All `sys` calls go through one place in the runtime. Phase 11 needs the same place.

This limits Caja programs. It isn't a sandbox against bugs in the runtime itself, and it doesn't limit time or memory.

**Done when** every `sys` call has a test that refuses it, no refused call has an effect, the tests include `..`, symbolic links and redirects, and `caja check` is right for every conformance program.

## Phase 11: Record and replay

`--record` saves everything a program learned from outside. `--replay` runs it again with those answers instead of the real world:

```
caja run -f report.caja --record monday.cajarec
caja run -f report.caja --replay monday.cajarec
```

It makes a run that depends on the time, chance or a network repeatable, for three uses:

- **Debugging:** repeat a failure that happened once, now with `--trace`.
- **Regression tests:** change the program, replay the old run, and see what is different.
- **Evidence:** show later why the program gave an answer.

How it works:

- The file is JSON lines: first the versions of the runtime and the IL, and a hash of the program, then each `sys` call with its arguments and result.
- A replay does nothing outside: no file is written and no request is sent. It still prints what the program logs, and compares it and the written files with the recording.
- If the program asks for something else than the recording has, it stops and shows both, with the line. A changed program can be replayed as long as it asks for the same things.
- `time.sleep` doesn't wait in a replay.
- For a server, the requests come from the recording, and the answers are compared.

To get right:

- **When** something arrived matters too, because it decides which task runs next. The recording needs the count of jumps and calls at that moment, and the time that the scheduler added while it waited (`Scheduler::pass`).
- Limiters read the clock themselves. Their decisions must be recorded.
- Files that `router.static` serves never reach Caja code, so they aren't recorded. The documentation must say so.
- A recording holds bodies and headers, which can be secret. Only the owner may read the file, and the client's own headers are left out.

**Done when** each `sys` call is recorded and replayed, 1,000 replays of a program with tasks, sleeps and requests give identical output, a replay works with every permission refused, and a changed call is reported at the right line.

## Phase 12: A faster interpreter

1. A benchmark suite: calls, arithmetic, strings, arrays, maps, structs, streams, and loading a large program. It prints a comparison with a saved run.
2. Then the improvements that the measurements suggest, each kept only if it helps:
   - A short path for whole numbers that fit in 64 bits. `Number::from_exact` alone was 35% of the sum.
   - Don't drop registers that hold nothing to free.
   - Instructions with a constant operand, and compare-and-branch in one step. These are made while loading, so the IL stays as it is.
   - Link-time optimization in the release build, which sets no options today.

**Done when** the benchmarks are in the repository, all number vectors still match, and the results before and after are in this file.

## Phase 13: Multi-threading

The IL promises that a program runs its tasks in the same order every time (section 10), and that must stay true. Purity makes it possible.

**Part 1: servers.** Each request already is a task of its own. Several threads, each with its own interpreter, can answer them at the same time.

- Values use counters that only one thread may change, so a thread gets copies of the globals and handlers.
- Limiters must be shared between the threads, or each one would count alone.
- `memo` results are kept per thread. Only speed differs.
- The order of requests already depends on the network, so no promise is broken. Recordings must then keep the order of each request instead of the whole program.
- `active` globals, and what the program does after `http.listen`, need a rule. Find out what a handler can see of them first.

**Part 2: pure tasks.** `async` and `|>>` can run on other threads if the function, and everything it calls, needs no effect. The compiler knows that.

- The scheduler still decides the order. It treats the task as if it ran in its place in the queue, with the turns it would have used, and waits for the real result where that turn would end. Logs, errors and sleeping tasks then keep their order.
- Copying values to another thread costs time, so small tasks stay on the first thread. Compare copying with shared counters (`Arc`) in a prototype before choosing.

**Done when** a server handles clearly more requests per second with more cores, limiters stay exact under load, every concurrency program gives the same output with 1, 2 and 8 threads in 1,000 runs, and programs without tasks aren't slower.

Main risk: part 2 is where a mistake would make Caja give different answers. If the prototype can't keep the order, only do part 1.

## Phase 14: Binary IL (maybe)

A compact form of the same program, for faster loading and smaller files.

It costs what the IL was chosen for: a file that people and agents can read. The large program above loads in about 4 ms, so there is little to gain today. **Start it only if** loading takes more than 50 ms in a real program, after making the text reader faster.

If it happens:

- Text stays the reference, and the default for `--emit-il`. Both convert into each other without losing anything, names and lines included.
- `caja il <file>` prints any program as text, also one inside an executable. That command is useful without a binary form.
- Both forms go through the same verifier.

**Done when** every conformance program survives text to binary to text unchanged, damaged files never crash the runtime, and loading is at least twice as fast.

## Phase 15: JIT (maybe)

A JIT turns the functions that run most into machine code while the program runs.

**Start it only if** real programs are still too slow after phase 12, and a prototype makes the call and arithmetic benchmarks at least 3 times as fast as the interpreter of that moment.

- Use Cranelift, a code generator written in Rust, instead of writing one for each processor.
- One function at a time, after many calls. Everything else stays in the interpreter, and so does the whole program with `--trace`.
- Exact numbers, error messages, call lists, and the count of jumps and calls must be the same, because the order of tasks depends on that count.

What it costs:

- `unsafe` code, which the workspace forbids today. A mistake can then read invalid memory, which a verified program can't do now.
- Memory that is both written and run. On macOS, a signed program with the hardened runtime needs a special entitlement for that, and some systems forbid it.
- A larger `caja-rt`, and therefore larger programs from `caja build`.

**Done when** the whole conformance suite and random programs give the same result with the JIT always on, always off and mixed, on each supported processor, and `CAJA_JIT=off` turns it off.

## Decisions to make

| | Question | Recommendation |
|---|---|---|
| D3 | Without `--allow`, may a program do everything? | Yes, as today. An empty list by default is safer, but every script would then need a flag to print |
| D4 | Does `--trace` show everything, or only causes? | Both, as `--trace` and `--explain` |
| D5 | Does a replay accept a changed program? | Yes, if it asks for the same things. That makes it a regression test |
| D6 | Do binary IL and the JIT wait for measurements? | Yes. The numbers above don't justify them |

Before phase 9, or beside it: phase 7 still has to be tried on Linux, Windows and Intel Macs.
