# BUG-8: two files imported by the same relative path replace each other

- **Fixed in:** `10d3a66` (fix(analyzer): identify an imported file by its location)
- **Where:** `internal/pipeline/analyzer/analyzer.go` (`moduleID`), `internal/pipeline/environment/environment.go`, `internal/pipeline/compiler/transpiler.go` and `internal/lsp/lsp.go`
- **Tests:** `TestFilesImportedByTheSamePathStayApart` and `TestFileImportedByTwoPathsRunsOnce`

## The bug

`import "./helper"` means a different file in each folder. The compiler found the right file, but then kept it under the text of the import. The second `./helper` it loaded replaced the first one, with no error, so a program could run with the wrong code.

The opposite also went wrong. One file imported by two different paths was treated as two files.

## When it happens

**1. A file with the same name in two folders:**

```caja
// helper.caja
let who = fn() -> String { return "root" }

// lib/helper.caja
let who = fn() -> String { return "lib" }

// lib/tool.caja
import "./helper"
let name = fn() -> String { return helper.who() }

// main.caja
import "log"
import "./helper"
import "./lib/tool"
log.info("root", helper.who()) // printed "lib", should be "root"
log.info("lib", tool.name())
```

**2. Two paths that only differ in punctuation.** `./a-b` and `./a_b` gave the same names in the generated Go, so they didn't build together.

**3. One file imported by two paths**, such as `./counter` from `main.caja` and `../counter` from `lib/tool.caja`. Its top-level code ran twice, and a struct from one import wasn't the same type as the struct from the other.

## The solution

A file is now identified by where it is on disk. The first time a file is imported, it gets an ID: the path in the import, plus a number if that ID is already taken. Everything that belongs to the file, such as its code, its types and the names in the generated Go, is kept under that ID. Symbolic links are followed, so a linked package is one file too.

The check for circular imports uses the same ID, so two files that share a relative path are no longer mistaken for a circle.

"Go to definition" in the editor now uses the real location of the file instead of rebuilding it from the import.
