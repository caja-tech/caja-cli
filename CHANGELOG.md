# Changelog

All notable changes to the Caja Language and CLI will be documented in this file.

## [Unreleased]

### Added
- **UFCS / Extension-Function Dot-Call Sugar**: any function can now be called as if it were a method on its first argument, e.g. `list.push(4)` instead of `array.push(list, 4)`. The receiver's static type is matched against a function's first parameter, and candidates come from any imported builtin module (`array`, `string`, `math`, `map`, `cast`, `http`), any imported real/user-written `.caja` module, or a plain top-level function declared in the same file — the function must already be reachable by name (imported or declared above the call site). An ambiguous match (two or more equally-eligible functions) is a compile error suggesting the explicit call form(s) to use instead. Works with variable, literal, and numeric-literal receivers (`5.abs()`), and composes with `move` (`(move list).push(4)`).
- **UFCS on struct receivers, with overloading against the struct's own fields**: `p.mag()` now resolves to a free `mag(p: Point)`. When a struct has a function-typed field of the same name, the two coexist and each call picks, in this order: named arguments mean the field (a method-call form cannot take them) and explicit type arguments mean the function (a field's type has no type parameters); then argument count; then, when counts tie, argument types. Two cases are rejected rather than guessed — a field and a function with the same parameter list (indistinguishable at every call, which is what the rule is for), and a tie whose arguments would need a known target type to infer (a bare `[]` or an unannotated lambda). Both errors name each candidate and suggest either the explicit call or binding the property first. A function whose first parameter is an unconstrained generic (`cast.to`) never contests a struct's own field.
- **`string`/`math`/`map` type-checking overhaul**: these builtin modules now carry structured per-parameter types (like `array`/`cast` already did) instead of doc-string-only signatures, enabling the UFCS matching above and giving `map`'s functions genuine `K`/`V` generic inference.
- **Web apps**: `caja init --type web-app` scaffolds a multi-page progressive web app with a `pages/` folder, an `assets/` folder and a theme. `caja build` writes HTML, CSS, a web app manifest, icons and a service worker into `dist/`, so the site can be installed and works offline. No Caja or Go runtime ships to the browser.
- **`@caja/ui`**: build HTML and CSS in Caja. It provides a `View` tree with tags from a closed `HTMLElement` enum (`customView` is the escape hatch), a modifier chain checked against `CSSProperty`, a component catalog, pages and navigation, classes, rules, media queries and `@keyframes`, and about 90 `onX` event handlers that take JavaScript.
- **`@caja/js`**: JavaScript written as Caja data and rendered to source. Strings are escaped and identifiers checked, so values computed at build time can be passed into a script safely.
- **`@caja/siriguela`**: a theme on top of `@caja/ui`, with a palette, themed components and the building blocks of a documentation page. The UI packages are not published to npm yet, so link them into `node_modules/@caja/` by hand.
- **`js` builtin module**: `js.raw(code)` parses a string literal as JavaScript at compile time and returns a `Script`. A `Script` can be used wherever a `String` is expected, but not the other way round.
- **Enum types**: closed `enum` declarations, such as `enum Size { Small = "s" }`. A member can be used where a `String` is expected, but a plain `String` is not accepted as the enum.
- **Zero-parameter trailing lambdas**: `call(args) => { ... }` passes a function with no parameters as the last argument.
- **Caja runtime**: programs no longer go through Go. `caja` compiles a script to readable IL, and a runtime of its own, written in Rust, runs that. It comes with the npm package, so nothing has to be installed or downloaded, and scripts start at once.
  - `caja build` makes a single executable that needs neither Caja nor Go. With `--os` and `--arch`, it downloads the runtime for that system once.
  - `caja build --emit-il` also writes the IL (`.cajail`), and `caja start` runs such a file.
  - Whoever builds `caja` from source has to build `runtime/` with Cargo too, and put `caja-rt` next to `caja` or name it in `CAJA_RT`.
- **Trace mode**: `caja run --trace` shows every call, decision, new value and built-in of a run, with its line and the expression behind it. `--trace=json` is for programs, and `--trace-file`, `--trace-only` and `--trace-limit` say where it goes and how much of it there is. It also works with `caja start` and `caja listen`. A trace contains the values a program handles, including private ones.
- **Explanations**: `caja run --explain` answers "why is this the result?". For each logged value, and for a failure, it shows only the calls, decisions and values that led to it. It has the same options as `--trace`.
- **Record and replay**: `caja run --record <file>` keeps the time, random numbers and network answers that a script got. `--replay <file>` runs it again with those, without touching anything outside, and shows what is different. It also works with `caja start` and `caja listen`.
- **Shared memory**: the built-in module `shared` holds a value that all requests of a server see and change, such as `const visits = shared.new(0)`. `shared.read(visits)` gives it, and `shared.update(visits, addOne)` replaces it with what a function makes of it. Updates come one after the other, so none gets lost.
- **Tests**: `caja test` runs every `*.test.caja` in a folder and below it, several at the same time, and fails if one of them does. The new package `@caja/test` has the functions to write them with, such as `expect(total(cart), toBe: 90)` and `always(makeItem, isReal)`, which tries a rule on many samples.
- **Releases**: `caja release` does the same as `caja build`, but only if all tests of the program pass, and there has to be at least one. Each has to be able to fail, and can't depend on the time, random numbers or the network. A program with domains says in `describe` whether it is a release or a draft. `program.testFiles()` gives the number of test files that passed, or `nil` in a draft.
- **A program can say that it failed**: `program.fail("reason")`, in the new built-in module `program`, prints the reason as an error and ends the program with exit code 1.
- **Options of a program**: `options.file("data")`, in the new built-in module `options`, gives the text of the file that somebody starts the program with, as in `./shop --data prices.json` or `caja run -f shop.caja -- --data prices.json`. `options.refuse("data", reason)` ends the program if the file is wrong.
- **Servers use every core**: `http.listen` answers requests on several threads, as many as the machine has cores or as `CAJA_THREADS` says. Limiters still count exactly.
- **Tasks use every core**: `async` and `|>>` compute on several threads when what they run is pure and takes long enough. The output is the same with any number of threads.
- **Checks for nil count**: after `if (coupon == nil) { return 0 }`, `coupon.percent` works, and so it does inside `if (coupon != nil) { ... }` and in `coupon != nil and coupon.percent > 0`. This is for variables and parameters. Copy a field into a variable first.
- **`Number?`, `String?`, `Boolean?` and `Date?`** can be written, also as in `[Date?]` and `Box::<Number?>`.
- **A constrained value works as its base type**: with `define Positive constraints Number ...`, a `Positive` can be added, compared and passed as a `Number`. The result is a `Number`, which has to pass the constraint again to become a `Positive?`.
- **Shapes**: `::Order` gives what the compiler knows about a type, as a value: its name, its fields and a JSON Schema. `::total` does the same for a function, with its parameters and the name of its result. Their types are `Shape<T>`, `FunctionShape<R>` and `Field`, in the new built-in module `reflection`.
- **Reading JSON**: `(::Order).read(text)` turns JSON into an `Order`, and `(::total).call(text)` calls a function with arguments from JSON. Both return a `Reading`, with the `value` or the `problem`, such as `lines[2].price: expected a Number, got a String`. Reading is strict: it refuses missing, unknown and repeated fields, wrong types, and values that break a constraint.
- **Annotations**: `@description("...")` above a type, a field, a function or a constant says something about it, without changing what the program does. An annotation is an ordinary function that returns a struct, so any program or library can have its own. `reflection.annotation::<Description>(::Order)` finds it, or gives `nil`.
- **Domains**: with the package `@caja/domain`, a program says which concepts, rules, actions and generators belong together, and can then be asked about them. `caja ask -f shop.caja verify Order '{...}'` tells which rules some data breaks, and `describe`, `run` and `generate` say what there is, run an action and make examples. `--json` is for programs. An executable from `caja build` answers the same questions, as in `./shop describe`. A rule, an action or a generator that logs or uses files or the network is a compile error, with the line.
- **Agents can ask about domains**: with `exposeMCP(shop)` in the code, the program answers over MCP. An agent can describe, verify and generate, and has a tool for every action, without seeing the source. Without that line, nothing is offered. It answers several questions at a time, on as many threads as the machine has cores or as `CAJA_THREADS` says. A question may take 10 seconds, or `timeoutSeconds`.
- **Agents stay connected while the code changes**: an agent that starts `caja run --watch -f shop.caja` always gets its answers from the current code, without a new connection. While the code has errors, these are the answer. This works for every program with `mcp.listen`.
- **Finding constants**: `reflection.constants::<Route>()` gives all constants of a type in the project, with their names and annotations.
- **Any JSON in a field**: a field of the type `reflection.JSON` takes whatever is there, and keeps it as text.
- **Tools for agents**: the new built-in module `mcp` offers any function to agents over MCP, as in `mcp.listen([mcp.tool(::toCelsius, "Converts a temperature")])`. Arguments are read strictly, calls run at the same time, and each may take 30 seconds, or `timeoutSeconds`.
- **Laws and universes**: `laws { law(::ordersAreUnique) }` in a domain says what has to be true for all instances of its concepts together. `caja ask -f shop.caja universe data.json` checks a whole file of them: each instance and what is inside with the rules, and then all with the laws.
- **A living universe**: a program with `exposeMCP` or `exposeHTTP` keeps a set of valid sample data while it runs. `add`, or `POST /add`, adds several at once if they break no rule and no law, and otherwise none. `universe`, or `GET /universe`, shows them, in a format that can start another program: `./shop --universe data.json`.
- **The universe outlives a change of the code**: with `caja run --watch`, the changed program keeps the instances that are still valid, and says which it leaves out and why. They come back when a later change makes them valid again.
- **Texts for the next program**: with `caja run --watch`, `restart.keep("name", text)`, in the new built-in module `restart`, leaves a text for the program that takes over after a change, which gets it with `restart.kept("name")`.
- **Values of any type**: `(::Order).hold(order)` gives a `reflection.Value`, and `(::total).callHeld(arguments)` calls a function with such values, without JSON in between.
- **`inside` in shapes**: `(::Order).inside(order)` lists the values of declared types in a value, with their type, their JSON, where they are, and a `value` for `callHeld`.
- **Comparing texts**: `<`, `<=`, `>` and `>=` take two texts, such as `"Ana" < "Ben"`, so lists can be sorted by a name. The order is that of the Unicode code points, the same everywhere: capital letters come before small ones, and "é" after "z". Members of an enum have no order, so comparing them stays an error.
- **`@caja/collections`**, a new package: sets, dictionaries with any key, stacks, queues and priority queues, and functions for lists such as `filter`, `sortedBy`, `distinct` and `groupBy`.
- **Domains over HTTP**: with `exposeHTTP(shop)` in the code, the program answers `GET /describe` and `POST /verify/Order`, `/run/totalOf` and `/generate/Order` with JSON, and agents over MCP at `/mcp`. Only this machine can reach it. `host: "0.0.0.0"` opens it for others, who need the token in `CAJA_ORACLE_TOKEN`, unless it has `isPublic: true`. Other websites are always refused.
- **Who can reach a server**: `http.listen` takes `host`, `tokenVariable`, `isPublic` and `onlyOwnSite`. Without them it's open to everybody, as before.
- **`http.reportErrors(seconds)`** is middleware that answers a failure, or a request that takes too long, with status 500 and the error as JSON.
- **Tools for agents over HTTP**: `router.post("/mcp", mcp.handler(tools))` offers what `mcp.listen` does as a route of a server.
- **Three complete models** in `domain/examples`: trips, accounting and orders, each with laws, a universe to start with, and questions and answers.
- **`verify` tells more**: rules about a part of the data, such as the items of an order, and about a union that it belongs to are listed as not checked, with what they need.
- **More in shapes**: `id` and `resultId` tell types with the same name apart, `parts` lists the types inside of one, and `effects` lists what a function does outside of the program.
- **Watching**: `caja run --watch` and `caja listen --watch` start the program again when the script or a module that it imports changes. If the new code doesn't compile, the error is shown and the last program keeps running.
- **Generic types of a module** can be written with their type arguments, as in `reflection.Shape<Order>`.
- **Default values for parameters**: `const greet = fn(name: String, greeting: String = "Hello") -> String { ... }` can be called as `greet("Ana")`. A default can use constants, functions and the parameters before it, and is worked out at each call that needs it. Named arguments may skip parameters that have one, and a block always goes to the last parameter. They belong to a function declared with `let` or `const`: used as a value, it needs all of its arguments.
- **Blocks without parentheses**: `rules { ... }` means `rules() { ... }`, for any function whose name starts with a lowercase letter.
- **`http.tryParseJSON`** gives `nil` for text that isn't a JSON object, so that a server can answer with status 400. `http.parseJSON` still stops with an error.
- **`if` as a value**: `let shipping = if (total >= 100) { 0 } else { 7.9 }`. The value is the last expression of the branch that runs. Both branches must have the same type, unless the place asks for a union.
- **`else if`**.
- **Dates can be compared** with `<`, `<=`, `>` and `>=`.
- **Trailing commas** in arrays and calls, as in structs, maps and enums.
- **Arrays and maps of a union**: `let pets: [Pet] = [Cat { ... }, Dog { ... }]`.
- **Short lambdas know their types**: in `query.map(lines, line => line.total)`, `line` has the type of the items, and the function can return a struct.
- **`caja check`**: shows which lines of a script and its modules print, read the clock, use random numbers or files, or talk to the network, without running it. It also says whether the result is the same each time. `--json` is for programs.
- **Clean stop**: on Ctrl+C or `SIGTERM`, `caja` started through npm now waits for the program to finish.
- **Code folding for `#region`/`#endregion`** in the language server and the VS Code extension.
- **`caja init` installs npm dependencies** for any project type whose template has a `package.json`, and now creates nested template folders.

### Changed
- **Breaking: `caja encode` and `caja decode` are gone.** To share a program, build it with `caja build`, or send its source.
- **Breaking: `and`, `or` and `xor` can't be mixed without parentheses.** `a or b and c` meant `(a or b) and c`, but most languages read it as `a or (b and c)`. The error shows both ways to write it.
- **Breaking: a type parameter is a type of its own.** In `fn<T>(a: T, b: T)`, things like `a < b`, `a + 1`, `if (a)`, `list[a]` and `let n: Number = a` compiled, and then failed for most types. Now they're compile errors. A `T` can be passed on, kept in lists and structs, compared with `==`, and put into a text with `"${a}"`. For anything else, take a function that does it, as `sortedBy` of `@caja/collections` does.
- **Breaking: every call says what the type parameters stand for.** The arguments say it, or the place of the result, as in `let names: [String] = none()`. If nothing does, as in `let names = none()`, that's a compile error now, which asks for `none::<String>()`. A generic function as an argument takes its types from the other arguments, so `let c: String = apply(1, same)` is a compile error too. It compiled before, and failed while running.
- **Breaking: imports are no longer re-exported.** A module exports only what it declares. To forward a name, declare it (`let registerRoutes = router.registerRoutes`, or `type MyPoint Point` for a type). An imported `enum` cannot be forwarded this way, so import it from the module that declares it.
- **Breaking: programs run on the Caja runtime.** `run`, `build`, `serve` and `listen` use it. Caja no longer turns programs into Go, or downloads a Go toolchain, and `--emit-go` is gone. Results can differ. The most important differences:
  - A `Number` is an exact decimal with 34 digits, so `0.1 + 0.2` is `0.3`.
  - Mistakes that gave a wrong value now stop the program with an error: a missing map key, division by zero, a number that isn't whole where one is needed. `cast.to(data["age"], 0)` still gives the fallback for a missing key.
  - `time.format` and `time.parse` use patterns such as `YYYY-MM-DD`.
  - `date.today()` and all instants are in UTC.
- **Breaking: `?` belongs to the type right before it.** `fn(Number) -> Person?` is a function that may return `nil`, and `map[String]Person?` a map whose values may be `nil`. Before, both meant that the function or the map itself may be `nil`, which is now `(fn(Number) -> Person)?` and `(map[String]Person)?`.
- **Breaking: an array, map or function that may be `nil` has to be checked** before `list[0]` or `call()`. `order?.tags[0]` still works, and its type now says that it may be `nil`.
- **Breaking: a function can only stand for another if it takes every argument the other takes.** One that takes a `Person` was accepted where a `fn(Person?)` was needed, and failed when it got `nil`. The other way around, which is safe, was refused.
- **Breaking: every `return` is checked.** Only the last one of a function was, so an early `return nil` or a value of another type passed the compiler and failed later. A variable whose type can't be `nil` can't start as `nil` either.
- **Going through a list takes linear time.** `array.tail`, `array.pop` and `array.slice` no longer copy a long list, so `@caja/query` goes through 80,000 items in 0.2 seconds instead of 107.
- Errors in a module name its file, and no longer cause others in the file that imports it. `key not found` says which key, and `index out of range` which index.
- `caja run` now accepts programs that use `doc.write`.
- `caja build` no longer leaves an executable next to a web app, only `dist/`.
- **Breaking: only `log` prints.** `caja run` no longer prints the value a script returns or ends with. Use `log.info` to see it.
- **Breaking: a function can't use a variable around it that changes.** This was already an error for variables of the top level. It now also is for those of an enclosing function that are assigned again, written into, moved or `active`, and for functions that are replaced later. Pass the value as a parameter, or copy it into a `const` first.
- **Breaking for anyone building from `develop`** (none of these were in a tagged release):
  - The `page` module is now `doc` (`doc.write`).
  - The `static-page` project type is now `web-app`. Update `cajaproj.yml` by hand.
  - WebAssembly output and the `browser` module are gone. Use `@caja/ui` with `@caja/js` for behavior in the page.

### Fixed
- With `--watch`, a server whose standard input was closed ended when its program failed. Now it waits for a change.
- **Recursion after `and` and `or`** isn't refused any more as recursion that never ends: `return isEmpty(list) or (isSmall(list[0]) and areSmall(array.tail(list)))`.
- **`lines = []` with structs**: an empty list or map could not be assigned to a variable, a field or an item that holds structs, unions or enums.
- Importing a module and one of its functions separately made a method call such as `3.add(1)` ambiguous.
- Two structs with the same name in different modules counted as the same type, and the program failed to start. Mixing them up is now a type error.
- `import { domain } from "./domain"` failed because the module and its member have the same name, and `import * from "./domain"` left that member out. The name now means the member.
- `http.ok`, `http.notFound` and the other functions that make a response can be used as values.
- An `active` variable was rejected almost everywhere a plain value is expected: as an argument, in a pipe, in an assignment, as a struct field, and in `return`. A copy of one (`let y = x`) also counted as active.
- An expression whose value isn't used, such as `a + 1` on its own line, failed in `go build`.
- A date literal, or a `date.parse` call, anywhere other than a top-level variable failed to build with `undefined: parseDate`.
- `and`, `or` and `xor` passed type checking but failed in `go build`.
- A recursive function that was not tail-recursive, or that passed itself as a value, failed to compile.
- In an imported module, a parameter or local with the same name as a top-level binding could resolve to the top-level one.
- A nested import was resolved against the entry script's folder instead of the importing module's.
- Struct fields and map pairs were evaluated in a random order, which could also reject a valid use of `move`.
- `array.push(move box.items, 1)` also changed `box`, and moving one of two variables that share an array changed the other.
- Writing through `?.` crashed when the value was nil. It now does nothing.
- Constraints were only checked in `let` and `const`. They now also work for arguments, results, assignments, fields and elements, and on `Number`, `String` and `Boolean`.
- Changing a struct inside a copied generic struct also changed the original.
- A `memo` function declared inside another function failed to compile.
- `map.containsKey` and `map.delete` failed to compile with a struct as the key.
- Two different files imported by the same relative path replaced each other. One file imported by two paths ran twice.
- Writing an element of an `active` array or map didn't update what depends on it, and the type of the new value wasn't checked.
- Names such as `go`, `range` or `strings` failed to compile, because they mean something in Go.
- A program whose only use of `http` was `http.parseJSON` failed to compile.
- `http.toJSON` and `http.json` wrote dates and instants as `{}`. `date.today()` was never equal to the same day written as a literal.
- **`date.parse` stops with an error for invalid text** instead of returning January 1 of the year 1.
- Built-ins used as values, such as `apply(string.toUpper, "a")`, failed to compile.
- `cast.to` with a struct that can be nil failed to compile.
- `cast.to(nil, "none")` returned `<nil>`, and arrays, maps and instants became text in Go's format.
- `async` failed to compile when only functions used it, or with a function that returns nothing. So did a stream with a stage that returns nothing.
- An error inside a task or a stream named the line of the `async` or the stream, not the line that failed.
- A task could see changes made to its variables after the `async`. It now gets the values they had at that point.
- **`==` compares arrays, maps and structs by content.** It used to compare where they are in memory, so `[1, 2] == [1, 2]` was false. Functions can be compared too, by identity.
- A variable that nothing uses failed to compile inside a function.
- `log.export` printed arrays and maps as `{"Data":[1,2]}`. It now prints the same JSON as `http.toJSON`.
- A program that only used `math.rand` from `math` failed to compile.
- A `memo` function returned the wrong result for structs with functions in them, and didn't keep the results of its tail calls.
- Generic functions can use the rest of the top level, take and return generic structs, be declared inside other functions, and get another name (`let size = array.len`). All of these failed to compile.
- Generic functions can take functions as arguments, be used as values with their types (`same::<Number>`), and use the variables around them.
- Arithmetic, comparisons, conditions and indexes accepted a value that can be nil, such as `p?.x + 1`, and then failed to compile. It is now a type error. Use a safe pipe, as in `p?.x ?> inc`.
- `Box<Number>` was accepted as a `Box<String>` and then failed to compile. It is now a type error.
- A `T?` in a generic struct or function failed to compile.
- An empty array or map failed to compile in a struct field, inside another array, or as the argument of a generic function.
- A safe pipe into a function that returns a number, a string, a boolean or nothing failed to compile.
- An active variable failed to compile in an array or map literal, and when read through its module's name.
- A script that ends in an `if` failed to compile, and a struct returned by a function was rejected as a key in a map literal.
- The compiler crashed on a built-in used as a value inside a function.

## [v0.1.0-alpha.5] - 2026-08-29

### Added
- **VS Code Extension**: Introduced the official Caja VS Code extension with foundational syntax highlighting (PR #73).
- **Language Server Protocol (LSP)**: Implemented full LSP support inside the Caja CLI to bring advanced IDE features to the editor (PR #74).
  - **Live Diagnostics**: Real-time syntax and semantic error highlighting as you type.
  - **Hover Information**: Instantly view inferred types, struct layouts, and function signatures.
  - **Go to Definition (Cmd+Click)**: Navigate directly to variable, function, and struct definitions, including cross-file module navigation.
  - **Signature Help**: Display parameter hints and active parameter tracking while typing function calls.

### Performance & Architecture Optimizations
- **Single Worker Pattern**: The LSP safely processes requests sequentially per document, completely eliminating CPU spikes caused by overlapping parses on rapid keystrokes.
- **Early Context Cancellation**: Intermediate keystrokes instantly cancel mid-flight background validations, freeing up CPU resources for the most recent AST changes.
- **Lock-Free Fast Reads**: ASTs and Analyzers are safely cached using `sync.RWMutex`, allowing LSP operations like Hover and Go To Definition to read from memory in `O(1)` time without triggering expensive re-parses.

### Fixed
- **Parser Crash Fix**: Fixed a critical interface typed-nil bug in the parser that caused panics when evaluating incomplete statements (e.g., `let`, `const`, `return`, `import`, `type`).
- **Syntax Enforcement**: The parser now strictly enforces newlines between statements.

### Documentation
- Created this comprehensive human-readable root `CHANGELOG.md` to document all notable changes across alpha releases.
- Standardized the VS Code extension's `CHANGELOG.md` to adhere to the "Keep a Changelog" format.

## [v0.1.0-alpha.4] - 2026-08-27

### Added
- **Encode & Decode Commands**: Added new `encode` and `decode` commands to the CLI, along with updated help documentation and test coverage (PR #71).

## [v0.1.0-alpha.3] - 2026-08-24

### Added
- **Node Modules Support**: Introduced support for requiring and using node modules directly within Caja scripts (PR #69, #70).
- **Documentation**: Added a comprehensive `README.md` to document the language and its tooling (PR #63).
- **Open Source License**: Added the MIT License to the project (PR #68).

### Fixed/Changed
- Tweaked the NPM deployment pipeline in GitHub Actions (removed provenance flag and adjusted workflows) (PR #62, #63, #66).

## [v0.1.0-alpha.2] - 2026-08-18

### Added
- **CLI Versioning**: Added a `--version` flag to the `cajac` CLI (PR #57, #58).

### Fixed/Changed
- **Pipeline Fixes**: Fixed the NPM publish GitHub Actions pipeline and upgraded the deployment Node version to 24 (PR #59, #60, #61).
- **Gitignore**: Allowed `npm/bin` in `.gitignore` (PR #57).

## [v0.1.0-alpha.1] - 2026-08-18

This was the monumental initial release of the Caja Language, laying down the fundamental compilation pipeline, language features, and standard library.

### Core Architecture
- **Pipeline Implementation**: Built the core Lexer/Tokenizer, Pratt Parser, Semantic Analyzer, and Tree-Walking Evaluator (PR #2, #4, #5, #12).
- **Refactoring & Scoping**: Refactored the compiler into an encoder and introduced block scoping (PR #13, #14).
- **NPM Integration**: Configured initial GitHub Actions for deploying the `cajac` CLI to npm (PR #1, #55).

### Language Features
- **Data Types & Structures**: Implemented Primitives, Arrays, Native Dictionary Maps, Structs, and Date types (PR #17, #22, #40, #44).
- **Advanced Typing**: Introduced Generics (for functions, structs, and aliases), Nullable Types, and a `Nothing` type for implicit returns. Enforced generic constraints and removed the permissive `Any` type (PR #40, #47, #50, #53).
- **Immutability & Purity**: Enforced deep immutability and function purity inside the semantic analyzer (PR #54).
- **Functions & Flow**: Added support for Higher-order functions, Inline arrow functions, Recursive functions with Tail Call Optimization, and declarative `if-else` expressions (PR #11, #15, #18, #19, #20, #48).
- **Variable Modifiers**: Introduced `let`, `const`, and `private` access modifiers (PR #13, #37, #38).
- **Operators**: Implemented the data-first pipe operator (`|>`), boolean logic (`and`, `or`, `xor`), prefix operators, exponential (`^`), and modulo (`%`) (PR #9, #10, #28, #29, #33, #52).

### Standard Library (Built-ins)
- **Math**: Added the `math` module with constants (like `PI`), functions, and `math.rand()` (PR #31, #35, #43).
- **Strings & Dates**: Added robust string manipulation and date processing functions (PR #26, #27).
- **Casting**: Implemented the `cast` module for safe type conversions (PR #46).
- **Collections**: Added polymorphic array functions and `map.delete` for dictionaries (PR #24, #49).
- **Logging**: Added the `log` module for console outputs (PR #36).
- Migrated many built-in modules to use the new Generics system (PR #51).
