# Caja CLI

[![NPM Version](https://img.shields.io/npm/v/@caja/cli?style=for-the-badge&logo=npm)](https://www.npmjs.com/package/@caja/cli) [![Official Docs](https://img.shields.io/badge/docs-cajalang.com-orange?style=for-the-badge)](https://www.cajalang.com)

A command-line interface for the Caja language. The `caja` CLI allows you to execute `.caja` scripts, as well as encode and decode them into transportable token strings.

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

### 3. Build a Program
Compile a script to a single executable. It needs neither Caja nor anything else on the machine it runs on.

```bash
caja build -f <file.caja>
```
- `--os`, `--arch` (Optional): Build for another system: `linux`, `darwin` or `windows`, on `amd64` or `arm64`.
- `--emit-il` (Optional): Also write the program in Caja's readable intermediate language, which `caja start <file.cajail>` runs.

### 4. Encode a Script
Encode a `.caja` script file and its dependencies into a single base64-like token string.

```bash
caja encode -f <file.caja>
```
- `-f, --file`: The path to the script to encode.

### 5. Decode a Token
Decode a token string back into its original `.caja` script modules and save them to a directory.

```bash
caja decode <token> -o <output_dir>
```
- `-o, --output`: Directory path to save the decoded scripts (use `-o .` for the current directory).

### 6. Check Version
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
