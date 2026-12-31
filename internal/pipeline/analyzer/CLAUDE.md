# analyzer

## Purpose

Semantic analysis for Caja: scope resolution, type inference/checking, purity enforcement, move-semantics tracking, and import resolution. It's the stage between parsing (syntax) and generating IL — `il` cannot run without a fully-executed `Analyzer`, because it reads the types from the analyzer's symbol table.

## Integration

- **Imports:** `internal/pipeline/ast`, `internal/pipeline/lexer`, `internal/pipeline/environment`, `internal/pipeline/modules` (to load imported `.caja` files during import resolution).
- **Depended on by:** `internal/pipeline/il` (reads the symbol table via `analyzer/symbol`), `internal/lsp` (runs its own analyzer per document for hover/definition/completion), and `internal/script` (`ParseWithDir`).
- Its own `symbol` subpackage (see [[symbol/CLAUDE.md]]) defines the symbol-table type hierarchy this package produces and that `il` consumes directly.

## How it works

- `New(*environment.Environment) *Analyzer` constructs an analyzer bound to a global environment; `(*Analyzer).Run()` walks the AST.
- Diagnostics: `.Errors()`, `.DiagnosticErrors()`. Lookups: `.GetSymbol()`, `.GetDefinition()` (used by the LSP for go-to-definition), `.GlobalScope()`, `.GlobalEnv()`.
- **Function purity enforcement**: a function body cannot mutate anything from an enclosing scope, and can only read what never changes there: constants, parameters, and variables of an enclosing function that nothing assigns, writes into or moves (`purity.go`). Variables of the top level must be constants, except for functions. `pushFunctionBoundary`/`currentFunctionBoundary` (in `scope.go`) track this — a boundary caps *redeclaration* lookups at the function edge but does not cap general read lookups, so purity violations are actively checked rather than structurally prevented by scoping alone.
- **Move-semantics tracking**: `markVarMoved` plus snapshot/restore/union logic tracks which variables have been moved-from, unioning move state across branches (e.g. both arms of an `if`) so a variable moved in only one branch is correctly flagged as possibly-moved after the branch merges.
- **Checks for nil** (`narrowing.go`): `present` has the variables that can't be nil at the current point although their type is `T?`, because of an `if`, an `and`/`or` or an assignment before it. Branches start from a copy and are merged with `inBoth`, leaving out a branch that returns. An identifier read there gets the type `T`, and `IsCheckedForNil` tells the IL generator, whose register still has the type `T?`. A new construct that runs its parts conditionally, or later, has to handle `present` too.
- **`Equals` has a direction**: `wanted.Equals(given)` tells whether a `given` can go where a `wanted` is needed. A constrained value fits its base type, but not the other way around. For the parameters of a function type, the direction is reversed (`accepts` in `symbol/function.go`).
- **Default values belong to a declaration, not to a type**: `ScopeEntry.Function` and `ModuleSymbol.Functions` have the literal of a declared function, and `FunctionSymbol` doesn't, so a copy of the function has no defaults. `resolveCallArguments` puts an `ast.DefaultArgument` where a call leaves something out, and `il` turns it into a call of the function for that default.
- **Shapes** (`shape.go`): `ShapedBy` tells `il/shape.go` which type or function a `::name` stands for. Only a function with a literal in its `ScopeEntry` has a shape.
- **Annotations** (`annotation.go`): `analyzeAnnotations` runs before the declaration below them, so an annotation can't use it. The call is analyzed like any other, then its arguments must be fixed and its result a struct. Whether it is pure is checked in `il/annotation.go`, which has the effects. `analyzeFindConstants` types `reflection.constants::<T>()`, and `il/constants.go` finds them.
- **Shared memory** (`shared.go`): `reportSharedUse` looks at the type of every expression, and refuses one that is a `SharedSymbol` anywhere but in `sharedPlace`: the value of a constant at the top level, and the first argument of `shared.read` and `shared.update`. So nothing else has to know that type. That the function of an update only computes is checked in `il/shared.go`.
- **Import resolution** (`analyzeImportStatement`) is recursive and stateful: each imported module gets a brand-new `Analyzer` + `Environment`, a `loading` map is shared across the whole import chain to detect circular imports, and results are cached in `globalEnv.ModuleAnalyzers` / `globalEnv.ModuleASTs` — `il` reuses these caches rather than re-resolving imports itself.
- **Type scoping**: types are tracked in a `types` stack kept in lockstep with the value-scope stack, giving real lexical scoping to type declarations, not just a flat global type table.

## Gotchas / invariants

- **An import is a local binding, never a re-export.** `buildModuleSymbol` (via `isImportedBinding`/`isImportedType`) keeps every imported name out of the module's export set: named imports and wildcard members (`ScopeEntry.IsImport`), the module alias itself (identified by its `*symbol.ModuleSymbol` type, since it's declared via plain `declare`, *not* `declareImport`, so `IsImport` is false for it), and named-imported types (`importedTypes`, the type-scope mirror of that flag). This is what stops a module's public surface from becoming the transitive closure of its dependencies — without it, `a` importing `b` could reach `b.c.value` and chain to arbitrary depth. Matches Go and ES modules; Python's implicit re-export is the outlier. To deliberately forward a name, a facade *declares* it — a real declaration is the module's own and so is exported normally. Both sides have this escape hatch: `let registerRoutes = router.registerRoutes` for a value, and the type-alias form `type MyPoint Point` (no `=`; see `tests/type_alias_simple.caja`) for a type.
- **A module's own name gives way to its members** when the import only asks for members and has no `as` (`ScopeEntry.IsImplied`, set by `declareModule`). `import { domain } from "./domain"` binds the function. Without such a clash, `domain.other` still works.
- Import cycles are only caught because the `loading` map is *shared* across the recursive per-module analyzer instances — if you refactor import resolution to not thread that map through, circular-import detection silently breaks.
- `ModuleAnalyzers`/`ModuleASTs` caches populated here are read later by `il` — if you change when/how they're populated, check `il/link.go` too.
