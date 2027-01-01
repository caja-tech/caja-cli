# Domains: implementation plan

This plan builds what [DESIGN.md](DESIGN.md) describes: Caja programs that answer questions about their own rules, from the command line, over MCP and over HTTP.

**Status:** phases 1 to 22 are implemented. Phases 11 to 14 came later, and replace parts of phases 8 and 9. Phases 15 to 20 are for [the universe](DESIGN.md#the-universe), and begin with a library that its laws need.

## Rules

The rules of the [runtime's plan](../runtime/PLAN.md) apply here too:

1. One phase at a time on `feature/mcp-server`, each with its own commit.
2. A phase is done when its "Done when" list passes, with all Go and Rust tests.
3. Changes to `IL.md`, `builtins.txt` and the package's `CLAUDE.md` go in the same commit.
4. Expected results are written by hand. Every new built-in is called by a conformance program.
5. A language feature is only done when the editor knows it too: `internal/lsp` and the VS Code grammar.

## Overview

| Phase | Result | Depends on | Size |
|---|---|---|---|
| 1. Blocks and imports | `rules { ... }`, and `import { domain } from "@caja/domain"` | - | Small |
| 2. Default values | `greeting: String = "Hello"` | - | Medium |
| 3. Shapes | `::BalanceSheet` and `::balances` | - | Medium |
| 4. Strict JSON | Shapes read values, or say what is wrong | 3 | Large |
| 5. Annotations | `@description("...")` | 3 | Medium |
| 6. Watching | `caja run --watch` | - | Small |
| 7. Domains | The library, and four commands in every executable | 1 to 6 | Large |
| 8. MCP | `./accounting mcp` | 7 | Medium |
| 9. HTTP | `./accounting serve` | 8 | Medium |
| 10. Real models | Three complete models, and what they show | 7 to 9 | Medium |
| 11. Stopping a task | A time limit for one task, and cancelling it | - | Medium |
| 12. MCP for any program | The built-in module `mcp` | 11 | Large |
| 13. `exposeMCP` | The designer decides, and `caja run --watch` keeps agents connected | 12 | Medium |
| 14. `exposeHTTP` | The same for HTTP, with `/mcp` | 13 | Large |
| 15. Collections | The library `@caja/collections` | - | Medium |
| 16. Checking a universe | `laws { ... }`, and `caja ask universe data.json` | 14, 15 | Large |
| 17. Shared memory | A value that all threads of a program share | - | Medium |
| 18. A living universe | `add`, and starting a server with a file | 16, 17 | Large |
| 19. Changing the code | `caja run --watch` keeps the universe | 18 | Medium |
| 20. Real universes | The three models with one, and what they show | 18, 19 | Medium |
| 21. Comparing texts | `"Ana" < "Ben"` | - | Small |
| 22. `and` with `or` | Mixing them needs parentheses | - | Small |

Phases 1 to 5 are general language features, useful without domains. Phase 7 is the first one where a program answers a question.

## How the parts fit together

```
./accounting verify ...  ─┐
exposeMCP(finance)       ─┼─→  caja-rt  ─→  the oracle function  ─→  the domain library
exposeHTTP(finance)      ─┘    (Rust)       (made by the compiler)     (Caja)
```

- **The library, in Caja, answers.** It gets a question as text and returns the answer as text, both JSON. So all three ways give the same answers.
- **The compiler connects them.** If a program has constants of the type `Domain` from `@caja/domain`, it adds one function that passes them to the library, and names it in the IL with `.oracle @accounting.oracle`. This is a job of the tools: the parser and the analyzer still know nothing about domains.
- **The runtime carries questions.** It runs the program's top-level code once, then calls that function for each question. Top-level constants are already globals in IL, so the function can read them.

The runtime hands no arguments to programs today, so the commands can't clash with anything. A program without domains behaves as before.

## Phase 1: Blocks and imports

**Blocks.** A lowercase name before `{` becomes a call: `rules { ... }` and `ui.column { ... }`. A name with a capital stays a struct. The parser decides this in `parseBraceInfixExpression`, which already handles both cases.

**Imports.** `import { domain } from "./domain"` fails today, because the import also declares the module's own name, and the two clash. The example in the design would fail like that. The name in the braces should win. `import { other } from "./domain"` still gives access to `domain.other`, as it does now.

**Done when** nested blocks work with and without parentheses, struct literals are unchanged, and the UI packages give the same pages when written without parentheses.

## Phase 2: Default values

- Parameters with a default come last. Giving one before a required parameter is an error.
- A default may use constants, functions and the parameters before it. It's checked against the parameter's type, and worked out at each call that needs it.
- Named arguments may skip parameters with a default.
- A trailing block always goes to the **last** parameter, and those skipped before it get their defaults.
- Defaults belong to the declared function. A function passed around as a value needs all its arguments, because its type doesn't mention them.
- The compiler makes a function for each default and calls it. The IL needs nothing new.

**Done when** there are conformance programs for each rule above, also with generics, UFCS, pipes and `memo`, and the editor shows defaults in signatures.

## Phase 3: Shapes

`::` before a declared name gives its shape. This phase covers everything but reading JSON.

- The built-in module `reflection` has `Shape<T>`, `FunctionShape<R>` and `Field`.
- `::T`, a function without a name, a parameter and a variable are errors, each with a message that says what to do instead.
- A line in a block can start with `::name`. `::<` stays the turbofish.
- **`schema`:** both shapes get a JSON Schema, as text. It describes nested structs, arrays, maps, enums and unions, which a list of fields can't. MCP needs exactly this for a tool's parameters.
- **`result`:** a function's shape gets the name of its result type, so a generator knows which concept it makes.
- Go to definition, find references and rename in the editor include `::name`.

What came up while building it:

- **Generic types and functions** need their type arguments: `::Box::<Number>`.
- **A part of a shape** is read with parentheses, `(::balances).name`, because `::shop.Product` names something in a module.
- **A type that JSON can't have**, such as a function in a struct, gets the schema `{"not":{}}`, which nothing fits. So every shape has a schema.

**Done when** the shape of every kind of type has a hand-written schema in a conformance program, and each error has a test.

## Phase 4: Strict JSON

`Shape.read` and `FunctionShape.call` take JSON. The design has them return `nil` for data that doesn't fit, but then the reason is lost. They return this instead:

```
type Reading<T> struct {
	value T?
	problem String?     # "netWorth is missing", "lines[2].price: expected a Number, got a String"
}
```

- **Refused:** missing, unknown and repeated fields, wrong types, values that an enum doesn't have, and dates that don't exist. A field with a type like `Number?` must be there, and may be `null`.
- **Numbers stay exact.** `0.1` is read from its digits, and never becomes a binary fraction.
- **Constrained types** are checked while reading. Data that breaks one can't exist, so it's a problem and not a broken rule.
- **Unions** need a way to say which type is meant. Proposed: read the one type that fits, and refuse the data if none or several do.
- A shape that can't be read, such as a struct that holds a function, is a compile error only when something needs to read it.

The IL erases enums and constraints, so a type in the IL isn't enough to read one. The compiler writes ordinary functions that read each type, with some built-ins for the parts that are the same for all.

What came up while building it:

- **No new directive or instruction.** The plan was to have `.shape` and `decode`. But a constraint is a function written in Caja, which an instruction can't call. As ordinary functions, the readers also work with traces, explanations and recordings.
- **Too many digits** are a problem as well: a number with more than 34 would be rounded.
- **`(::Button).read`** is a compile error if JSON can't have a `Button`. A shape that was passed on is only known when the program runs, so there it's a problem in the `Reading`.

**Done when** each reason for refusing has a hand-written message, and random values of every kind come back unchanged after writing and reading them.

Main risk: nested constraints inside arrays, maps and unions are where mistakes will hide, so the random test has to include them.

## Phase 5: Annotations

- `@name(...)`, also `@module.name(...)`, above types, fields, functions and top-level constants.
- The arguments are fixed values. The function must be pure, which the compiler checks with the same list of effects as `caja check`.
- One annotation of each type per item.
- `reflection.annotation::<Description>(shape)` returns it or `nil`. It accepts both kinds of shape, and a `Field`.
- An annotation's function runs when the program asks for it, so annotations that nobody reads cost nothing.
- Fields get their descriptions into the JSON Schema in phase 7, because `description` belongs to the domain library, not to the language.

What came up while building it:

- **When it runs.** The plan was to run an annotation when a shape is made. Now it runs when `reflection.annotation` looks for one, so an annotation that fails can't break a program that only uses the shape.
- **It returns a struct** without type parameters, because the type is how it's found.
- **It's a hidden field** of `Shape`, `FunctionShape` and `Field`, which the text form and JSON leave out. The IL has a new word for that, `hidden`.
- **Pure or not** is only known after generating IL, since `caja check` works on that too. So `run`, `build` and `check` refuse such an annotation, but the editor doesn't show it yet. All other mistakes are shown there.
- **Constants** can have annotations, but `::accounting` isn't a shape, so nothing can read them yet. Phase 7 does.

**Done when** a user-made annotation works on every place it's allowed, a wrong one is a compile error, and a program with annotations gives the same result without them.

## Phase 6: Watching

`caja run --watch` and `caja listen --watch` start the program again when a file changes: the main file, or a module that it imports.

- **It starts from the beginning** and keeps no old values. A server loses what it has in memory, such as the counts of its rate limits.
- **It's an option,** because a program can write files or send requests, and that shouldn't repeat unless somebody asked for it.
- **Broken code:** the error is shown. `listen` keeps the last working server.
- A file that is missing for a moment, as when an editor replaces it, isn't an error. Several changes at once cause one new start.
- `--record` and `--replay` can't be used with it.

**Done when** tests change the main file, change an imported module, add an import, and break and repair the code, and no process is left behind after Ctrl+C.

What came up while building it:

- **Broken code** leaves the last program running with `run` too, not only with `listen`. A script that is already done just waits for the next change.
- **Code that compiles but fails when it starts** has no such protection: the old server has to stop first, to free the port.
- **Looking at the files** several times a second is enough. It needs no code for each system, and only files with another time or size are read again. A file with the same text as before isn't a change.
- **Stopping** gives a program 3 seconds to end, so a server can finish the requests it has. After that it's killed.
- **Messages** start with `[watch]` and go to standard error, so standard output only has what the program logs.
- **Ctrl+C** ends it with code 130, whatever the program itself returns.

## Phase 7: Domains

**The library.** `domain`, `subdomain`, the four sections and `description`, written in Caja. It's an ordinary npm package, `@caja/domain`, in its own folder next to `ui`. Nothing in it is built in, which also shows that others could write such a library.

The compiler only relies on two things in it: the type `Domain`, and `answer(domains, constants, question)`, which the oracle function calls. The compiler also puts the texts of `description` into JSON Schemas. If the installed version doesn't have them in the expected form, that's a compile error that says which version to install.

The compiler checks that a rule returns a `Boolean`. The library checks the rest when somebody asks: two parts with the same name, or a generator for a concept that the domain doesn't have.

**The commands.** `describe`, `verify`, `run` and `generate`, as text for people, or with `--json`. Data comes from the argument, from a file with `--file`, or from standard input with `-`.

| Exit code | Meaning |
|---|---|
| 0 | Answered, and the data is valid |
| 1 | The program failed |
| 2 | Wrong usage, unreadable data or an unknown name |
| 4 | The data breaks a rule |

Code 3 already means that a replay was different.

- **`verify`** lists broken rules, and rules that weren't checked because they need more concepts.
- **`generate`** takes `--count`, `--seed` and `--invalid`, and `--breaks balances` for a sample that breaks that rule. It tries 1,000 seeds for each sample, then says that it found none.
- **Names** can be short, `BalanceSheet`, or full, `Finance.Accounting.BalanceSheet`. A short name that two domains have is refused, with both full names.

**Refusing effects.** The compiler already finds each line that can log, write or read files, or use the network. It writes them next to `.oracle`, so the commands can name the line. The runtime also refuses those calls while it answers, in case one was missed.

**Before building:** `caja ask -f accounting.caja verify BalanceSheet '{...}'`. The commands can't be directly in `caja`, because `caja run` and `caja serve` already mean something else. With `--watch`, it asks the same question again after each change.

**Done when** the example in the design gives hand-written answers to all four questions, both with `caja ask` and as an executable, and a program that logs is refused with its line.

What came up while building it:

- **`answer` takes three things,** `answer(domains, constants, question)`. The description of a domain is above its constant, so the library needs the constants too. They come as `reflection.Field`, which has annotations.
- **Shapes say more:** `id` and `resultId` tell two types called `Order` apart, and `effects` marks what depends on the clock or on random numbers.
- **The library checks the domains when somebody asks,** not when the program starts. A program can't stop itself with a message, and a wrong domain doesn't matter to one that nobody asks.
- **A constant that only names another domain** isn't a second one.
- **"Valid" is only said if a rule was checked.** Without one, the answer is that the data fits the concept, but that no rule says when it's valid.
- **A sample that can't be found** gives code 1. The question was right, but there is no answer.
- **Not covered:** verifying an order doesn't run the rules about its lines, and doesn't list them as not checked. The same goes for a rule that takes a union.
- **`--watch`** notices changes of the code, not of the data in `--file`.
- `@caja/domain` isn't on npm yet, like the other packages.

## Phase 8: MCP

`./accounting mcp` speaks MCP over standard input and output.

- **Tools:** `describe`, `verify`, `generate`, and one for each action, with its description and JSON Schema. An action's tool is called `run_netWorthOf`, so that it can't clash with the other three.
- **Versions:** we implement [2026-07-28](https://modelcontextprotocol.io/specification/2026-07-28/changelog), the current one. It has no opening handshake and no sessions: each request stands alone, which fits an oracle. Many clients will still use older versions, so we also answer `initialize`.
- **Answers** are structured data, together with the same text that the command line prints.
- **Broken rules are a normal answer,** not an error. Data that can't be read is a tool error with the reason, so the agent can correct it.
- **A failure** such as a division by zero ends that question only.
- **Time limit:** a question may take 10 seconds, `--timeout` changes it. The interpreter can already count jumps and calls, so it can also look at the clock there.

**Done when** a test client goes through every tool in both versions, and Claude Code answers questions about the example without seeing its source.

**`caja ask ... mcp`** loads the model again when a file changes, so an agent stays connected while somebody writes it. That needs no option. While the code is broken, every question gets the compile error as its answer: answering from the old rules would hide that the change isn't in effect. An executable never loads anything again.

What came up while building it:

- **Changes are found before each request,** not some time later. `caja` passes every message on, and first compares the files. So an agent that has just changed a rule never gets an answer from the old one.
- **New tools:** after a change, a client with a handshake is told to read the list of tools again. For the current version, the list says that it can't be kept.
- **Claude Code shows the agent the structured data,** and not the text. So both must be equally careful: `valid` is `null` if no rule could be checked.
- **Tool names** only have letters, digits and `_`, since some clients refuse more. If two domains have an action with the same name, its domain is a part of it: `run_Sales_total`.
- **All tools are marked as read-only,** which is true, as a program with effects is refused.
- **Cancelling** a question works as well, also for one that is still waiting.
- **Several questions at a time,** on as many threads as the machine has cores, or as `CAJA_THREADS` says. This came after phase 10; at first, a slow question made the others wait. An answer can come before that of an earlier question, which MCP allows. A question is about the program at the time when it was asked.
- Claude Code answered seven questions about the example, without its source. One wasn't covered by the model, and it said so.

## Phase 9: HTTP

`./accounting serve` offers the same over HTTP, for programs in a container.

| Request | Answers |
|---|---|
| `GET /describe` | What the program contains |
| `POST /verify/BalanceSheet` | Valid or not, with the rules |
| `POST /run/netWorthOf` | The result |
| `POST /generate/BalanceSheet` | Samples |

- **Only this machine by default.** The server of the runtime listens on every address today, so this needs an option. `--host 0.0.0.0` opens it.
- **A token for others:** `CAJA_ORACLE_TOKEN` sets it. Without one, `--host` with an outside address is refused, unless `--no-token` says that this is intended.
- **Browsers:** requests from other websites are refused, by their `Origin`.
- It uses the runtime's own server with its threads and limits, plus the time limit of phase 8.

`caja ask ... serve` loads the model again after a change, as with MCP.

**Done when** command line, MCP and HTTP give the same answer to the same 100 random questions, and each protection has a test.

What came up while building it:

- **A fourth protection:** without a token, only requests for `localhost` or an address such as `127.0.0.1` are answered. A website can give its own name the address of this machine, and then the browser sends no `Origin` that shows it.
- **`Origin`** has to be the server itself. A page on another port of this machine is another website too.
- **A token has at least 16 characters,** so that nobody finds it by trying.
- **No HTTPS.** Outside of a private network, a proxy has to add it, or the token can be read on the way.
- **Status codes:** 200 also for data that breaks a rule, since that's an answer. 400 is for what the exit code 2 means, and 500 for 1.
- **No MCP over HTTP.** It was there at first, as `POST /mcp`, and was removed after phase 10: `mcp` answers several questions at a time as well, and also reaches into a container, with `docker exec -i`.
- **`caja ask ... serve`** also compares the files before each answer, not some time later: the runtime asks `caja`, and waits.
- Each thread has the whole program, so several questions are answered at the same time.

## Phase 10: Real models

Three complete models, and fixes for what they show. Writing real programs found more mistakes in the runtime than any test did.

1. **Trips** for a travel platform: dates, travelers, prices, cancellation.
2. **Accounting**, with rules across several concepts and domains.
3. **An order workflow**, with enums and unions for its states.

For each, an agent gets only the MCP server and a list of questions with known answers.

**Done when** the agent answers them correctly, or says that the model doesn't cover the question.

What came up while building it:

- **The models** are in [domain/examples](../../domain/examples), each with its questions and answers. Tests ask the same questions without an agent.
- **The trial:** Claude Code with nothing but the MCP server answered all 32 questions correctly. Three of them aren't covered by a model, and it said so.
- **Rules about parts were missing.** `verify` for an order said that it's valid, although a rule about its items was broken, and nothing mentioned that rule. It isn't checked now either, but listed as not checked. The same goes for rules about a union that the concept belongs to. For this, `Shape` has `parts`.
- **What a rule needs** is now part of the list of rules that weren't checked, so that nobody has to look it up.

## Phase 11: Stopping a task

Today, a time limit or a cancelled question ends the whole run of a program. Once many questions share one program, only that question may end.

- A task can have a time limit, and can be cancelled from outside. The tasks and streams that it started end with it.
- It also ends while it waits, for another task or for `time.sleep`, and while a helper thread computes for it.
- Whether Caja programs get this too, or only the runtime uses it, is decided in this phase. It would need a design of its own.

**Done when** a task that never ends, one that waits, and one with tasks of its own are stopped, while others go on and give the same results as without it.

What came up while building it:

- **One mechanism, not two.** The time limit of a question from the command line was one of the whole program. It is now that of its main task, with everything that it starts.
- **Only the runtime uses it.** For Caja programs, it would need words for a limit and for cancelling, and a rule for what the waiting task gets. Nothing in this plan needs that.
- **When the task of a question is done,** whatever it started and left behind ends too.
- **Another task can wait for a part of what ends,** for example with a task from a memo function. It gets the failure, so that it doesn't wait forever.
- **One long instruction can't be stopped,** such as joining a very large array. The runtime looks after at most 10,000 jumps and calls, or 10 milliseconds of waiting.

## Phase 12: MCP for any program

A built-in module `mcp` offers functions as tools. It knows nothing about domains.

- A tool has a name, a description, a JSON Schema for its arguments, and a function from JSON to a result. A `FunctionShape` already has all of these.
- `mcp.listen` answers on standard input and output, until the input ends. Each call is a task, on the threads and in the way of `http.serve`.
- The protocol stays in `mcp.rs`: versions, handshake, cancelling. Its tests stay too.
- While it runs, `log` writes to standard error.
- `caja check` and `--trace` have to know it. Whether a server for MCP can be recorded and replayed is decided here.

**Done when** a program without domains has a tool that Claude Code can call, and with `CAJA_THREADS=1`, a quick question is answered while slow ones run.

What came up while building it:

- **A tool is a struct,** `mcp.Tool`, so a program or a library can make one by hand. `mcp.tool(::f, "...")` makes the usual one. Phase 13 needs the first way, because `verify` and the others aren't functions with a shape of their own.
- **`isReadOnly` is a field of a tool.** Clients call such tools at the same time, and may ask less often for permission. For `mcp.tool`, the compiler knows it from the effects.
- **`mcp.listen` has optional parameters,** for what the tools are about and for a time limit of 30 seconds. So functions of built-in modules can have default values now. Phase 14 needs that for the address of `http.listen`.
- **`log` writes to standard error from the start,** not only while the server runs. A line before `mcp.listen` would break the connection just the same.
- **No recording.** It would need when each call was cancelled or ran out of time, compared with what the program did by then. `--trace` works.
- **The protocol is apart from the questions.** `mcp.rs` has the messages, and `oracle.rs` what `caja ask ... mcp` and `serve` have in common.

## Phase 13: `exposeMCP`

- `exposeMCP(finance)` in `@caja/domain` makes the tools for a domain, and calls `mcp.listen`.
- **Finding the subdomains.** A domain doesn't know which ones were made from it, or the `@description` above its constant. So `reflection.constants::<Domain>()` gives the constants of a type in the project, with their annotations. Any library can use it.
- **Data of any type.** `verify` takes whatever belongs to the concept. `reflection.JSON` is the type of a field that holds any JSON, as text.
- The check for effects moves from the program to the rules, actions and generators.
- A question from the command line runs the top-level code, and must not start what it exposes.
- **`caja run --watch` keeps the agent connected.** It passes the messages on, and puts a new program behind the connection after a change. That works for every program with `mcp.listen`. Before each message it compares the files, so an agent never gets an answer from code that has changed. Questions that are running get some time to finish. While the code is broken, every question gets the error as its answer.
- `./accounting mcp` and `caja ask ... mcp` are gone, once that works. `caja ask` only answers single questions.

**Done when** the tests of phase 8 pass with `exposeMCP`, a program without it offers nothing, an action that logs is refused with its line, and an agent stays connected to `caja run --watch` through changes, broken code and a program that fails.

What came up while building it:

- **The tools are written in Caja now.** The library makes them, with descriptions and names, as any program could. The runtime knows nothing about domains any more, except for questions from the command line and `serve`.
- **`rule`, `action` and `generator` refuse effects while compiling,** in every program, also if nobody asks it. The compiler only sees a shape that is written in the call, as in `action(::save)`. The library finds the others, and says so as a mistake in the domains.
- **The top level is stricter on the command line.** A program that logs and exposes a domain answers agents, but not `./accounting verify`, which would run that line for each question.
- **`exposeMCP` goes below all domains.** Above one, the program stops and names the constant without a value.
- **One call, one family.** To offer several domains, put them under a common one: there is only one standard input.
- **Rules count although their domain isn't exposed.** `valid` would claim too much otherwise.
- **Failures of a call are also written to standard error,** with their lines, as for every program with `mcp.listen`.
- **Broken code answers through a stand-in.** `caja run --watch` puts the runtime itself behind the connection, with the text of the problem. It has one tool, `problem`, and gives the reason to calls of all others. The same happens if the program fails, or offers nothing any more.
- **Running calls have 5 seconds after a change.** Then they get an error that says to ask again. Asking the new program by itself could do something twice.
- **It also works if the script is broken at first.** The first message of the agent shows that there is one.
- **When the agent is gone,** `caja run --watch` ends, so that nothing is left behind.

## Phase 14: `exposeHTTP`

- `exposeHTTP(finance, port: 8080)` makes the routes of phase 9 with `http.router`, as ordinary Caja code.
- `/mcp` is back. The commit `36ab008` still has its code for headers, versions and status codes.
- `http.listen` gets an address, since it's open to everybody today.
- The checks of the token, `Origin` and `Host` move to where a program can use them, and run before the body is read.
- `./accounting serve` and `caja ask ... serve` are gone. `caja run --watch` starts a server again after a change.
- A program can expose both ways. If standard input ends, HTTP goes on.
- The three models expose their domains, and the trial of phase 10 is repeated over both ways.

**Done when** the command line, `exposeMCP`, the HTTP addresses and `/mcp` give the same answers to the same 100 random questions, and each protection has a test.

What came up while building it:

- **`exposeHTTP` needs nothing of its own.** It is 25 lines of Caja, on top of three general pieces: options for `http.listen`, the middleware `http.reportErrors`, and `mcp.handler` for `/mcp`. Any program can use them.
- **The token stays outside of the program.** `http.listen` gets the name of its variable. So it can't end up in a log, a trace or an answer, and handlers don't see the header either.
- **A set token always counts,** also with `isPublic: true`. Whoever runs the program can close it again.
- **A failure needs its reason.** A handler that fails gives "internal server error", as before. For a model that somebody is writing, that says too little, so these routes answer with the error and its lines.
- **Several threads also for both ways at once.** Until now, only a server that the first task started had them. The others now have them too, if everything they reach has its final value.
- **`caja ask` doesn't refuse servers any more,** as it never starts them. It decides by the call, not by the effect.
- **`caja run --watch` stops a server of domains while the code has errors.** For other servers, the program from before stays, as in phase 6. Unlike agents, others can still get an answer from the old code for a moment after a change.
- **When the agent is gone,** `caja run --watch` goes on as long as there is a server.
- **Two agents can't both start a program with both ways,** since the port is taken. The package's README says so.
- **The trial:** Claude Code answered all 32 questions correctly, over standard input as well as over HTTP with a token. Again, it said which three aren't covered.

## Phase 15: Collections

An ordinary library, `@caja/collections`, in a folder of its own next to `domain`. Laws are the first who need it: with a set, "no two orders have the same number" takes 4 ms for 10,000 orders, and by comparing every pair about 7 seconds.

| Part | What it has |
|---|---|
| Lists | `all`, `any`, `find`, `filter`, `contains`, `count`, `reversed`, `sortedBy`, `distinct`, `allDifferent`, `groupBy`, `indexBy` |
| `Set<T>` | `setOf`, `add`, `remove`, `has`, `size`, `items`, `unionOf`, `intersectionOf`, `differenceOf`, `isSubsetOf` |
| `Dictionary<K, V>` | A map whose keys can be any value, such as a date or a struct. Maps in Caja only take numbers and texts |
| `Stack<T>` and `Queue<T>` | `push`, `pop` and `top`, and `enqueue`, `dequeue` and `front` |
| `PriorityQueue<T>` | The smallest first, by a function that the program gives |

- **Values, like all in Caja.** `put` gives a new set, and the old one is the same as before. The runtime changes it in place if nobody else has it, so filling a set with 20,000 structs took 13 ms in a trial.
- **Equal means equal in Caja.** Sets and dictionaries find a value by a text that is the same for equal values only.
- **`top`, `front`, `get` and `find` give `nil`** if there is nothing, instead of stopping the program.
- **Only what is common and useful.** Linked lists aren't, because arrays share their memory already. Trees and graphs come when a program needs them.
- **Every function has a cost,** and the README says what it is for a large collection.
- It needs nothing from the compiler. If it does after all, that's a change of the language, with a decision of its own.
- `@caja/domain` doesn't depend on it. Laws and rules import it like any program.

**It will move.** This repository has several libraries now: `ui`, `js`, `siriguela`, `domain` and this one. They get a repository of their own later, and are published on npm from there. So its tests are Caja programs with their expected output, inside of its folder, which don't need the Go tests of this repository to make sense.

**Done when** each function has a program with results written by hand, also for empty collections, structs, dates and unions, random operations on a set and a dictionary give the same as slow versions with lists, and 100,000 values take less than a second.

What came up while building it:

- **One namespace for all.** A package is a single module for those who import it, so there can't be two functions called `push`. Stacks, queues and priority queues have the usual names of their own.
- **Collisions can't happen.** The text of a value is its JSON and its text form together. The first tells texts apart, the second the types of a union, and Caja refuses a union of two types with the same name. A first version compared the values as well, and no program could be written that needed it.
- **Changing in place depends on who holds a value.** A function that reads a list out of a struct and adds to it copies the list, unless it empties the field before. The difference was 2.6 seconds or 33 milliseconds for a priority queue with 32,000 numbers. The library does it, so that programs don't have to.
- **100,000 values** take between 20 and 630 milliseconds, whatever the function.
- **Texts can't be sorted.** Caja only has `<` for numbers and dates. That's a gap in the language, which phase 21 closes.
- **The random test was tested too,** by breaking the library in six ways. It found all of them.

## Phase 16: Checking a universe

Everything about a universe that needs no memory between questions, so it can be tried on the command line first.

- The section `laws { law(...) }`. Laws only take lists of concepts of the domain or of those it's exposed with. Anything else is a mistake in the domain, with a message that names the parameter.
- The file: a list for each concept, by its full name. It's read strictly. A name that isn't there, or a list that is missing its brackets, is refused like any other data.
- Checking: first the rules for each instance and for the parts inside it, then the laws. A part can be in a list, a map, a field that can be `nil`, a union or another part. So the values have to be found by their types, for which shapes may need more than `parts`. The message lists each broken rule with the place of its instance, such as `Shop.Order[2]`, or `Shop.Order[0].items[1]` for a part, and what wasn't checked.
- Duplicates are dropped while reading, and counted in the answer.
- `caja ask -f shop.caja universe data.json`, and the same for an executable. It gives the universe as JSON, or exit code 4 with what is wrong. `describe` lists the laws.
- An empty universe that breaks a law is a mistake in the domain.
- If the time limit ends a law, the message names it, so that its designer knows what to improve.

**Done when** a file with a broken rule, one about a part, and a broken law is refused with every reason, a valid one comes back unchanged, and that answer can be read again.

What came up while building it:

- **Shapes got `inside`,** which finds the values of declared types in a value. The compiler writes it for each type, as it does for `read`.
- **Three steps, one after the other:** does everything fit, are the rules kept, are the laws kept. Each step lists all that it finds. Laws come only when no rule is broken, because one that relies on a rule would fail with an error that hides the real reason.
- **Places are written like paths,** `Shop.Order[2].items[1]`, and begin at 0. Messages about unreadable JSON did that already, and two ways to count would mislead.
- **An answer can have notes,** which go to standard error. The answer itself is a file that can be saved, and still nothing that wasn't checked stays secret.
- **A rule about a union is also checked for an instance of one of its types.** If the JSON fits several of them, it can't be, and is listed as not checked.
- **Laws can be verified alone,** by name, like rules.
- **The message for a slow law** named it already, with its line.
- **A bug in the compiler:** `next.items = []` was refused for a list of structs.
- **Speed:** a file with 50,000 instances and 75,000 parts takes 2.3 seconds, most of it for reading JSON. Laws read their lists again, which phase 18 should avoid.

## Phase 17: Shared memory

A built-in module for a value that all threads of a program share. It has nothing to do with domains, so every program can use it.

```
import "shared"

const visits = shared.new(0)

shared.update(visits, fn(count: Number) -> Number { return count + 1 })
log.info("visits", shared.read(visits))
```

- `update` takes a function that makes a new value from the old one. No change gets lost, and there is nothing to lock or unlock. Values that change together belong in one struct.
- Only a constant at the top level can be shared memory, so it's always clear what a program shares.
- Reading and changing it is an effect, `shared`, for compile errors and `caja check`. Rules, laws, actions and generators can't use it.
- All threads read the same value, without copying it.
- `--trace`, `--explain`, `--record` and `--replay` know it.

**Done when** many requests on all threads change a value at the same time, no change is lost, and two that contradict each other never both get in.

What came up while building it:

- **A module instead of a type for the library only,** which this plan had before. Counting visits or keeping a list between requests is useful without a domain, too.
- **An update waits for its turn.** The first idea was to compute at once, and again if another was faster. Then a slow addition to a universe could lose against quick ones forever, and the work would be for nothing. Now the turns go by who came first. Who only reads never waits.
- **Its function can only compute,** because others wait for it. That also makes it impossible that two updates wait for each other. (Since phase 18 it can start tasks, too.)
- **Values are shared between threads, not copied.** Their counters had to work for several threads (`Arc` instead of `Rc`). That makes programs 2.5% slower on average. Eight threads that read the same 100,000 structs all the time are as fast as with a copy for each.
- **An addition copies the list, but not what is in it.** One element more in a list of 100,000 takes 0.9 ms. Avoiding that would need other data structures, which make reading slower.
- **Sets with a fast lookup** come from `@caja/collections`, instead of the runtime.
- **An update that fails, or takes too long, changes nothing,** and the next one gets its turn.
- **Recordings needed nothing new.** They use one thread, where the order of the turns is always the same.

## Phase 18: A living universe

- `add` as a tool, and as `POST /add`. It takes instances in the format of the file, adds all or none, and says what was new, what was there already, and what wasn't checked.
- Only the laws that take a concept with new instances run. Adding a customer can't break a law about orders alone.
- Each law runs once for each `add`, however many instances are in it. The description of the tool tells agents to add many at once.
- `universe` as a tool, and as `GET /universe` and `GET /universe/Invoice`. Over HTTP, the whole universe is one download. As a tool, long lists come in parts, because a large answer uses up what an agent can keep in mind.
- `generate` doesn't change. An agent passes the samples that it wants to keep to `add`, so the format of the samples has to fit there without rewriting them.
- `./shop --universe data.json` checks the file before anything is exposed, and doesn't start if it's wrong. Without `exposeMCP` or `exposeHTTP`, the option is refused.
- A domain without laws has a universe too.
- All tools stay marked as read-only for agents, except for `add`.
- A limit for the size, with a message that says so.

**Done when** the same random additions give the same universe over `exposeMCP`, at the HTTP addresses and at `/mcp`, several agents at once never make it invalid, and a saved universe starts a new program.

What came up while building it:

- **Laws use `|>>` and the clock,** and they run while the universe is being changed. So the function of `shared.update` can now start tasks, and ask for the time and random numbers. It still can't wait for tasks that began before it.
- **Options are for every program.** `--universe` needed a way to give a program a file. `options.file("universe")`, a new built-in module, isn't about domains. An option that a program doesn't have is refused, and so is `--universe` for one that exposes nothing.
- **Laws got their lists as JSON** and read all of it again for each addition. That took most of the time. `reflection.Value` now holds data of any type, and `callHeld` calls a function with such data.
- **Rules are checked before it's one's turn,** since they don't need the universe. Only the duplicates, the size and the laws have to wait for others.
- **The limit is 100,000 instances, and 100 million characters of JSON.** Phase 20 measures whether that is right. With 100,000 small ones and two laws that use sets, an addition takes 0.1 seconds, the start 2 seconds, and the program needs 380 MB.
- **Each exposed domain has its own universe.** Exposing the same one in two ways shares it. `describe` and `/universe` only show that domain and its subdomains, so an instance of another one would be invisible.
- **Whether something was added isn't in the HTTP status.** It's 200 also if a rule or a law is broken, as for `verify`.
- **The last part of a long list was empty.** `array.slice` gives nothing if the range ends after the list. The test found that.
- **`a or b and f()` in `f` was refused** as recursion that never ends, though `f` may not be called. The compiler now knows that the right side of `and` and `or` doesn't always run.

## Phase 19: Changing the code

- `caja run --watch` takes the universe from the old program and gives it to the new one, also if the code was broken in between.
- The new program keeps what is still valid, and lists the rest on standard error with the reasons. If a law is broken after that, it starts empty and says why.
- Agents hear about it too: the next answer of `universe` says what was left out.
- What happens if the program fails, instead of being stopped, is decided here.

**Done when** a changed rule leaves out exactly the instances that break it, a changed concept those that don't fit any more, and nothing is lost by a typing mistake that is fixed later.

What came up while building it:

- **Every addition is noted at once,** in a file that only this user can read, and that is gone when `caja run` ends. Handing over the universe when the program stops would have been simpler, but then a program that fails or is killed loses it. Now that makes no difference: it starts again after the next change, with all that was confirmed.
- **A module for every program.** `restart.keep("name", text)` leaves a text for the program that takes over, and `restart.kept("name")` gives it to that one. Without `--watch`, nothing is kept. In `shared.update`, a text is kept exactly if the shared value changes.
- **What was left out comes back** if a later change makes it valid again. A wrong number in a rule compiles, and is as much a typing mistake as a missing bracket. If what comes back breaks a law together with what was added since, that stays, and the old ones stay out.
- **Starting empty also loses nothing.** Everything counts as left out, and comes back the same way.
- **`universe` says what was left out as long as it is,** and not only once. Nobody knows which agent asks next. `GET /universe` doesn't say it, because it is the format of the file. There it is on standard error.
- **After the first start, `--universe` doesn't count any more.** The file is where the universe began, and not what it is now.
- **Another name for the domain is another universe.** The program says so, and the old one comes back with the name.
- **A server without standard input ended when it failed,** instead of waiting for a change.
- With 100,000 instances, a change takes 2 seconds, also if half of them are left out.

## Phase 20: Real universes

- The three models get laws, such as unique numbers of invoices and orders, and a file to start with.
- An agent gets only the MCP tools, and has to build a consistent universe, answer questions about it, and explain why something can't be added. Two agents do it together over HTTP.
- The time for an addition is measured with 100, 10,000 and 100,000 instances. The limit of phase 18 follows from that.

**Done when** the universes are valid after all of it, and the agents' answers are right.

What came up while building it:

- **The laws** are about unique numbers, products that exist and are in stock, payments that fit their invoices, invoices that are in the ledger, and people who can't be on two trips at once. Tests go through the questions without an agent, and check after each addition that the universe is still a valid file.
- **The trial:** Claude Code with only the MCP tools did all 23 tasks correctly, explained each refusal, and said that an order can't be changed. Two agents then sold everything that was in stock together, and two others wrote invoices and booked their payments. Both universes were valid at the end, and the numbers right. As in phase 10, the models and the questions have the same author.
- **Rules with two concepts never counted.** "A payment names its invoice" and "nobody overpays" were rules that a universe can't check. They are laws now, and "everybody is born before the trip" takes only the trip.
- **Equal payments counted once,** since a universe is a set. A payment now has a reference from the bank.
- **The time,** in seconds, on one machine:

| | 10,000: start | 10,000: an addition | 99,900: start | 99,900: an addition |
|---|---|---|---|---|
| Orders | 0.6 | 0.03 | 6.0 | 0.3 |
| Trips | 0.7 | 0.13 | 6.1 | 1.4 |
| Accounting | 0.4 | 0.04 | 4.1 | 0.4 |

- With 100 instances, an addition takes 0.003 seconds. The limit stays at 100,000.
- **The start took twice as long before.** For each rule, an instance was read from its JSON again. Now rules get the value itself, and what `inside` finds has one too.

## Phase 21: Comparing texts

It depends on nothing else, and can come at any time. Before, `<`, `<=`, `>` and `>=` only took numbers and dates, so nothing could be sorted by a name.

- They take two texts as well. The analyzer, the IL, the verifier and the runtime have to know it.
- **The order is that of the Unicode code points.** It's the same on every machine and in every version, which an oracle needs, and equal texts are exactly those that `==` calls equal. It means that `"Z" < "a"`, and that `"é"` comes after `"z"`.
- **To ignore capital letters,** compare `string.toLower(a) < string.toLower(b)`.
- **An order for people,** where "é" is next to "e", depends on the language and changes between versions of its rules. If it's ever needed, it's a function with the language as an argument, and never `<`.
- Texts that hold numbers aren't special: `"10" < "9"`.
- A constrained text, such as `define Code constraints String`, can be compared like a text. A text and a number can't.

**Done when** `sortedBy` of `@caja/collections` sorts names, all four operators have programs with capital letters, accents, emoji and empty texts, and comparing a text with something else is a compile error.

What came up while building it:

- **Members of an enum can't be compared with `<`.** Like their values, they're texts inside. So with `Low = "low"` and `High = "high"`, `Level.High < Level.Low` would be true. They have no order, and the error says so. To compare the values anyway, pass them to a function that takes a `String`.
- **No new instruction.** `lt`, `le`, `gt` and `ge` take two Strings as well as two Numbers, and the verifier refuses anything else. UTF-8 has the same order as the code points, so the runtime compares the bytes.
- **Inside a generic function, `<` only worked for numbers.** With `fn<T>(a: T, b: T)`, `a < b` compiled for every `T`, and then stopped for anything else. Since phase 22 it's a compile error, which suggests what `sortedBy` does: to take the comparison as a parameter.

## Phase 22: `and` with `or`

It depends on nothing else, and can come at any time. `and` and `or` have the same strength. Before, they were read from left to right, so `true or true and false` was `(true or true) and false`, which is `false`. Most other languages read it as `true or (true and false)`, which is `true`. Whoever wrote a rule with that in mind got wrong answers, and nothing said so.

- **Mixing them without parentheses is a compile error.** The message shows both ways to write it: `a or (b and c)` and `(a or b) and c`.
- `a and b and c` and `a or b or c` stay as they are, because there is only one way to read them.
- `xor` counts too: mixed with either of the others, it needs parentheses.
- Giving `and` more strength, as others do, would change what programs mean without a word. An error doesn't.
- The language server shows it while typing. All programs, templates and packages in this repository are searched for such lines.

**Done when** each mix of two of the three operators is refused in both orders, also over several lines and inside `if`, the suggestions in the message compile, and all programs here still do the same.

What came up while building it:

- **No program here was wrong.** Only three tests mixed them: one about the operators themselves, and two about the compiler. The models, packages and templates had parentheses already.
- **The suggestions use the words of the program,** not a form that the compiler made up. A value that is long or has several lines is shown as `...`.
- **A long chain gives one error,** not one for each change of the operator. For `a and b or c and d`, it suggests `((a and b) or c) and d`, as before, and `(a and b) or (c and d)`, as in most languages.
- **Generic functions:** comparing two values of type `T` with `<` is a compile error now, and so is everything else that only works for some types. Before, a `T` fitted everywhere: it could be added, be a condition, or be given to a function that takes a `Number`. All that compiled, and stopped while running. A `T` is a type of its own now. It can be passed on, kept, compared with `==`, and put into a text. Nothing in this repository relied on the old way. Every call also has to say what a `T` stands for, by its arguments, by the place of its result, or written out. A `T` that nothing says anything about was any type before, silently.
- **Streams are faster again.** Since phase 17, the `streams` benchmark took about 15% longer. About half of that was a lock, which each task of a stream took to see whether the stream still runs. Now that is a flag. Another 3% came from a field that made every task larger. The rest is the price of values that threads can share. What made up for it is older: the registers of each element were allocated twice, which cost 14%. Together, `streams` takes 20% less time than before these changes, and 8% less than before phase 17.

## Proposed answers to the open questions

[DESIGN.md](DESIGN.md) left several questions open. This plan assumes:

| Question | Proposed |
|---|---|
| Which domains count | Those in the main file and in files of the project that it imports. Not those in packages, and not `private` ones |
| Reasons when JSON doesn't fit | `Reading<T>`, phase 4 |
| More about shapes | `schema` and `result`, phase 3 |
| Constrained types | A problem while reading, phase 4 |
| Protection | Local by default, a token, a time limit, phases 8 and 9 |
| Commands before building | `caja ask`, phase 7 |
| Rules of a universe that use the clock | Checked when something is added or loaded, and not again. `describe` marks them, phase 16 |
| Dates and random values | Allowed. `describe` marks an action or rule that uses them, because its answer can change |

## Not in this plan

- Smaller samples of a universe, and generators that use what is there. See "Still open for the universe" in the design.
- A database for a domain. A universe is only a set of samples, so its instances can't be changed or removed, and there are no queries.
- Annotations that Caja itself reads, searching for counterexamples, and an MCP server in `caja` for writing programs. See "Later" in the design.
- **Lines that start with `-` in a block.** They're joined to the line above, so `x` followed by `-x` is one item, `x - x`. That's an existing problem of every block, and deserves its own fix.

## Risks

- **The refactoring branch.** `refactor/project-structure` may move the files that phases 1 to 5 change. Merging it first, or between two phases, is easier than at the end.
- **Generic code in the library.** Generics are erased in the IL. The prototype shows that lists of different rules work, but not yet with shapes made by the compiler.
- **A badly written law is slow.** Each addition runs it again for everything. Measured with small structs: a law that looks up what it needs takes 46 ms for 100,000 orders, and one that compares every pair 0.6 seconds for 3,000. Memory isn't the problem, at about 250 bytes for each. Phase 15 makes the fast way the easy one, and phase 20 measures real models.
- **Moving the libraries out.** The compiler relies on parts of `@caja/domain`, and tests here use `ui`, `js` and `siriguela`. In another repository, a change to both needs two steps, and these tests need a published version or a copy.
- **A changing protocol.** MCP changed a lot this year. Its code stays in one Rust module, apart from the questions and answers.
