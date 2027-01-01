# Caja CLI

[![NPM Version](https://img.shields.io/npm/v/@caja/cli?style=for-the-badge&logo=npm)](https://www.npmjs.com/package/@caja/cli) [![Official Docs](https://img.shields.io/badge/docs-cajalang.com-orange?style=for-the-badge)](https://www.cajalang.com)

A command-line interface for the Caja language. The `caja` CLI runs `.caja` scripts and compiles them to executables.

## Installation

You can install the Caja CLI globally using npm:

```bash
npm install -g @caja/cli
```

## Usage & Commands

### 1. Run a Script
Parse and evaluate a `.caja` script file to execute it.

```bash
caja run -f <file.caja>
```
- `-f, --file`: The path to the `.caja` script file.
- `-e, --export` (Optional): File name to export log values to (e.g., `data.csv`).
- `-w, --watch` (Optional): Start again whenever the script or a module that it imports changes, until you press Ctrl+C. Each start runs the whole script again, including its requests and the files it writes. `caja listen` has it too, and keeps the last working server if the new code doesn't compile.
- `--trace` (Optional): Show each call, decision and value of the run on standard error, to see where a result comes from. `--trace=json` writes it as JSON lines, for programs. `caja start` and `caja listen` have it too.
- `--explain` (Optional): Like `--trace`, but only show what led to each logged value and to a failure. This answers "why is this the result?". `--explain=json` is for programs.
  - `--trace-file <path>`: Write it to a file.
  - `--trace-only <function>`: Leave out what happens in other functions.
  - `--trace-limit <count>`: The highest number of events. The default is 10000, or 200000 with `--explain`.

Both contain the values that a program handles, **including passwords and personal data**. Look at them before you share them.

- `--record <path>` (Optional): Keep everything that the script learns from outside: the time, random numbers, and what comes from the network.
- `--replay <path>` (Optional): Run the script with what was recorded instead. It writes no files, sends no requests and doesn't wait.

```bash
caja run -f report.caja --record monday.cajarec
caja run -f report.caja --replay monday.cajarec --trace
```

This repeats a failure that happened once, or shows what a change to the script makes different. The exit code is 3 if anything is. `caja start` and `caja listen` have both options too. A recording holds requests, answers and logs, so keep it as safe as those.

- `-- --<name> <file>` (Optional): Give the script a file that it asks for with `options.file("name")`, as in `caja run -f shop.caja -- --data prices.json`. An executable takes the same: `./shop --data prices.json`.

### 2. Check what a Script Touches
Show each line of a script, and of the modules it imports, that does or learns something outside of the script. It doesn't run the script.

```bash
caja check -f <file.caja>
```
```
http  prices.caja:4  let answer = client.get("/prices")
log   main.caja:9    log.info("total", total)

Its result can depend on what is outside: http.
```
- `--json` (Optional): Write the result as JSON.

It only reports. To run a script that you don't trust, use a container or another sandbox.

### 3. Ask a Script about its Domains
A script that says with [`@caja/domain`](domain/README.md) which concepts, rules and actions belong together can answer questions about them.

```bash
caja ask -f <file.caja> describe
caja ask -f <file.caja> verify <concept or rule> <data>
caja ask -f <file.caja> run <action> <data>
caja ask -f <file.caja> generate <concept>
caja ask -f <file.caja> universe <file.json>
```
```
$ caja ask -f accounting.caja verify BalanceSheet '{"assets": 5, "liabilities": 1, "netWorth": 1}'
Not valid. It breaks 1 rule:
  balances: Assets must equal liabilities plus net worth
```
- `<data>` is JSON, or `-` to read it from standard input. `--file <path>` after the question reads it from a file.
- `--json` (Optional): Write the answer as JSON.
- `-w, --watch` (Optional, before the question): Ask again whenever the script changes.

`caja ask -f <file.caja> help` shows the other options. The exit code is 4 if the data breaks a rule, and 2 if the question can't be answered. An executable from `caja build` answers the same questions: `./accounting describe`.

A script or executable that others can ask also keeps a universe while it runs: valid sample data, which they can use and add to. With `caja run --watch`, that stays when the code changes. See [Laws and universes](domain/README.md#laws-and-universes).

Agents can ask too, over MCP on standard input and output, if the script says so in its last line:

```caja
exposeMCP(finance)
```

For Claude Code:

```bash
claude mcp add accounting -- caja run --watch -f /path/to/accounting.caja
```

With `--watch`, the agent stays connected when you change the script, and always gets answers from the current code. For an executable, the command is only its path.

With `exposeHTTP(finance)`, the program answers other programs over HTTP, and agents at `/mcp`. The [package's README](domain/README.md) has the requests, and how to open it for others.

A program without domains can offer its functions too, as tools:

```caja
import "mcp"

const toCelsius = fn(fahrenheit: Number) -> Number { return (fahrenheit - 32) * 5 / 9 }

mcp.listen([
	mcp.tool(::toCelsius, "Converts a temperature from Fahrenheit"),
])
```

The command for the agent is `caja run -f <file.caja>` here too, with or without `--watch`, or the executable. `log` writes to standard error in such a program.

### 4. Build a Program
Compile a script to a single executable. It needs neither Caja nor anything else on the machine it runs on.

```bash
caja build -f <file.caja>
```
- `--os`, `--arch` (Optional): Build for another system: `linux`, `darwin` or `windows`, on `amd64` or `arm64`.
- `--emit-il` (Optional): Also write the program in Caja's readable intermediate language, which `caja start <file.cajail>` runs.

### 5. Test a Script
Run every script whose name ends with `.test.caja`, in this folder and below it. [`@caja/test`](test/README.md) has the functions to write them with.

```bash
caja test
caja test cart.test.caja
```
```
ok      cart.test.caja
failed  shop/prices.test.caja
    [ERROR] failed Prices: a discount is taken off the price
        expected 99, got 100
    error: 1 of 1 tests failed

1 of 2 files failed
```
- `-v, --verbose` (Optional): Show what the tests print also if they pass.

The exit code is 1 if a script fails: with `program.fail("reason")`, with another error, or because it doesn't compile.

### 6. Release a Program
Make the same executable as `caja build`, but only if all tests of the program pass. Use it for a program that others rely on.

```bash
caja release -f <file.caja>
```

- **Its tests** are the `*.test.caja` files that import one of its modules, directly or through others. They are in the folder of the script, or of `cajaproj.yml`, or below. There has to be at least one.
- **Each test has to mean something:** it has to be able to fail, and can't depend on the time, random numbers or the network. So keep `exposeMCP(...)` and `http.listen(...)` out of the modules that you test.
- **No option skips the tests.** `caja build` makes an executable without them.
- `--timeout` (Optional): How long all tests together may take, such as `5m`. One minute if left out.
- `--os`, `--arch`, `--emit-il` (Optional): As for `caja build`.

A program with domains says at the end of `describe`, and to agents, whether it is a release or a draft.

### 7. Check Version
Retrieve the currently installed version of the Caja CLI.

```bash
caja --version
```

## Example Script

::: tip
Before running this script, make sure to install the std and query packages:

npm install @caja/std
npm install @caja/query
:::

Create a file named `test.caja`:

```caja
import "@caja/std"
import "@caja/query"

let isEven = fn(x: Number) -> Boolean {
    return x % 2 == 0
}

let powerTwo = fn(x: Number) -> Number {
    return x ^ 2
}

let add_numbers = fn(acc: Number, current: Number) -> Number {
    return acc + current
}

let result = std.range(1, 10)
    |> query.filter(isEven) 
    |> query.map(powerTwo)
    |> query.reduce(add_numbers, 0)

return result
```

Run it using the CLI:

```bash
caja run -f test.caja
```

### Extension-Function ("UFCS") Syntax

Any function whose first parameter's type matches a value's type can be
called as if it were a method on that value — a builtin module's function,
a function exported by one of your own imported `.caja` modules, or a
plain top-level function declared in the same file:

```caja
import "array"

let numbers = [1, 2, 3]
let updated = numbers.push(4) # same as array.push(numbers, 4)

let double = fn(x: Number) -> Number { return x * 2 }
let ten = 5.double()          # same as double(5) — works for your own functions too
```

This includes your own struct types, so extension functions read like methods:

```caja
type Point struct { x Number, y Number }

let mag = fn(p: Point) -> Number { return p.x + p.y }

let p = Point { x: 1, y: 2 }
let m = p.mag()               # same as mag(p)
```

If the struct already has a function-typed field of that name, both stay
available and the call picks by argument count, then by argument types — so a
field `scale fn(Number)` and a function `scale(p: Point, f: Number, o: Number)`
coexist, and `p.scale(2)` calls the field while `p.scale(2, 3)` calls the
function. Only a genuinely indistinguishable pair — the same parameter list —
is rejected, with a suggestion of how to say which one you meant.
