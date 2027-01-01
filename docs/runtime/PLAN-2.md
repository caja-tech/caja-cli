# Caja runtime: the next features

This continues [PLAN.md](PLAN.md), whose phases 0 to 8 are implemented. It covers trace mode, `caja check`, record and replay, multi-threading, binary IL and a JIT. The rules of the first plan still apply: one phase at a time, each with its own commit, `IL.md` changes in the same commit, and a phase is done when its "Done when" list passes.

**Status:** phases 9 to 13 are implemented. The rest is proposed.

## Overview

| Phase | Result | Depends on | Size |
|---|---|---|---|
| 9. Trace mode | See which lines and values produced a result | - | Large |
| 10. `caja check` | See what a program touches, without running it | - | Small |
| 11. Record and replay | Repeat a run exactly, without the outside world | - | Medium |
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

## Phase 10: `caja check`

An **effect** is anything a program does or learns outside itself. The IL already lists them: `log`, `time`, `rand`, `fs` and `http`, in `.needs`.

`caja check -f rules.caja` prints the effects that a program needs, and the lines that use them, without running it. That includes the modules it imports.

- An effect only counts if the program can get to it. An unused function of a package doesn't.
- A program that only needs `log` or `fs.write` depends on nothing outside itself, so it gives the same answer every time. `caja check` says so.
- It makes a review quick, also of a package from npm: a pricing library that needs `http` stands out.
- `--json` writes the same for agents.
- `router.static` reads files, but only needed `http` before this phase. It also needs `fs.read` now, and `doc.write` needs `fs.write`.
- Redis, for shared limits, is a connection as well, so it has an effect of its own.

It reports, and doesn't refuse anything. To run a program that nobody trusts, use a container or another sandbox of the operating system. The documentation must say so.

**Done when** `caja check` lists the right effects and lines for every conformance program, with expectations written by hand.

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
- A replay does nothing outside: no file is written and no request is sent. It still prints what the program logs, and compares it and the written files with the recording. It reports a difference and goes on, because no answer depends on it.
- If the program asks for something else than the recording has, it stops and shows both, with the line. A changed program can be replayed as long as it asks for the same things.
- Exit code 3 means that something was different.
- `time.sleep` doesn't wait in a replay.
- For a server, the requests come from the recording, and the answers are compared.

To get right:

- All `sys` calls must go through one place in the runtime. That is the first step.
- **When** something arrived matters too, because it decides which task runs next. The recording has the count of how often the program had looked for events, and the time that the scheduler added while it waited (`Scheduler::pass`).
- Limiters read the clock themselves. Their decisions must be recorded.
- Files that `router.static` serves never reach Caja code, so they aren't recorded. The documentation must say so.
- A recording holds bodies and headers, which can be secret. Only the owner may read the file, and the client's own headers are left out.

**Done when** each `sys` call is recorded and replayed, 1,000 replays of a program with tasks, sleeps and requests give identical output, a replay touches nothing outside but its own output, and a changed call is reported at the right line.

## Phase 12: A faster interpreter

1. A benchmark suite: calls, arithmetic, strings, arrays, maps, structs, streams, and loading a large program. It prints a comparison with a saved run.
2. Then the improvements that the measurements suggest, each kept only if it helps:
   - A short path for whole numbers that fit in 64 bits. `Number::from_exact` alone was 35% of the sum.
   - Don't drop registers that hold nothing to free.
   - Instructions with a constant operand, and compare-and-branch in one step. These are made while loading, so the IL stays as it is.
   - Link-time optimization in the release build, which sets no options today.

**Done when** the benchmarks are in the repository, all number vectors still match, and the results before and after are in this file.

**Results.** Implemented. `go run ./benchmarks` measures the runtime, and `-against` compares it with another one. This is the processor time of the fastest of 20 runs, on the same Apple silicon Mac:

| Program | Before | After | Change |
|---|---|---|---|
| Arrays | 94.0 ms | 47.5 ms | -49% |
| Calls | 54.6 ms | 42.1 ms | -23% |
| Closures | 64.9 ms | 46.7 ms | -28% |
| Decimals | 116.6 ms | 44.2 ms | -62% |
| Maps | 74.6 ms | 46.2 ms | -38% |
| Streams | 47.3 ms | 39.8 ms | -16% |
| Strings | 171.5 ms | 90.2 ms | -47% |
| Structs | 123.2 ms | 96.3 ms | -22% |
| Whole numbers | 144.0 ms | 65.7 ms | -54% |
| Loading 3,000 functions | 136.2 ms | 118.5 ms | -13% |
| All (geometric mean) | | | -37% |

A runtime compared with itself gives up to 6% for a single program, so smaller differences mean nothing.

What helped:

- Whole numbers below 2^64 have a short path, and dividing by a number below 2^64 no longer needs big integers.
- Registers that hold nothing to free aren't dropped, and a tail call reuses the registers of the running call.
- Built-ins take their arguments from the registers, and texts are put together in one buffer. Both needed memory from the system each time.
- `fuse.rs` joins constants with the instruction that uses them, and comparisons with the jump after them, while loading. A traced program keeps its own instructions.
- Loading uses a faster hash for names, and goes through what instructions read without making lists.

What didn't: link-time optimization. It was measured twice, at +1.2% and -1.7%, which is chance. It makes the file 15% smaller, but a build takes about five times as long, so it's off.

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

**Results.** Both parts are implemented. Sections 9 and 10 of [IL.md](IL.md) have the rules. On a machine with 8 cores:

| | 1 thread | 2 | 4 | 8 |
|---|---|---|---|---|
| Server, 20,000 rounds of a loop per request | 353/s | 673/s | 961/s | 1,243/s |
| Server, a request that does nothing | 22,349/s | 21,795/s | 25,681/s | 23,744/s |
| Eight long tasks and some small ones | 902 ms | 531 ms | 394 ms | 276 ms |

- The clients ran on the same machine, so the server didn't have all cores for itself. A request that does nothing isn't faster: its time goes into the connection, not into Caja. `go run ./benchmarks -server` measures it again.
- The benchmarks of phase 12, which hardly use tasks, take as long as before (-0.8%, which is chance).
- **Copies, not shared counters.** Shared ones would slow down every program. (Since the module `shared`, the counters are shared after all: it costs 2.5%, and threads still get copies of everything else.) A task is copied only after it has used up a turn, so small ones never are.
- **Recordings use one thread** instead of an order per request. That is simpler, and it keeps old recordings valid.
- **`active` variables need no rule.** The compiler doesn't let a handler use one. The runtime checks what handlers can reach all the same.
- **Order.** The concurrency programs gave the same output in 1,000 runs with each of 1, 2 and 8 threads. `tasks_test.go` also makes random programs whose output depends on the order, and compares them. It was tried on runtimes with mistakes made on purpose, and found all four.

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
| D3 | Can the user refuse effects, with `--allow`? | Decided: not now, see below |
| D4 | Does `--trace` show everything, or only causes? | Both, as `--trace` and `--explain` |
| D5 | Does a replay accept a changed program? | Yes, if it asks for the same things. That makes it a regression test |
| D6 | Do binary IL and the JIT wait for measurements? | Yes. The numbers above don't justify them |

## Later, if needed: permissions

An option such as `--allow log,fs=dist,http=api.example.com` would refuse every other effect. It was planned as phase 10 and put off: Caja has few effects and almost no packages by others, few people would turn it on, and a container protects better against a program that nobody trusts. Java and C# removed similar features.

It is worth another look when people run Caja programs or packages that they didn't write. What to remember then:

- An effect that isn't allowed at all can be refused before anything runs, thanks to `.needs`. A path, port or host is only known later, so breaking such a limit traps.
- `caja-rt` has to enforce it, so that `caja start` and built executables have it too.
- Paths are compared after resolving `..` and symbolic links, and each redirect is checked again.

Still open: phase 7 still has to be tried on Linux, Windows and Intel Macs.
