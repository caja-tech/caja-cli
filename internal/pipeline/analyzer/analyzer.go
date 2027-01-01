package analyzer

import (
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"caja-cli/internal/pipeline/lexer"
	"caja-cli/internal/pipeline/modules"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Analyzer performs semantic analysis on an AST.
// It manages variable scopes and tracks semantic errors such as
// undeclared variables and variable redeclarations.
type Analyzer struct {
	ctx                 context.Context
	scopes              []map[string]ScopeEntry
	types               []map[string]symbol.Symbol
	functionBoundaries  []int
	diagnosticErrors    []ast.DiagnosticError
	nodeSymbols         map[ast.Node]symbol.Symbol
	nodeDefinitions     map[ast.Node]lexer.Token
	nodeDefinitionFiles map[ast.Node]string
	nodeImportedFiles   map[ast.Node]string
	functionDepth       int
	captures            []capture           // see purity.go
	changes             map[variable]change // the first one of each variable
	present             present             // see narrowing.go
	checkedForNil       map[*ast.Identifier]bool
	assignments         int // how many there were so far
	globalEnv           *environment.Environment
	cache               map[string]*Analyzer
	loading             map[string]bool
	importedModuleIDs   map[*ast.ImportStatement]string
	privates            map[string]bool
	unwrappedPipeArgs   map[ast.Node]symbol.Symbol
	expectedTypeStack   []expectation
	// returns has an entry for each function around what is analyzed.
	returns            []functionReturns
	streamStageTypes   map[*ast.StreamPipeExpression]symbol.Symbol
	memoBindingAllowed bool
	topLevelAwaitAsync map[ast.Node]bool
	// sharedPlace is the one expression that may be a shared value right now.
	sharedPlace      ast.Expression
	resolvedCallArgs map[*ast.CallExpression][]callArgSource
	// shapes has what each :: stands for.
	shapes map[*ast.ShapeExpression]Shaped
	// nodeFunctions has the literal of the function that a name stands for, as
	// in its ScopeEntry.
	nodeFunctions map[ast.Node]*ast.FunctionLiteral
	// typeDeclarations remembers where each named type was declared, giving
	// go-to-definition on a type reference something to point at. Keyed by name
	// rather than threaded through declareType because generic parameters and
	// imported types have no declaration site in this file.
	typeDeclarations map[string]typeDeclSite
	// wildcardTypes is the type-scope mirror of ScopeEntry.WildcardModules:
	// type name -> the bound module names that wildcard-imported it. A flat
	// map is safe because imports are rejected inside blocks and forced to the
	// top of the file, so wildcard types only ever land in a.types[0].
	wildcardTypes map[string][]string
	// importedTypes marks type names brought in by a named import
	// (`import { Point } from "mod"`), so buildModuleSymbol can keep them out
	// of this module's export set - the type-side counterpart of the IsImport
	// check on ScopeEntry. Flat rather than a stack for the same reason
	// wildcardTypes is.
	importedTypes map[string]bool
	// typeOrigins has the module that declares each type imported by name or
	// wildcard.
	typeOrigins map[string]string
	// reportedAmbiguousTypes dedups the type-side ambiguity error: several
	// statements resolve the same annotation more than once, and the analyzer
	// tests assert an exact error count.
	reportedAmbiguousTypes map[string]bool
	// propertyCallSites marks a *ast.PropertyExpression as being the
	// immediate Function of an enclosing CallExpression, set by
	// analyzeCallExpression before it analyzes n.Function. UFCS resolution in
	// analyzePropertyExpression only fires when this is true, so a bare
	// non-call reference (`let f = list.push`) stays rejected exactly as
	// before — UFCS is call-syntax sugar only.
	propertyCallSites map[*ast.PropertyExpression]bool
	// ufcsMatches records, for a PropertyExpression resolved via UFCS
	// (receiver.fn(...) sugar), the module path owning the function it
	// resolved to ("" for a same-file top-level function). Read by
	// analyzeCallExpression (to know the effective argument list includes
	// the receiver) and by the IL generator (via GetUFCSModulePath) to find
	// the right callee.
	ufcsMatches map[*ast.PropertyExpression]string
	// pendingOverloads records struct-receiver property calls where the
	// struct's own function-typed field and one or more UFCS candidates both
	// claim the name. analyzePropertyExpression cannot settle that — it can't
	// see the call's arguments — so it records the contest here and
	// analyzeCallExpression resolves it via resolveStructOverload.
	pendingOverloads map[*ast.PropertyExpression]*pendingOverload
}

// New creates and returns a new Analyzer with an initial global scope.
func New(globalEnv *environment.Environment) *Analyzer {
	globalScope := make(map[string]ScopeEntry)
	analyzer := &Analyzer{
		scopes:                 []map[string]ScopeEntry{globalScope},
		types:                  []map[string]symbol.Symbol{make(map[string]symbol.Symbol)},
		diagnosticErrors:       make([]ast.DiagnosticError, 0),
		nodeSymbols:            make(map[ast.Node]symbol.Symbol),
		nodeDefinitions:        make(map[ast.Node]lexer.Token),
		nodeDefinitionFiles:    make(map[ast.Node]string),
		nodeImportedFiles:      make(map[ast.Node]string),
		globalEnv:              globalEnv,
		cache:                  make(map[string]*Analyzer),
		loading:                make(map[string]bool),
		importedModuleIDs:      make(map[*ast.ImportStatement]string),
		changes:                make(map[variable]change),
		present:                present{},
		checkedForNil:          make(map[*ast.Identifier]bool),
		privates:               make(map[string]bool),
		unwrappedPipeArgs:      make(map[ast.Node]symbol.Symbol),
		expectedTypeStack:      make([]expectation, 0),
		streamStageTypes:       make(map[*ast.StreamPipeExpression]symbol.Symbol),
		topLevelAwaitAsync:     make(map[ast.Node]bool),
		resolvedCallArgs:       make(map[*ast.CallExpression][]callArgSource),
		nodeFunctions:          make(map[ast.Node]*ast.FunctionLiteral),
		shapes:                 make(map[*ast.ShapeExpression]Shaped),
		typeDeclarations:       make(map[string]typeDeclSite),
		wildcardTypes:          make(map[string][]string),
		importedTypes:          make(map[string]bool),
		typeOrigins:            make(map[string]string),
		reportedAmbiguousTypes: make(map[string]bool),
		propertyCallSites:      make(map[*ast.PropertyExpression]bool),
		ufcsMatches:            make(map[*ast.PropertyExpression]string),
		pendingOverloads:       make(map[*ast.PropertyExpression]*pendingOverload),
	}

	// Inject Nothing as a global builtin type
	analyzer.types[0]["Nothing"] = symbol.NewStructDefSymbol("Nothing", nil, make(map[string]symbol.StructFieldSymbol), "")

	return analyzer
}

// expectation is the type that a place asks for, and what is in that place.
type expectation struct {
	typ  symbol.Symbol
	node ast.Node
}

func (a *Analyzer) pushExpectedType(sym symbol.Symbol, node ast.Node) {
	a.expectedTypeStack = append(a.expectedTypeStack, expectation{sym, node})
}

func (a *Analyzer) popExpectedType() {
	if len(a.expectedTypeStack) > 0 {
		a.expectedTypeStack = a.expectedTypeStack[:len(a.expectedTypeStack)-1]
	}
}

func (a *Analyzer) peekExpectedType() symbol.Symbol {
	if len(a.expectedTypeStack) > 0 {
		return a.expectedTypeStack[len(a.expectedTypeStack)-1].typ
	}
	return nil
}

// expectedTypeOf returns the type that the place of node asks for, or nil. In
// contrast to peekExpectedType, it isn't that of something around node.
func (a *Analyzer) expectedTypeOf(node ast.Node) symbol.Symbol {
	if len(a.expectedTypeStack) > 0 {
		if last := a.expectedTypeStack[len(a.expectedTypeStack)-1]; last.node == node {
			return last.typ
		}
	}
	return nil
}

// analyzeExpecting analyzes a part of a literal, whose place asks for the type
// expected (nil if it asks for none).
func (a *Analyzer) analyzeExpecting(node ast.Node, expected symbol.Symbol) symbol.Symbol {
	if nullable, ok := expected.(*symbol.NullableSymbol); ok {
		expected = nullable.Underlying
	}
	a.pushExpectedType(expected, node)
	defer a.popExpectedType()
	return a.analyze(node)
}

func (a *Analyzer) WithContext(ctx context.Context) *Analyzer {
	a.ctx = ctx
	return a
}

// Run initiates the semantic analysis process starting from the given AST node.
func (a *Analyzer) Run(node ast.Node) {
	a.analyze(node)
}

// WriteErrors writes all encountered semantic errors.
func (a *Analyzer) WriteErrors(w io.Writer) {
	if a.HasErrors() {
		fmt.Fprintln(w, "Semantic errors found:")
		for _, err := range firstToFix(a.diagnosticErrors) {
			fmt.Fprintf(w, "\t- %s\n", err)
		}
	}
}

// firstToFix leaves out the errors that others may have caused: with errors in
// a module, only those count, since nothing is known about what it exports.
func firstToFix(all []ast.DiagnosticError) []ast.DiagnosticError {
	var inModules []ast.DiagnosticError
	folder, folderErr := os.Getwd()
	for _, err := range all {
		if err.File == "" || strings.HasSuffix(err.Message, "' has errors") {
			continue
		}
		if short, relErr := filepath.Rel(folder, err.File); folderErr == nil && relErr == nil && len(short) < len(err.File) {
			err.File = short
		}
		if !slices.Contains(inModules, err) {
			inModules = append(inModules, err)
		}
	}
	if len(inModules) > 0 {
		return inModules
	}
	return all
}

// Errors returns the list of semantic errors found during analysis.
func (a *Analyzer) Errors() []string {
	var errs []string
	for _, e := range a.diagnosticErrors {
		errs = append(errs, e.String())
	}
	return errs
}

// DiagnosticErrors returns the structured diagnostic errors.
func (a *Analyzer) DiagnosticErrors() []ast.DiagnosticError {
	return a.diagnosticErrors
}

// GetSymbol retrieves the semantic symbol evaluated for the given AST node.
func (a *Analyzer) GetSymbol(node ast.Node) (symbol.Symbol, bool) {
	sym, ok := a.nodeSymbols[node]
	return sym, ok
}

// GetStreamStageType retrieves the resolved per-item output type for a
// stream pipeline stage (the type of a single element flowing out of that
// |>>/?>> stage), as computed by analyzeStreamPipeExpression. Unlike
// GetSymbol on the same node (which, for the outermost stage, reflects the
// whole expression's array type), this always returns the unwrapped element
// type at that stage boundary.
func (a *Analyzer) GetStreamStageType(node *ast.StreamPipeExpression) (symbol.Symbol, bool) {
	sym, ok := a.streamStageTypes[node]
	return sym, ok
}

// AmbiguousWildcardModules reports the modules that wildcard-imported name
// when more than one did, making the bare form unusable until it is qualified.
// The LSP uses this to keep such names out of completions.
func (a *Analyzer) AmbiguousWildcardModules(name string) ([]string, bool) {
	if entry, ok := a.findVarSymbolInScope(name); ok && len(entry.WildcardModules) > 1 {
		return entry.WildcardModules, true
	}
	if origins, ok := a.wildcardTypes[name]; ok && len(origins) > 1 {
		return origins, true
	}
	return nil, false
}

// GetResolvedCallArguments retrieves the positionally-resolved argument list
// for a CallExpression that used named arguments (analyzeCallExpression
// resolves name: value pairs against the callee's declared parameter order
// and stores the result here only on full success) -- the IL generator
// uses this instead of the AST's own Arguments/NamedArguments, because calls
// in IL are positional.
func (a *Analyzer) GetResolvedCallArguments(n *ast.CallExpression) ([]ast.Expression, bool) {
	plan, ok := a.resolvedCallArgs[n]
	if !ok {
		return nil, false
	}

	// Read from the AST on every call rather than cached as expressions, so
	// that a pipe can swap Call.Arguments[0] in place and restore it.
	args := make([]ast.Expression, len(plan))
	for slot, src := range plan {
		switch {
		case src.parameter != "":
			args[slot] = &ast.DefaultArgument{Function: n.Function, Parameter: src.parameter}
		case src.namedIndex >= 0 && src.namedIndex < len(n.NamedArguments):
			args[slot] = n.NamedArguments[src.namedIndex].Value
		case src.positionalIndex >= 0 && src.positionalIndex < len(n.Arguments):
			args[slot] = n.Arguments[src.positionalIndex]
		default:
			return nil, false
		}
	}
	return args, true
}

// GetDefinition retrieves the token where the symbol in the given AST node was declared, and the file path.
func (a *Analyzer) GetDefinition(node ast.Node) (lexer.Token, string, bool) {
	tok, ok := a.nodeDefinitions[node]
	file := a.nodeDefinitionFiles[node]
	if file == "" && a.globalEnv != nil {
		file = a.globalEnv.FileName
	}
	return tok, file, ok
}

// typeDeclSite is where a named type was written.
type typeDeclSite struct {
	Token    lexer.Token
	FilePath string
}

// recordTypeDeclaration notes the source location of a type declaration.
func (a *Analyzer) recordTypeDeclaration(name *ast.Identifier) {
	if name == nil {
		return
	}
	file := ""
	if a.globalEnv != nil {
		file = a.globalEnv.FileName
	}
	a.typeDeclarations[name.Value] = typeDeclSite{Token: name.Token, FilePath: file}

	// The declaration's own name resolves to itself, exactly as a let/const binding does.
	// Without this a type's declaring occurrence has no definition recorded, so
	// find-references and rename started from the declaration would come back empty even
	// though every reference to it resolves fine.
	a.nodeDefinitions[name] = name.Token
	if file != "" {
		a.nodeDefinitionFiles[name] = file
	}
}

// IsDeclaredType reports whether a name denotes a type declared in this module. Renaming
// needs it because a type's declaring occurrence is a plain identifier, indistinguishable
// from a variable by node shape alone, and Caja requires type names to be capitalised.
func (a *Analyzer) IsDeclaredType(name string) bool {
	_, ok := a.typeDeclarations[name]
	return ok
}

// resolveTypeExpr resolves a positioned type annotation, additionally registering every
// named type it mentions so the language server can answer on them.
//
// Type annotations used to be plain strings, so no type reference anywhere in the
// language had a position and none of hover, go-to-definition, find-references or
// semantic tokens could resolve one. Routing annotation resolution through here is what
// connects `Money` in `let x: [Money]` back to where Money was declared.
func (a *Analyzer) resolveTypeExpr(tok lexer.Token, te *ast.TypeExpr) (symbol.Symbol, bool) {
	sym, ok := a.resolveTypeRef(tok, te.Text())
	a.recordTypeRefs(te)
	return sym, ok
}

// recordTypeRefs makes each named type inside an annotation individually resolvable.
func (a *Analyzer) recordTypeRefs(te *ast.TypeExpr) {
	if te == nil {
		return
	}
	for _, ref := range te.Refs {
		refSym, ok := a.resolveTypeRef(ref.Token, ref.Name)
		if !ok {
			continue
		}
		a.recordTypeRefUse(ref, refSym)
	}
}

// recordTypeRefUse makes one type reference resolvable, pointing it at the declaration
// of the type it names.
func (a *Analyzer) recordTypeRefUse(ref *ast.TypeRef, sym symbol.Symbol) {
	if ref == nil || sym == nil {
		return
	}
	a.nodeSymbols[ref] = sym

	if site, declared := a.typeDeclarations[ref.Name]; declared {
		a.nodeDefinitions[ref] = site.Token
		if site.FilePath != "" {
			a.nodeDefinitionFiles[ref] = site.FilePath
		}
	}
}

// GetImportedModule returns the module path from which an identifier was imported, if any.
func (a *Analyzer) GetImportedModule(node ast.Node) string {
	return a.nodeImportedFiles[node]
}

// recordDeclarationName makes the identifier being bound resolvable in its own right.
// Identifier *references* get their symbol when they resolve through the scope chain, but
// a declaration's Name node is deliberately never analyzed as a reference — so without
// this, hovering `x` in `let x = 5`, or invoking go-to-definition on it, answers with
// nothing even though the name is the most obvious thing to ask about. Type aliases,
// unions and constraints already record their own Name; this is the same step for
// let/const bindings. The definition points at the name itself, which is what makes
// go-to-definition idempotent once you have arrived at the declaration.
func (a *Analyzer) recordDeclarationName(name *ast.Identifier, sym symbol.Symbol) {
	if name == nil {
		return
	}
	a.nodeSymbols[name] = sym
	a.nodeDefinitions[name] = name.Token
}

// HasErrors returns true if any semantic errors were found.
func (a *Analyzer) HasErrors() bool {
	return len(a.diagnosticErrors) > 0
}

// analyze traverses the AST starting from the given node and performs
// semantic checks, populating the errors slice if any issues are found.
func (a *Analyzer) analyze(node ast.Node) symbol.Symbol {
	if sym, ok := a.unwrappedPipeArgs[node]; ok {
		return sym
	}
	if a.ctx != nil && a.ctx.Err() != nil {
		return symbol.AnySymbol()
	}
	if node == nil {
		return symbol.AnySymbol()
	}
	sym := a.analyzeNode(node)
	if a.reportSharedUse(node, sym) {
		sym = symbol.AnySymbol()
	}
	a.nodeSymbols[node] = sym
	// Reading an active variable gives its value. Only 'react' needs the
	// variable itself, which nodeSymbols still has.
	return symbol.WithoutActive(sym)
}

// analyzeTopLevelValue analyzes an expression that appears directly as the
// value of a let/const statement or as a bare expression statement — the
// only positions where `async`/`await` are legal. `async`/`await` are parsed
// at the lowest precedence so they can greedily capture a trailing pipe
// chain, which makes them ambiguous if nested inside a larger expression, so
// that position is rejected as a semantic error (see the *ast.AsyncExpression
// / *ast.UnwrapExpression cases in analyzeNode). Marking the node here, right
// before delegating to the normal a.analyze dispatch, is what distinguishes
// "legal top-level use" from "illegal nested use" without needing to thread
// a context flag through every other recursive analysis call site.
func (a *Analyzer) analyzeTopLevelValue(expr ast.Expression) symbol.Symbol {
	switch expr.(type) {
	case *ast.AsyncExpression, *ast.UnwrapExpression:
		a.topLevelAwaitAsync[expr] = true
	}
	return a.analyze(expr)
}

func (a *Analyzer) analyzeNode(node ast.Node) symbol.Symbol {
	switch n := node.(type) {
	case *ast.Program:
		return a.analyzeProgram(n)
	case *ast.BlockStatement:
		return a.analyzeBlockStatement(n)
	case *ast.LetStatement:
		return a.analyzeLetStatement(n)
	case *ast.ConstStatement:
		return a.analyzeConstStatement(n)
	case *ast.AssignStatement:
		return a.analyzeAssignStatement(n)
	case *ast.IndexAssignmentStatement:
		return a.analyzeIndexAssignmentStatement(n)
	case *ast.PropertyAssignmentStatement:
		return a.analyzePropertyAssignmentStatement(n)
	case *ast.Identifier:
		return a.analyzeIdentifier(n)
	case *ast.GenericIdentifier:
		return a.analyzeGenericIdentifier(n)
	case *ast.IfExpression:
		return a.analyzeIfExpression(n)
	case *ast.ReturnStatement:
		return a.analyzeReturnStatement(n)
	case *ast.InfixExpression:
		return a.analyzeInfixExpression(n)
	case *ast.ExpressionStatement:
		return a.analyzeExpressionStatement(n)
	case *ast.TypeAliasStatement:
		return a.analyzeTypeAliasStatement(n)
	case *ast.TypeConstraintStatement:
		return a.analyzeTypeConstraintStatement(n)
	case *ast.UnionStatement:
		return a.analyzeUnionStatement(n)
	case *ast.EnumStatement:
		return a.analyzeEnumStatement(n)
	case *ast.IsExpression:
		return a.analyzeIsExpression(n)
	case *ast.FunctionLiteral:
		return a.analyzeFunctionLiteral(n)
	case *ast.ShapeExpression:
		return a.analyzeShapeExpression(n)
	case *ast.SafePipeExpression:
		return a.analyzeSafePipeExpression(n)
	case *ast.StreamPipeExpression:
		return a.analyzeStreamPipeExpression(n)
	case *ast.JoinGroupExpression:
		a.reportError(n.Token, "semantic error: a parallel join group (f & g & h) can only be used as a |>>/?>> stage, immediately followed by another stage that consumes its results")
		return symbol.AnySymbol()
	case *ast.AsyncExpression:
		if !a.topLevelAwaitAsync[n] {
			a.reportError(n.Token, "semantic error: 'async' can only be used as the value of a let/const statement or as a bare statement")
			return symbol.AnySymbol()
		}
		return a.analyzeAsyncExpression(n)
	case *ast.UnwrapExpression:
		if !a.topLevelAwaitAsync[n] {
			a.reportError(n.Token, "semantic error: 'unwrap' can only be used as the value of a let/const statement or as a bare statement")
			return symbol.AnySymbol()
		}
		return a.analyzeUnwrapExpression(n)
	case *ast.AwaitStatement:
		return a.analyzeAwaitStatement(n)
	case *ast.CallExpression:
		return a.analyzeCallExpression(n)
	case *ast.ArrayLiteral:
		return a.analyzeArrayLiteral(n)
	case *ast.IndexExpression:
		return a.analyzeIndexExpression(n)
	case *ast.PrefixExpression:
		return a.analyzePrefixExpression(n)
	case *ast.NumberLiteral:
		return symbol.NewBasicSymbol(environment.NUMBER_OBJ)
	case *ast.StringLiteral:
		return symbol.NewBasicSymbol(environment.STRING_OBJ)
	case *ast.InterpolatedStringLiteral:
		return a.analyzeInterpolatedStringLiteral(n)
	case *ast.DateLiteral:
		return symbol.NewBasicSymbol(environment.DATE_OBJ)
	case *ast.BooleanLiteral:
		return symbol.NewBasicSymbol(environment.BOOLEAN_OBJ)
	case *ast.NilLiteral:
		return &symbol.NullSymbol{}
	case *ast.ImportStatement:
		return a.analyzeImportStatement(n)
	case *ast.PropertyExpression:
		return a.analyzePropertyExpression(n)
	case *ast.StructLiteral:
		return a.analyzeStructLiteral(n)
	case *ast.MapLiteral:
		return a.analyzeMapLiteral(n)
	}

	return symbol.AnySymbol()
}

// analyzeProgram iterates over all statements in the program and analyzes them.
func (a *Analyzer) analyzeProgram(n *ast.Program) symbol.Symbol {
	seenNonImport := false
	for _, s := range n.Statements {
		if importStmt, isImport := s.(*ast.ImportStatement); isImport {
			if seenNonImport {
				a.reportError(importStmt.Token, "semantic error: import statements must appear at the beginning of the file")
			}
		} else {
			seenNonImport = true
		}
		a.analyzeAnnotations(s)
		a.analyze(s)
	}
	a.reportChangingCaptures()

	return a.buildModuleSymbol()
}

// buildModuleSymbol turns this file's top-level value and type scopes into the
// ModuleSymbol every importer of it sees. Only names the file actually declares
// get in — see isImportedBinding and isImportedType for what is left out.
func (a *Analyzer) buildModuleSymbol() symbol.Symbol {
	exports := make(map[string]symbol.Symbol)
	types := make(map[string]symbol.Symbol)
	privates := make(map[string]bool)
	constants := make(map[string]bool)
	definitions := make(map[string]lexer.Token)
	functions := make(map[string]*ast.FunctionLiteral)

	// Assuming top-level declarations are in the first scope (index 0)
	if len(a.scopes) > 0 {
		for name, entry := range a.scopes[0] {
			if isImportedBinding(entry) {
				continue
			}
			exports[name] = entry.Sym
			definitions[name] = entry.DefinitionToken
			if entry.Function != nil {
				functions[name] = entry.Function
			}
			if a.privates[name] {
				privates[name] = true
			}
			if entry.IsConstant {
				constants[name] = true
			}
		}
	}
	for name, sym := range a.types[0] {
		if a.isImportedType(name) {
			continue
		}
		types[name] = sym
		if a.privates[name] {
			privates[name] = true
		}
	}

	module := symbol.NewModuleSymbol("module", exports, types, privates, constants, definitions, a.globalEnv.FileName)
	module.Functions = functions
	return module
}

// isImportedBinding reports whether a top-level name reached this module's
// scope by being imported rather than declared here.
//
// An import is a LOCAL binding, never a re-export: whatever this module pulled
// in - a named import, a wildcard member, or the module alias itself - stays
// private to this file, so a downstream consumer sees only what this file
// actually declares. Without that, `a` importing `b` could reach everything `b`
// imported from `c` (`b.c.value`, or even `import { c } from b`), chaining to
// arbitrary depth and making every module's public surface the transitive
// closure of its dependencies.
//
// This matches Go (an import is file-scoped and never part of the package's
// API) and ES modules (an import creates a local binding that is not an
// export); Python's implicit re-export, where `import c` inside b makes `b.c`
// reachable, is the outlier.
//
// IsImport covers named and wildcard imports; the module alias is declared via
// plain declare(), so it is recognized by its symbol type instead. Nothing else
// can bind a ModuleSymbol to a name, so the type test is an exact
// identification of the alias.
func isImportedBinding(entry ScopeEntry) bool {
	if entry.IsImport {
		return true
	}
	_, isModuleAlias := entry.Sym.(*symbol.ModuleSymbol)
	return isModuleAlias
}

// isImportedType is the type-scope half of isImportedBinding: a type that got
// here by being imported, by name (importedTypes) or by wildcard
// (wildcardTypes), is not this module's to re-export.
func (a *Analyzer) isImportedType(name string) bool {
	if a.importedTypes[name] {
		return true
	}
	_, isWildcard := a.wildcardTypes[name]
	return isWildcard
}

// analyzeArrayLiteral ensures all elements in the array match the type of the first element,
// and returns an ARRAY_OBJ symbol with the inferred ElementType.
func (a *Analyzer) analyzeArrayLiteral(n *ast.ArrayLiteral) symbol.Symbol {
	if len(n.Elements) == 0 {
		// An empty array literal has no elements to infer an element type
		// from; fall back to whatever element type the surrounding context
		// expects (e.g. a call argument typed [SomeStruct]), the same way
		// analyzeFunctionLiteral infers untyped anonymous-function params.
		if expected, ok := a.peekExpectedType().(*symbol.ArraySymbol); ok {
			return symbol.NewArraySymbol(expected.ElementSymbol())
		}
		return symbol.NewArraySymbol(symbol.AnySymbol())
	}

	var expected symbol.Symbol
	if array, ok := a.peekExpectedType().(*symbol.ArraySymbol); ok {
		expected = array.ElementSymbol()
	}
	elements := make([]symbol.Symbol, len(n.Elements))
	for i, el := range n.Elements {
		elements[i] = a.analyzeExpecting(el, expected)
	}
	if isMixed(expected, elements) {
		return symbol.NewArraySymbol(expected)
	}
	firstElSymbol := elements[0]
	for _, elSymbol := range elements[1:] {
		if isBaseOf(elSymbol, firstElSymbol) {
			firstElSymbol = elSymbol
		} else if !firstElSymbol.Equals(elSymbol) {
			a.reportError(n.Token, fmt.Sprintf("type error: array elements must have the same type, expected %s, got %s", firstElSymbol, elSymbol))
		} else if symbol.IsVague(firstElSymbol) {
			firstElSymbol = elSymbol // an empty literal came first
		}
	}

	return symbol.NewArraySymbol(firstElSymbol)
}

// holdsVariants reports whether expected, the type that the place of a literal
// asks for its items, is a union that all of them belong to. Together they
// have no other type.
func holdsVariants(expected symbol.Symbol, items []symbol.Symbol) bool {
	inner := expected
	if nullable, ok := expected.(*symbol.NullableSymbol); ok {
		inner = nullable.Underlying
	}
	_, isUnion := inner.(*symbol.UnionSymbol)
	return isUnion && !slices.ContainsFunc(items, func(item symbol.Symbol) bool {
		return item.Type() == environment.ANY_OBJ || !expected.Equals(item)
	})
}

// isBaseOf reports whether one is what the constrained type other is based on.
func isBaseOf(one, other symbol.Symbol) bool {
	_, isConstrained := other.(*symbol.ConstraintSymbol)
	return isConstrained && one.Type() != environment.ANY_OBJ && one.Equals(other) && !other.Equals(one)
}

// isMixed reports whether expected, the type that the place of a literal asks
// for its items, allows items that have no other type together: variants of a
// union, or some that can be nil.
func isMixed(expected symbol.Symbol, items []symbol.Symbol) bool {
	nullable, ok := expected.(*symbol.NullableSymbol)
	if !ok {
		return holdsVariants(expected, items)
	}
	if _, isOpen := nullable.Underlying.(*symbol.GenericSymbol); isOpen {
		return false
	}
	return !slices.ContainsFunc(items, func(item symbol.Symbol) bool {
		return item.Type() == environment.ANY_OBJ || !expected.Equals(item)
	})
}

// analyzeInterpolatedStringLiteral analyzes every embedded expression
// segment of a "${...}"-containing string literal, exactly the same way any
// other expression gets analyzed — so purity enforcement ("pure functions
// cannot capture global/module variable") and move-semantics tracking apply
// to a read inside "${...}" with no special-casing needed here. An embedded
// expression may resolve to any type (unlike a plain "+" concatenation,
// which requires both sides to already be String) — the program
// turns the other segments into text when it runs, matching
// Kotlin's own automatic toString() behavior. Always resolves to STRING_OBJ,
// same as a plain StringLiteral.
func (a *Analyzer) analyzeInterpolatedStringLiteral(n *ast.InterpolatedStringLiteral) symbol.Symbol {
	for _, seg := range n.Segments {
		if seg.Expr != nil {
			a.analyze(seg.Expr)
		}
	}
	return symbol.NewBasicSymbol(environment.STRING_OBJ)
}

func (a *Analyzer) analyzeMapLiteral(n *ast.MapLiteral) symbol.Symbol {
	if len(n.Pairs) == 0 {
		return symbol.NewMapSymbol(symbol.AnySymbol(), symbol.AnySymbol())
	}

	var expected symbol.Symbol
	if m, ok := a.peekExpectedType().(*symbol.MapSymbol); ok {
		expected = m.Value
	}
	var firstKeySymbol symbol.Symbol
	var firstValueSymbol symbol.Symbol
	first := true
	var values []symbol.Symbol
	for _, keyNode := range n.Keys() {
		values = append(values, a.analyzeExpecting(n.Pairs[keyNode], expected))
	}
	if isMixed(expected, values) {
		for i := range values {
			values[i] = expected
		}
	}

	for i, keyNode := range n.Keys() {
		keySym := a.analyzeExpecting(keyNode, nil)
		valSym := values[i]

		if first {
			firstKeySymbol = keySym
			firstValueSymbol = valSym

			// Validate key type
			isValidKey := false
			if keySym.Type() == environment.STRING_OBJ || keySym.Type() == environment.NUMBER_OBJ || keySym.Type() == environment.ANY_OBJ {
				isValidKey = true
			} else if structDef := symbol.StructDefinition(keySym); structDef != nil {
				if keyField, exists := structDef.Fields["key"]; exists {
					if fnSym, ok := keyField.Type.(*symbol.FunctionSymbol); ok {
						if fnSym.ReturnType().Type() == environment.STRING_OBJ {
							isValidKey = true
						}
					}
				}
			}
			if !isValidKey {
				a.reportError(n.Token, "semantic error: map key must be String, Number, or a Struct with a 'key fn(): String' property")
			}

			first = false
		} else {
			if !firstKeySymbol.Equals(keySym) {
				a.reportError(n.Token, fmt.Sprintf("type error: map literal has mixed key types, expected %s, got %s", firstKeySymbol, keySym))
			}
			if isBaseOf(valSym, firstValueSymbol) {
				firstValueSymbol = valSym
			} else if !firstValueSymbol.Equals(valSym) {
				a.reportError(n.Token, fmt.Sprintf("type error: map literal has mixed value types, expected %s, got %s", firstValueSymbol, valSym))
			} else if symbol.IsVague(firstValueSymbol) {
				firstValueSymbol = valSym
			}
		}
	}

	return symbol.NewMapSymbol(firstKeySymbol, firstValueSymbol)
}

// analyzeFunctionLiteral analyzes a function definition within a new scope,
// registers its parameters, checks its body's return type against the declared
// return type, and verifies that the function guarantees a return if needed.
func (a *Analyzer) analyzeFunctionLiteral(n *ast.FunctionLiteral) symbol.Symbol {
	// Captured immediately: analyzing the body below may recurse into nested
	// let/const statements that flip a.memoBindingAllowed for their own
	// values, so it must not be read again after the body has been analyzed.
	wasBoundAsMemo := a.memoBindingAllowed
	a.memoBindingAllowed = false

	expectedType := a.peekExpectedType()
	var expectedFnType *symbol.FunctionSymbol
	if expectedType != nil {
		if fs, ok := expectedType.(*symbol.FunctionSymbol); ok {
			expectedFnType = fs
		}
	}

	a.pushFunctionBoundary()
	a.pushScope()
	a.functionDepth++

	for _, tParam := range n.TypeParameters {
		a.declareType(tParam, symbol.NewGenericSymbol(tParam))
	}

	var paramTypes []symbol.Symbol

	isNamed := len(ast.Defaults(n)) > 0
	for i, param := range n.Parameters {
		if param.Default != nil && !isNamed {
			a.reportError(param.Token, fmt.Sprintf("semantic error: parameter '%s' can't have a default value, because only calls to a function declared with 'let' or 'const' can leave it out", param.Name))
		}
		var paramSymbol symbol.Symbol
		if param.Type.Text() == "" {
			if expectedFnType != nil && i < len(expectedFnType.ParamTypes()) {
				paramSymbol = expectedFnType.ParamTypes()[i]
			} else {
				a.reportError(n.Token, fmt.Sprintf("type error: cannot infer type for parameter '%s'. Provide an explicit type or context.", param.Name))
				paramSymbol = symbol.AnySymbol()
			}
		} else {
			var ok bool
			paramSymbol, ok = a.resolveTypeExpr(n.Token, param.Type)
			if !ok {
				a.reportError(n.Token, fmt.Sprintf("type error: cannot resolve type name for %s", param.Type))
				paramSymbol = symbol.AnySymbol()
			}
		}

		paramTypes = append(paramTypes, paramSymbol)
		a.declare(param.Name, paramSymbol, true, n.Token)
		a.markParameter(param.Name)
		a.nodeSymbols[param] = paramSymbol
	}

	// The return type may have some of n.TypeParameters in it, so it belongs
	// inside of the scope that has them.
	var expectedReturnSymbol symbol.Symbol
	if n.ReturnType.Text() != "" {
		resolvedReturn, ok := a.resolveTypeExpr(n.Token, n.ReturnType)
		if !ok {
			a.reportError(n.Token, fmt.Sprintf("type error: cannot resolve type name for %s", n.ReturnType.Text()))
		}
		expectedReturnSymbol = resolvedReturn
	} else if expectedFnType != nil && !isOpen(expectedFnType.ReturnType()) {
		expectedReturnSymbol = expectedFnType.ReturnType()
	}

	a.returns = append(a.returns, functionReturns{expected: expectedReturnSymbol})
	outside := maps.Clone(a.present)
	actualReturnSymbol := a.analyze(n.Body)
	a.present = outside
	returned := a.returns[len(a.returns)-1].found
	a.returns = a.returns[:len(a.returns)-1]

	a.functionDepth--
	a.popScope()
	a.popFunctionBoundary()

	if expectedReturnSymbol == nil {
		if actualReturnSymbol != nil && actualReturnSymbol.Type() != environment.RETURN_VALUE_OBJ {
			expectedReturnSymbol = actualReturnSymbol
		} else {
			expectedReturnSymbol = symbol.NewBasicSymbol(environment.NULL_OBJ)
		}
	}

	if expectedReturnSymbol != nil {
		isNothing := false
		if def, ok := expectedReturnSymbol.(*symbol.StructDefSymbol); ok && def.Name == "Nothing" {
			isNothing = true
		}

		if !isNothing && !ast.GuaranteesReturn(n.Body) {
			a.reportError(n.Token, "semantic error: function is missing a guaranteed return statement. All code paths must return a value.")
		}

		isWrong := a.checkReturns(returned, expectedReturnSymbol, isNothing, n.DefaultOf)

		// If it's Nothing, and we returned Any (empty return) or Nothing, it's fine.
		// If it's Nothing, and we returned something else, it's an error.
		if !isWrong && !expectedReturnSymbol.Equals(actualReturnSymbol) {
			condition1 := isNothing && !ast.GuaranteesReturn(n.Body)
			condition2 := isNothing && actualReturnSymbol.Type() == environment.RETURN_VALUE_OBJ
			if !condition1 && !condition2 {
				a.reportError(n.Token, fmt.Sprintf("type error: function declared to return %s, but body returns %s", expectedReturnSymbol, actualReturnSymbol))
			}
		}
	}

	var paramNames []string
	for _, p := range n.Parameters {
		paramNames = append(paramNames, p.Name)
	}
	fnSymbol := symbol.NewFunctionSymbol("", "", paramNames, n.TypeParameters, len(n.Parameters), paramTypes, expectedReturnSymbol)

	if n.IsMemo {
		fnSymbol.IsMemo = true
		a.validateMemoFunction(n, wasBoundAsMemo, paramNames, paramTypes, expectedReturnSymbol)
	}

	return fnSymbol
}

// functionReturns is what the return statements of a function are checked with.
type functionReturns struct {
	// expected is nil if the function doesn't say what it returns.
	expected symbol.Symbol
	found    []returned
}

type returned struct {
	token lexer.Token
	value symbol.Symbol
}

// isOpen reports whether a type that a function should return says nothing, or
// not everything, about it.
func isOpen(result symbol.Symbol) bool {
	return result == nil || result.Type() == environment.ANY_OBJ || symbol.IsVague(result)
}

// checkReturns reports each return statement that gives another type than the
// function, and whether there is one. defaultOf is the parameter whose default
// value the function computes, if any.
func (a *Analyzer) checkReturns(found []returned, expected symbol.Symbol, isNothing bool, defaultOf string) bool {
	isWrong := false
	for _, r := range found {
		isEmpty := r.value.Type() == environment.RETURN_VALUE_OBJ
		switch {
		case isEmpty && isNothing, !isEmpty && expected.Equals(r.value):
			continue
		case defaultOf != "":
			a.reportError(r.token, fmt.Sprintf("type error: parameter '%s' is of type %s, but its default value is %s", defaultOf, expected, r.value))
		case isEmpty:
			a.reportError(r.token, fmt.Sprintf("type error: function declared to return %s, but this returns nothing", expected))
		default:
			a.reportError(r.token, fmt.Sprintf("type error: function declared to return %s, but body returns %s", expected, r.value))
		}
		isWrong = true
	}
	return isWrong
}

// validateMemoFunction enforces the semantic rules for a 'memo'-modified
// function literal: it must not be generic, must return a value, every
// parameter must be usable as a cache key (a function-typed one isn't: two
// functions that do the same are still different values), and 'memo' must
// appear directly as the value of a let/const binding.
func (a *Analyzer) validateMemoFunction(n *ast.FunctionLiteral, boundAsLetOrConst bool, paramNames []string, paramTypes []symbol.Symbol, returnType symbol.Symbol) {
	if !boundAsLetOrConst {
		a.reportError(n.Token, "semantic error: 'memo' is currently only supported directly on a let/const binding, e.g. let name = memo fn(...) {...}")
	}

	if len(n.TypeParameters) > 0 {
		a.reportError(n.Token, "semantic error: 'memo' does not support generic functions")
	}

	isNothing := returnType == nil
	if def, ok := returnType.(*symbol.StructDefSymbol); ok && def.Name == "Nothing" {
		isNothing = true
	}
	if isNothing {
		a.reportError(n.Token, "semantic error: memoized function must have a return type")
	}

	for i, pt := range paramTypes {
		name := ""
		if i < len(paramNames) {
			name = paramNames[i]
		}
		if _, isFn := pt.(*symbol.FunctionSymbol); isFn {
			a.reportError(n.Token, fmt.Sprintf("semantic error: memoized function parameter '%s' has type '%s' which cannot be used as a cache key", name, pt.String()))
		}
	}
}

// analyzeStructLiteral validates the fields of a struct instantiation
// against its struct definition, checking for missing or mismatched fields.
func (a *Analyzer) analyzeStructLiteral(n *ast.StructLiteral) symbol.Symbol {
	defSym, ok := a.findTypeSymbolInTypesRaw(n.StructName)
	if !ok {
		a.reportError(n.Token, fmt.Sprintf("semantic error: undefined struct '%s'", n.StructName))
		return symbol.AnySymbol()
	}

	structDef, ok := defSym.(*symbol.StructDefSymbol)
	if !ok {
		a.reportError(n.Token, fmt.Sprintf("type error: '%s' is not a struct", n.StructName))
		return symbol.AnySymbol()
	}
	// The constructed type is a reference like any other, so hovering or jumping from
	// `Cat` in `Cat { ... }` resolves to where Cat was declared.
	a.recordTypeRefUse(n.NameRef, structDef)

	if len(n.TypeArguments) > 0 {
		if len(n.TypeArguments) != len(structDef.TypeParameters) {
			a.reportError(n.Token, fmt.Sprintf("type error: expected %d type arguments for struct '%s', got %d", len(structDef.TypeParameters), n.StructName, len(n.TypeArguments)))
		} else {
			inferred := make(map[string]symbol.Symbol)
			for i, typeArg := range n.TypeArguments {
				resolvedArg, ok := a.resolveTypeRef(n.Token, typeArg)
				if !ok {
					a.reportError(n.Token, fmt.Sprintf("type error: cannot resolve type name for %s", typeArg))
					resolvedArg = symbol.AnySymbol()
				}
				inferred[structDef.TypeParameters[i]] = resolvedArg
			}
			structDef = symbol.Substitute(structDef, inferred).(*symbol.StructDefSymbol)
		}
	} else if len(structDef.TypeParameters) > 0 {
		a.reportError(n.Token, fmt.Sprintf("type error: missing type arguments for generic struct '%s'", n.StructName))
	}

	// Check missing fields
	for fieldName := range structDef.Fields {
		if _, exists := n.Fields[fieldName]; !exists {
			a.reportError(n.Token, fmt.Sprintf("semantic error: missing required field '%s' in struct literal", fieldName))
		}
	}

	// Check excess fields and types
	for _, fieldName := range n.FieldNames() {
		expr := n.Fields[fieldName]
		fieldDef, exists := structDef.Fields[fieldName]
		if !exists {
			a.reportError(n.Token, fmt.Sprintf("semantic error: undefined field '%s' in struct literal", fieldName))
			continue
		}

		valSym := a.analyzeExpecting(expr, fieldDef.Type)
		if !fieldDef.Type.Equals(valSym) {
			a.reportError(n.Token, fmt.Sprintf("type error: field '%s' expects %s, got %s", fieldName, fieldDef.Type.String(), valSym.String()))
		}
	}

	return symbol.NewStructInstanceSymbol(structDef)
}

// checkNameAvailable reports a semantic error if name is already bound as a
// type (declared via type/define/union) or as a variable/constant/import
// within the current function's own scope chain (or, at the top level, the
// whole module). It's called by every declaration kind (let, const, type,
// define, union) so that no declaration can silently redeclare or shadow a
// name already claimed by any of the others - types and variables share
// one namespace. The search deliberately stops at the current function's
// boundary rather than walking into an enclosing function or the module
// scope: since Cajá functions are pure and can never read or mutate
// anything declared outside them, reusing an outer name inside a function
// is never actually ambiguous. Returns true if name is free to declare.
func (a *Analyzer) checkNameAvailable(tok lexer.Token, name string) bool {
	if a.typeDeclaredInCurrentFunctionScope(name) {
		// A wildcard-imported type is silently shadowed by an explicit
		// declaration rather than colliding with it.
		if _, isWildcard := a.wildcardTypes[name]; !isWildcard {
			a.reportError(tok, fmt.Sprintf("semantic error: '%s' is already declared as a type", name))
			return false
		}
	}
	if entry, exists := a.findVarSymbolInCurrentFunctionScope(name); exists {
		// Same rule on the value side: `import * from array` followed by a
		// local `let push` is a deliberate shadow, not a conflict. Explicit
		// named imports still conflict, preserving today's behavior.
		if len(entry.WildcardModules) > 0 {
			return true
		}
		if entry.IsImport {
			a.reportError(tok, fmt.Sprintf("import conflict: variable '%s' is already declared. Suggestion: create an alias for the module", name))
		} else {
			a.reportError(tok, fmt.Sprintf("semantic error: variable '%s' is already declared", name))
		}
		return false
	}
	return true
}

// isReactiveCallExpression reports whether expr is a call with at least one
// `react`-marked argument — used to require the enclosing `let` be
// declared `active`).
func isReactiveCallExpression(expr ast.Expression) bool {
	callExpr, ok := expr.(*ast.CallExpression)
	if !ok {
		return false
	}
	for _, arg := range callExpr.Arguments {
		if prefix, ok := arg.(*ast.PrefixExpression); ok && prefix.Operator == "react" {
			return true
		}
	}
	return false
}

// analyzeLetStatement checks for variable redeclarations and registers the
// newly declared variable in the current scope with its analyzed type.
func (a *Analyzer) analyzeLetStatement(n *ast.LetStatement) symbol.Symbol {
	a.checkNameAvailable(n.Token, n.Name.Value)
	function, _ := n.Value.(*ast.FunctionLiteral)
	a.analyzeDefaults(function)

	var valType symbol.Symbol
	var hasExplicitType bool
	var explicitType symbol.Symbol

	valType = symbol.AnySymbol()

	if n.ValueType.Text() != "" {
		if t, ok := a.resolveTypeExpr(n.Token, n.ValueType); !ok {
			a.reportError(n.Token, fmt.Sprintf("semantic error: variable '%s' type is not declared: '%s'", n.Name.Value, n.ValueType.Text()))
		} else {
			explicitType = t
			hasExplicitType = true
			valType = explicitType
		}
	}

	if fnNode, ok := n.Value.(*ast.FunctionLiteral); ok {
		for _, tParam := range fnNode.TypeParameters {
			a.declareType(tParam, symbol.NewGenericSymbol(tParam))
		}

		var expectedFnType *symbol.FunctionSymbol
		if hasExplicitType {
			if fs, ok := explicitType.(*symbol.FunctionSymbol); ok {
				expectedFnType = fs
			}
		}

		var paramTypes []symbol.Symbol
		for i, param := range fnNode.Parameters {
			if param.Type.Text() == "" && expectedFnType != nil && i < len(expectedFnType.ParamTypes()) {
				paramTypes = append(paramTypes, expectedFnType.ParamTypes()[i])
			} else if param.Type.Text() == "" {
				// Type cannot be inferred from context, handled in function body analysis
				paramTypes = append(paramTypes, symbol.AnySymbol())
			} else {
				typeName, ok := a.resolveTypeExpr(n.Token, param.Type)
				if !ok {
					a.reportError(n.Token, fmt.Sprintf("semantic error: variable '%s' type is not declared: '%s'", param.Name, param.Type))
				}
				paramTypes = append(paramTypes, typeName)
			}
		}

		var returnType symbol.Symbol
		if fnNode.ReturnType.Text() != "" {
			resolvedReturnType, ok := a.resolveTypeExpr(n.Token, fnNode.ReturnType)
			if !ok {
				a.reportError(n.Token, fmt.Sprintf("semantic error: function return type is not declared: '%s'", fnNode.ReturnType.Text()))
			}
			returnType = resolvedReturnType
		} else if expectedFnType != nil {
			returnType = expectedFnType.ReturnType()
		}

		var paramNames []string
		for _, p := range fnNode.Parameters {
			paramNames = append(paramNames, p.Name)
		}
		fnSymbol := symbol.NewFunctionSymbol("", n.Name.Value, paramNames, fnNode.TypeParameters, len(fnNode.Parameters), paramTypes, returnType)
		a.declare(n.Name.Value, fnSymbol, false, n.Name.Token)
		a.setFunction(n.Name.Value, function)

		if ast.GuaranteesRecursiveCall(fnNode.Body, n.Name.Value) {
			a.reportError(n.Token, fmt.Sprintf("semantic error: function '%s' contains unconditional recursion and will infinitely loop", n.Name.Value))
		}

		for _, tParam := range fnNode.TypeParameters {
			a.deleteType(tParam)
		}
	}

	if n.Value != nil {
		if hasExplicitType {
			a.pushExpectedType(explicitType, n.Value)
		}
		if fnLit, ok := n.Value.(*ast.FunctionLiteral); ok && fnLit.IsMemo {
			a.memoBindingAllowed = true
		}
		outside, assignments := a.present, a.assignments
		if n.IsActive {
			a.present = outside.onlyConstants()
		}
		rhsType := a.analyzeTopLevelValue(n.Value)
		if n.IsActive && a.assignments == assignments {
			a.present = outside
		}
		a.memoBindingAllowed = false
		if hasExplicitType {
			a.popExpectedType()
		}
		if hasExplicitType {
			if !explicitType.Equals(rhsType) && rhsType.Type() != environment.ANY_OBJ {
				a.reportError(n.Token, fmt.Sprintf("type error: cannot assign %s to %s", rhsType.String(), explicitType.String()))
			}
		} else {
			valType = rhsType
		}
	}

	if fnSym, ok := valType.(*symbol.FunctionSymbol); ok && fnSym.Name == "" {
		fnSym.Name = n.Name.Value
	}

	if isReactiveCallExpression(n.Value) && !n.IsActive {
		a.reportError(n.Token, fmt.Sprintf("semantic error: a variable bound to a reactive call result must be declared 'active' (e.g. 'let active %s = ...')", n.Name.Value))
	}

	if n.IsActive {
		// active is fully carried by the symbol type, not extra ScopeEntry
		// bookkeeping — this is also what makes it compose for free with
		// IsPrivate below, which never inspects the symbol's type.
		valType = &symbol.ActiveSymbol{Underlying: valType}
	}

	a.declare(n.Name.Value, valType, false, n.Name.Token)
	a.setFunction(n.Name.Value, function)
	a.recordDeclarationName(n.Name, valType)
	a.noteFunction(n.Name, function)

	if n.IsPrivate {
		if len(a.scopes) > 1 {
			a.reportError(n.Token, "semantic error: 'private' modifier is only allowed at the top-level of a module")
		} else {
			a.privates[n.Name.Value] = true
		}
	}

	return valType
}

// analyzeConstStatement checks for variable redeclarations and registers the
// newly declared constant in the current scope with its analyzed type.
func (a *Analyzer) analyzeConstStatement(n *ast.ConstStatement) symbol.Symbol {
	a.checkNameAvailable(n.Token, n.Name.Value)
	function, _ := n.Value.(*ast.FunctionLiteral)
	a.analyzeDefaults(function)

	var expectedFnType *symbol.FunctionSymbol
	if n.ValueType.Text() != "" {
		if explicitType, ok := a.resolveTypeExpr(n.Token, n.ValueType); ok {
			if fs, ok := explicitType.(*symbol.FunctionSymbol); ok {
				expectedFnType = fs
			}
		}
	}

	if fnNode, ok := n.Value.(*ast.FunctionLiteral); ok {
		for _, tParam := range fnNode.TypeParameters {
			a.declareType(tParam, symbol.NewGenericSymbol(tParam))
		}

		var paramTypes []symbol.Symbol
		for i, param := range fnNode.Parameters {
			if param.Type.Text() == "" && expectedFnType != nil && i < len(expectedFnType.ParamTypes()) {
				paramTypes = append(paramTypes, expectedFnType.ParamTypes()[i])
			} else if param.Type.Text() == "" {
				paramTypes = append(paramTypes, symbol.AnySymbol())
			} else {
				typeName, ok := a.resolveTypeExpr(n.Token, param.Type)
				if !ok {
					a.reportError(n.Token, fmt.Sprintf("semantic error: variable '%s' type is not declared: '%s'", param.Name, param.Type))
				}
				paramTypes = append(paramTypes, typeName)
			}
		}

		var returnType symbol.Symbol
		if fnNode.ReturnType.Text() != "" {
			resolvedReturnType, ok := a.resolveTypeExpr(n.Token, fnNode.ReturnType)
			if !ok {
				a.reportError(n.Token, fmt.Sprintf("semantic error: function return type is not declared: '%s'", fnNode.ReturnType.Text()))
			}
			returnType = resolvedReturnType
		}

		var paramNames []string
		for _, p := range fnNode.Parameters {
			paramNames = append(paramNames, p.Name)
		}
		fnSymbol := symbol.NewFunctionSymbol("", n.Name.Value, paramNames, fnNode.TypeParameters, len(fnNode.Parameters), paramTypes, returnType)
		a.declare(n.Name.Value, fnSymbol, true, n.Name.Token)
		a.setFunction(n.Name.Value, function)

		if ast.GuaranteesRecursiveCall(fnNode.Body, n.Name.Value) {
			a.reportError(n.Token, fmt.Sprintf("semantic error: function '%s' contains unconditional recursion and will infinitely loop", n.Name.Value))
		}

		for _, tParam := range fnNode.TypeParameters {
			a.deleteType(tParam)
		}
	}

	var valType symbol.Symbol
	var hasExplicitType bool
	var explicitType symbol.Symbol

	valType = symbol.AnySymbol()

	if n.ValueType.Text() != "" {
		if t, ok := a.resolveTypeExpr(n.Token, n.ValueType); !ok {
			a.reportError(n.Token, fmt.Sprintf("semantic error: variable '%s' type is not declared: '%s'", n.Name.Value, n.ValueType.Text()))
		} else {
			explicitType = t
			hasExplicitType = true
			valType = explicitType
		}
	}

	if n.Value != nil {
		if hasExplicitType {
			a.pushExpectedType(explicitType, n.Value)
		}
		if fnLit, ok := n.Value.(*ast.FunctionLiteral); ok && fnLit.IsMemo {
			a.memoBindingAllowed = true
		}
		a.allowNewShared(n.Value)
		rhsType := a.analyzeTopLevelValue(n.Value)
		a.memoBindingAllowed = false
		if hasExplicitType {
			a.popExpectedType()
		}
		if hasExplicitType {
			if !explicitType.Equals(rhsType) && rhsType.Type() != environment.ANY_OBJ {
				a.reportError(n.Token, fmt.Sprintf("type error: cannot assign %s to %s", rhsType.String(), explicitType.String()))
			}
		} else {
			valType = rhsType
		}
	}

	if fnSym, ok := valType.(*symbol.FunctionSymbol); ok && fnSym.Name == "" {
		fnSym.Name = n.Name.Value
	}

	a.declare(n.Name.Value, valType, true, n.Name.Token)
	a.setFunction(n.Name.Value, function)
	a.recordDeclarationName(n.Name, valType)
	a.noteFunction(n.Name, function)

	if n.IsPrivate {
		if len(a.scopes) > 1 {
			a.reportError(n.Token, "semantic error: 'private' modifier is only allowed at the top-level of a module")
		} else {
			a.privates[n.Name.Value] = true
		}
	}

	return valType
}

// analyzeImportStatement uses the ImportLoader to statically analyze the imported module
func (a *Analyzer) analyzeImportStatement(n *ast.ImportStatement) symbol.Symbol {
	modPath := n.Path
	modID := modPath
	modName := n.Name.Value

	var modSymbol symbol.Symbol
	if module, ok := symbol.NewStandardModuleSymbol(modName, modPath); ok {
		modSymbol = module
	} else {
		resolvedModPath, err := modules.Resolve(a.globalEnv.BaseDir, modPath)
		if err != nil {
			a.reportError(n.Token, fmt.Sprintf("semantic error: failed to import '%s': %v", modPath, err))
			return symbol.AnySymbol()
		}
		modID = a.moduleID(modPath, resolvedModPath)
		a.importedModuleIDs[n] = modID

		// Check circular dependencies
		if a.loading[modID] {
			a.reportError(n.Token, fmt.Sprintf("circular import detected: '%s'", modPath))
			return symbol.AnySymbol()
		}

		a.loading[modID] = true
		defer func() { a.loading[modID] = false }()

		modProgram, _, err := modules.Load(a.globalEnv.BaseDir, modPath)
		var syntax *modules.SyntaxError
		if errors.As(err, &syntax) {
			a.reportModule(n.Token, modPath, syntax.Path, syntax.Errors)
			return symbol.AnySymbol()
		}
		if err != nil {
			a.reportError(n.Token, fmt.Sprintf("semantic error: failed to import '%s': %v", modPath, err))
			return symbol.AnySymbol()
		}

		// Cache the parsed AST for the IL generator to reuse
		if a.globalEnv != nil {
			a.globalEnv.ModuleASTs[modID] = modProgram
			if a.globalEnv.ModuleFilePaths == nil {
				a.globalEnv.ModuleFilePaths = make(map[string]string)
			}
			a.globalEnv.ModuleFilePaths[modID] = resolvedModPath
		}

		// modEnv's BaseDir is the RESOLVED module's own directory
		// (filepath.Dir(resolvedModPath)), not a.globalEnv.BaseDir (the
		// top-level program's directory) — a module's own nested imports
		// must resolve relative to where THAT module actually lives, the
		// same way Node's own module resolution works. Getting this wrong
		// silently breaks any package split into multiple files that import
		// each other: a package loaded via node_modules by an external
		// consumer would have its own internal imports resolve against the
		// CONSUMER's directory instead of the package's own, since (before
		// this fix) every nesting level inherited the same original
		// top-level BaseDir no matter how deep.
		modEnv := environment.NewEnvironment(filepath.Dir(resolvedModPath), modID, true)
		modEnv.ModuleASTs = a.globalEnv.ModuleASTs
		// Share these maps (not just re-derive them) so a TRANSITIVE import
		// processed while analyzing this module — modAnalyzer's own
		// analyzeImportStatement call, recursing with modEnv as ITS
		// globalEnv — registers into the same maps the IL generator
		// reads from, instead of into modEnv's own otherwise-isolated
		// copies (which nothing outside this module would ever see).
		modEnv.ModuleAnalyzers = a.globalEnv.ModuleAnalyzers
		modEnv.ModuleFilePaths = a.globalEnv.ModuleFilePaths
		modEnv.ModuleIDs = a.globalEnv.ModuleIDs
		modAnalyzer := New(modEnv)
		modAnalyzer.loading = a.loading // Share loading state to detect circular dependencies
		modSymbol = modAnalyzer.analyze(modProgram)

		if a.globalEnv != nil {
			if a.globalEnv.ModuleAnalyzers == nil {
				a.globalEnv.ModuleAnalyzers = make(map[string]interface{})
			}
			a.globalEnv.ModuleAnalyzers[modID] = modAnalyzer
		}

		if len(modAnalyzer.diagnosticErrors) > 0 {
			a.reportModule(n.Token, modPath, resolvedModPath, modAnalyzer.diagnosticErrors)
			return symbol.AnySymbol()
		}
	}

	a.declareModule(n, modSymbol)

	if n.IsWildcard {
		modSym, ok := modSymbol.(*symbol.ModuleSymbol)
		if !ok {
			a.reportError(n.Token, fmt.Sprintf("semantic error: '%s' is not a module", modPath))
			return symbol.AnySymbol()
		}
		a.bindWildcardImport(n, modSym, modID, modName)
	}

	if len(n.NamedImports) > 0 {
		modSym, ok := modSymbol.(*symbol.ModuleSymbol)
		if !ok {
			a.reportError(n.Token, fmt.Sprintf("semantic error: '%s' is not a module", modPath))
			return symbol.AnySymbol()
		}

		for _, named := range n.NamedImports {
			a.bindNamedImport(named, modSym, modPath, modID)
		}
	}

	return modSymbol
}

// moduleID returns the name that identifies the module file at path, imported
// as specifier: the specifier it was first imported with, plus a number if
// that one already names another file.
func (a *Analyzer) moduleID(specifier, path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if id, ok := a.globalEnv.ModuleIDs[path]; ok {
		return id
	}

	// Generated names are made of IDs without their punctuation, so "./a-b"
	// and "./a_b" are the same there.
	taken := make(map[string]bool, len(a.globalEnv.ModuleIDs))
	for _, id := range a.globalEnv.ModuleIDs {
		taken[wordCharacters(id)] = true
	}
	id := specifier
	for i := 2; taken[wordCharacters(id)]; i++ {
		id = fmt.Sprintf("%s_%d", specifier, i)
	}
	a.globalEnv.ModuleIDs[path] = id
	return id
}

// wordCharacters returns s with an underscore in place of anything that can't
// be part of a name.
func wordCharacters(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return '_'
	}, s)
}

// ImportedModuleID returns the key under which the environment's module maps
// keep the file an import names, or "" for a builtin or missing module.
func (a *Analyzer) ImportedModuleID(n *ast.ImportStatement) string {
	return a.importedModuleIDs[n]
}

// bindNamedImport binds one entry of `import { a, b } from mod` into the
// importing scope.
//
// A name is looked up as a value AND as a type independently (not an
// if/else-if chain) because an enum's name is deliberately registered in
// BOTH the value scope and the type registry (see analyzeEnumStatement) —
// CSSProperty.Padding resolves through the value form, x: CSSProperty
// resolves through the type form. An if/else-if chain would only ever bind
// whichever check ran first, silently dropping the other — exactly the gap
// bindWildcardImport's own two independent loops don't have. struct/union/
// define names exist only in the type registry, so this is a no-op for
// them: symExists is simply false.
func (a *Analyzer) bindNamedImport(named *ast.Identifier, modSym *symbol.ModuleSymbol, modPath, modID string) {
	sym, symExists := modSym.GetSymbol(named.Value)
	typeSym, typeExists := modSym.GetType(named.Value)

	// Privacy decides first, whatever the lookups found: GetType (like
	// GetTypes, used by bindWildcardImport) does not itself filter private
	// entries out of the module's type registry — every caller is
	// responsible for checking IsPrivate before trusting a GetType hit.
	// That check is what keeps `import { Hidden } from "mod"` correctly
	// rejected for a `private type Hidden` even though GetType would
	// otherwise happily return it.
	if modSym.IsPrivate(named.Value) || (!symExists && !typeExists) {
		a.reportError(named.Token, fmt.Sprintf("semantic error: module '%s' has no exported member '%s'", modPath, named.Value))
		return
	}

	if symExists {
		a.nodeSymbols[named] = sym
		a.recordImportedNodeOrigin(named, modSym)
		// A wildcard-bound name is not a real conflict: an explicit named
		// import silently wins over `import * from ...`, which is what lets
		// a user resolve a wildcard ambiguity by naming the one member they
		// meant.
		if existing, alreadyDeclared := a.findVarSymbolInScope(named.Value); alreadyDeclared && len(existing.WildcardModules) == 0 && !existing.IsImplied {
			a.reportError(named.Token, fmt.Sprintf("import conflict: variable '%s' is already declared. Suggestion: create an alias for the module", named.Value))
		} else {
			a.declareImport(named.Value, sym, true, named.Token, modID)
			a.setFunction(named.Value, modSym.Functions[named.Value])
		}
	}

	if typeExists {
		a.declareType(named.Value, typeSym)
		// Set after declareType, which clears the marker.
		a.importedTypes[named.Value] = true
		a.typeOrigins[named.Value] = modID
		a.recordImportedNodeOrigin(named, modSym)
	}
}

// recordImportedNodeOrigin points the named-import node at where the member
// it names was actually defined, for go-to-definition (nodeDefinitions) and
// for the IL generator, which has to find the module (nodeImportedFiles). Called for both the value and the type binding of a
// name, since an enum is bound as both.
func (a *Analyzer) recordImportedNodeOrigin(named *ast.Identifier, modSym *symbol.ModuleSymbol) {
	if defTok, ok := modSym.Definitions[named.Value]; ok {
		a.nodeDefinitions[named] = defTok
		a.noteFunction(named, modSym.Functions[named.Value])
	}
	if modSym.FilePath == "" {
		return
	}
	if a.nodeImportedFiles == nil {
		a.nodeImportedFiles = make(map[ast.Node]string)
	}
	a.nodeImportedFiles[named] = modSym.FilePath
}

// bindWildcardImport binds every exported member of modSym directly into the
// importing scope, for `import * from mod`. Names already bound explicitly (a
// local declaration, a named import, or an alias given with `as`) are skipped silently — explicit always wins
// over a wildcard. A name already bound by an *earlier* wildcard is recorded
// as ambiguous instead, which is reported only if the bare name is ever used.
//
// Both loops iterate a sorted key list because GetSymbols/GetTypes hand back
// live Go maps: unsorted iteration would make which wildcard wins, and the
// module order inside ambiguity messages, vary between runs.
func (a *Analyzer) bindWildcardImport(n *ast.ImportStatement, modSym *symbol.ModuleSymbol, modID, modName string) {
	symbols := modSym.GetSymbols()
	valueNames := make([]string, 0, len(symbols))
	for name := range symbols {
		valueNames = append(valueNames, name)
	}
	sort.Strings(valueNames)

	for _, name := range valueNames {
		// analyzeProgram copies every top-level scope entry into a module's
		// exports and records privates separately, so GetSymbols does include
		// private names and they must be filtered here. (Builtin modules have
		// an empty privates map, making this a no-op for them.)
		if modSym.IsPrivate(name) {
			continue
		}
		sym := symbols[name]
		// A user module's top-level scope also holds its own module aliases;
		// wildcarding another module's namespace into this one is never right.
		if _, isModule := sym.(*symbol.ModuleSymbol); isModule {
			continue
		}

		existing, found := a.findVarSymbolInScope(name)
		switch {
		case found && len(existing.WildcardModules) == 0 && !existing.IsImplied:
			continue
		case found && !existing.IsImplied:
			a.markWildcardAmbiguous(name, modName)
		default:
			defTok := n.Name.Token
			if tok, ok := modSym.Definitions[name]; ok {
				defTok = tok
			}
			a.declareWildcardImport(name, sym, defTok, modID, modName)
			a.setFunction(name, modSym.Functions[name])
		}
	}

	exportedTypes := modSym.GetTypes()
	typeNames := make([]string, 0, len(exportedTypes))
	for name := range exportedTypes {
		typeNames = append(typeNames, name)
	}
	sort.Strings(typeNames)

	for _, name := range typeNames {
		if modSym.IsPrivate(name) {
			continue
		}
		// wildcardTypes must be consulted before lookupType, since a type
		// bound by an earlier wildcard is itself present in the type scope.
		if origins, isWildcard := a.wildcardTypes[name]; isWildcard {
			a.wildcardTypes[name] = appendModuleOrigin(origins, modName)
			continue
		}
		if _, alreadyDeclared := a.lookupType(name); alreadyDeclared {
			continue
		}
		a.declareType(name, exportedTypes[name])
		// declareType clears the marker, so it has to be set afterwards.
		a.wildcardTypes[name] = []string{modName}
		a.typeOrigins[name] = modID
	}
}

// appendModuleOrigin adds moduleName to origins unless already present,
// returning a fresh slice so no caller writes through a shared backing array.
func appendModuleOrigin(origins []string, moduleName string) []string {
	for _, m := range origins {
		if m == moduleName {
			return origins
		}
	}
	next := make([]string, 0, len(origins)+1)
	next = append(next, origins...)
	return append(next, moduleName)
}

// joinWithLastSep joins items with ", " except before the final item, which
// gets lastSep ("and"/"or") instead — "a", "a and b", "a, b and c".
func joinWithLastSep(items []string, lastSep string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " " + lastSep + " " + items[len(items)-1]
}

// formatModuleList renders module names for a diagnostic: "'a'", "'a' and 'b'",
// or "'a', 'b' and 'c'".
func formatModuleList(modules []string) string {
	quoted := make([]string, len(modules))
	for i, m := range modules {
		quoted[i] = fmt.Sprintf("'%s'", m)
	}
	return joinWithLastSep(quoted, "and")
}

// formatQualifiedSuggestions renders the qualified forms that resolve an
// ambiguity: "array.len or string.len".
func formatQualifiedSuggestions(modules []string, name string) string {
	qualified := make([]string, len(modules))
	for i, m := range modules {
		qualified[i] = m + "." + name
	}
	return joinWithLastSep(qualified, "or")
}

// analyzeReturnStatement recursively analyzes the return value expression, if any.
func (a *Analyzer) analyzeReturnStatement(n *ast.ReturnStatement) symbol.Symbol {
	if a.globalEnv.IsModule && a.functionDepth == 0 {
		a.reportError(n.Token, "semantic error: top-level return statements are forbidden inside modules")
	}

	// A special type for empty returns, so that it doesn't match normal ones
	// as AnySymbol would.
	var value symbol.Symbol = symbol.NewBasicSymbol(environment.RETURN_VALUE_OBJ)
	inFunction := len(a.returns) > 0
	if n.ReturnValue != nil {
		var expected symbol.Symbol
		if inFunction {
			expected = a.returns[len(a.returns)-1].expected
		}
		a.pushExpectedType(expected, n.ReturnValue)
		value = a.analyzeTopLevelValue(n.ReturnValue)
		a.popExpectedType()
	}
	if inFunction {
		current := &a.returns[len(a.returns)-1]
		current.found = append(current.found, returned{n.Token, value})
	}
	return value
}

// analyzeAssignStatement ensures the assigned variable has been declared
// and that the type of the assigned value matches the declared type.
func (a *Analyzer) analyzeAssignStatement(n *ast.AssignStatement) symbol.Symbol {
	var sym symbol.Symbol
	sym = symbol.AnySymbol()
	entry, exists := a.findVarSymbolInScope(n.Name.Value)
	if n.Value != nil {
		var expected symbol.Symbol
		if exists {
			expected = symbol.WithoutActive(entry.Sym)
		}
		sym = a.analyzeExpecting(n.Value, expected)
	}

	if !exists {
		a.reportError(n.Token, fmt.Sprintf("semantic error: undeclared variable '%s'. Use 'let' to declare it.", n.Name.Value))
	} else if entry.IsConstant {
		a.reportError(n.Token, fmt.Sprintf("semantic error: cannot assign to constant variable '%s'", n.Name.Value))
	} else {
		if n.Value != nil && isEmptyLiteral(n.Value) {
			sym = a.typeEmptyLiteral(n.Value, entry.Sym)
		}
		// Recorded so the IL generator can tell an active target apart from
		// a plain one — this
		// bypasses a.analyze(n.Name), which would otherwise also run
		// analyzeIdentifier's purity/moved-variable checks against a write
		// target, not a read.
		a.nodeSymbols[n.Name] = entry.Sym
		a.nodeDefinitions[n.Name] = entry.DefinitionToken
		a.enforcePurity(n.Name, n.Token)
		a.noteChange(n.Name, n.Token, "assigned again")
		a.noteAssigned(n.Name.Value, entry.Sym, sym)
		expectedType := entry.Sym
		if !expectedType.Equals(sym) && expectedType.Type() != environment.ANY_OBJ && sym.Type() != environment.ANY_OBJ {
			a.reportError(n.Token, fmt.Sprintf("type error: cannot assign %s to variable '%s' of type %s", sym.String(), n.Name.Value, expectedType.String()))
		}
	}

	return sym
}

// analyzeBlockStatement analyzes a block of statements within a new scope,
// returning the type of the last statement in the block.
func (a *Analyzer) analyzeBlockStatement(n *ast.BlockStatement) symbol.Symbol {
	a.pushScope()
	var lastSymbol symbol.Symbol = symbol.NewBasicSymbol(environment.ANY_OBJ)
	for _, s := range n.Statements {
		if importStmt, isImport := s.(*ast.ImportStatement); isImport {
			a.reportError(importStmt.Token, "semantic error: import statements are only allowed at the top-level of a file")
		}
		a.analyzeAnnotations(s)
		lastSymbol = a.analyze(s)
	}
	a.popScope()
	return lastSymbol
}

// analyzeTypeAliasStatement resolves the parameter and return types for a type alias
// and registers the resulting function signature in the analyzer's type registry.
// analyzeTypeAliasStatement resolves the parameter and return types for a type alias
// and registers the resulting function signature in the analyzer's type registry.
func (a *Analyzer) analyzeTypeConstraintStatement(n *ast.TypeConstraintStatement) symbol.Symbol {
	a.requireTopLevel(n.Token, "define")
	a.checkNameAvailable(n.Token, n.Name.Value)

	baseType, ok := a.resolveTypeRef(n.Token, n.BaseType.Value)
	if !ok {
		a.reportError(n.BaseType.Token, fmt.Sprintf("semantic error: base type '%s' is not declared", n.BaseType.Value))
		return symbol.AnySymbol()
	}

	constraint := symbol.NewConstraintSymbol(n.Name.Value, baseType, n.Predicate)
	if a.globalEnv != nil {
		constraint.FilePath = a.globalEnv.FileName
	}
	a.declareType(n.Name.Value, constraint)
	a.recordTypeDeclaration(n.Name)
	a.nodeSymbols[n.BaseType] = baseType
	a.nodeSymbols[n.Name] = constraint

	// Verify predicate has correct type signature fn(BaseType) -> Boolean
	fnType := a.analyze(n.Predicate)
	if fnSym, ok := fnType.(*symbol.FunctionSymbol); ok {
		if len(fnSym.ParamTypes()) != 1 || !fnSym.ParamTypes()[0].Equals(baseType) {
			a.reportError(n.Token, fmt.Sprintf("type error: constraint predicate must accept a single argument of type %s", n.BaseType.Value))
		}
		if fnSym.ReturnType().Type() != environment.BOOLEAN_OBJ {
			a.reportError(n.Token, "type error: constraint predicate must return Boolean")
		}
	} else if fnType.Type() != environment.ANY_OBJ {
		a.reportError(n.Token, "type error: constraint predicate must be a function")
	}

	return constraint
}

// requireTopLevel reports a semantic error if a type-introducing statement
// (type/define/union) appears anywhere other than a module's top level.
// Standardized across all three: a function-scoped type would only ever be
// usable within that one function, which cuts against the very reason
// these declarations exist in Cajá - building DSL trees whose types are
// shared between a builder function and a separate evaluator function.
func (a *Analyzer) requireTopLevel(tok lexer.Token, keyword string) {
	if len(a.scopes) > 1 {
		a.reportError(tok, fmt.Sprintf("semantic error: '%s' can only be declared at the top level of a module", keyword))
	}
}

// analyzeUnionStatement resolves each listed variant to an already-declared
// struct type and registers a UnionSymbol under the union's own name. A
// union is a compile-time-only label - it has no runtime representation of
// its own, unlike a struct definition.
func (a *Analyzer) analyzeUnionStatement(n *ast.UnionStatement) symbol.Symbol {
	a.requireTopLevel(n.Token, "union")
	a.checkNameAvailable(n.Token, n.Name.Value)

	variants := make(map[string]*symbol.StructDefSymbol)
	for _, variantIdent := range n.Variants {
		variantSym, ok := a.findTypeSymbolInTypesRaw(variantIdent.Value)
		if !ok {
			a.reportError(variantIdent.Token, fmt.Sprintf("semantic error: undefined type '%s'", variantIdent.Value))
			continue
		}
		structDef, ok := variantSym.(*symbol.StructDefSymbol)
		if !ok {
			a.reportError(variantIdent.Token, fmt.Sprintf("type error: union variant '%s' must be a struct type", variantIdent.Value))
			continue
		}
		if len(structDef.TypeParameters) > 0 {
			a.reportError(variantIdent.Token, fmt.Sprintf("type error: union variant '%s' cannot be a generic struct type", variantIdent.Value))
			continue
		}
		if _, dup := variants[structDef.Name]; dup {
			a.reportError(variantIdent.Token, fmt.Sprintf("semantic error: duplicate union variant '%s'", structDef.Name))
			continue
		}
		variants[structDef.Name] = structDef
		a.nodeSymbols[variantIdent] = structDef
	}

	union := symbol.NewUnionSymbol(n.Name.Value, variants, a.globalEnv.FileName)
	a.declareType(n.Name.Value, union)
	a.recordTypeDeclaration(n.Name)
	a.nodeSymbols[n.Name] = union

	if n.IsPrivate {
		if len(a.scopes) > 1 {
			a.reportError(n.Token, "semantic error: 'private' modifier is only allowed at the top-level of a module")
		} else {
			a.privates[n.Name.Value] = true
		}
	}

	return union
}

// analyzeEnumStatement resolves each member's literal value, infers the
// enum's backing type from them (currently only String literals are
// supported — Number-backed enums are a natural future extension, not
// implemented yet), and registers an EnumSymbol under the enum's own name.
//
// Unlike every other type-introducing statement (type/define/union), an
// enum is declared into BOTH the type registry (declareType, so
// `property: CSSProperty` resolves as a parameter type) and the value scope
// (declare, so `CSSProperty.Padding` resolves as a PropertyExpression the
// normal way — analyzePropertyExpression calls a.analyze on the Object side,
// which only ever looks in value scope, never the type registry). This dual
// registration is deliberate and specific to enums: struct/union names
// don't need it because struct instantiation is parsed as a distinct
// StructLiteral node (carrying the struct name as a plain string), not as
// property access on the bare type name.
func (a *Analyzer) analyzeEnumStatement(n *ast.EnumStatement) symbol.Symbol {
	a.requireTopLevel(n.Token, "enum")
	a.checkNameAvailable(n.Token, n.Name.Value)

	members := make(map[string]string)
	var backingType environment.ObjectType
	seen := make(map[string]bool)

	for _, m := range n.Members {
		if seen[m.Name.Value] {
			a.reportError(m.Name.Token, fmt.Sprintf("semantic error: duplicate enum member '%s' in enum '%s'", m.Name.Value, n.Name.Value))
			continue
		}
		seen[m.Name.Value] = true

		strLit, ok := m.Value.(*ast.StringLiteral)
		if !ok {
			a.reportError(m.Name.Token, fmt.Sprintf("semantic error: enum member '%s' must be a literal (only String literals are supported today)", m.Name.Value))
			continue
		}

		backingType = environment.STRING_OBJ
		members[m.Name.Value] = strLit.Value
	}

	if len(n.Members) == 0 {
		a.reportError(n.Token, fmt.Sprintf("semantic error: enum '%s' must declare at least one member", n.Name.Value))
	}
	if backingType == "" {
		backingType = environment.ANY_OBJ
	}

	enumSym := symbol.NewEnumSymbol(n.Name.Value, members, backingType, a.globalEnv.FileName)
	a.declareType(n.Name.Value, enumSym)
	a.declare(n.Name.Value, enumSym, true, n.Name.Token)
	a.nodeSymbols[n.Name] = enumSym

	if n.IsPrivate {
		if len(a.scopes) > 1 {
			a.reportError(n.Token, "semantic error: 'private' modifier is only allowed at the top-level of a module")
		} else {
			a.privates[n.Name.Value] = true
		}
	}

	return enumSym
}

// analyzeIsExpression narrows a union-typed value to one of its listed
// variants, e.g. `animal is Cat`, resolving to Cat? (nil at runtime if the
// value isn't actually a Cat).
func (a *Analyzer) analyzeIsExpression(n *ast.IsExpression) symbol.Symbol {
	leftSym := a.analyze(n.Left)

	variantSym, ok := a.findTypeSymbolInTypesRaw(n.TypeName.String())
	if !ok {
		a.reportError(n.Token, fmt.Sprintf("semantic error: undefined type '%s'", n.TypeName))
		return symbol.AnySymbol()
	}
	// The narrowed-to type is a real reference, so make it hoverable and jumpable the
	// same way an annotation's references are.
	a.recordTypeRefUse(n.TypeName, variantSym)

	variantStructDef, ok := variantSym.(*symbol.StructDefSymbol)
	if !ok {
		a.reportError(n.Token, fmt.Sprintf("type error: 'is' target '%s' must be a struct type", n.TypeName))
		return symbol.AnySymbol()
	}

	if leftSym.Type() != environment.ANY_OBJ {
		unionSym, ok := leftSym.(*symbol.UnionSymbol)
		if !ok {
			a.reportError(n.Token, fmt.Sprintf("type error: 'is' can only be used on a union type, got %s", leftSym.String()))
			return &symbol.NullableSymbol{Underlying: variantStructDef}
		}
		// Key by the resolved struct's own (unqualified) name, not the raw
		// TypeName string - n.TypeName may be module-qualified (e.g.
		// "animals.Cat") while UnionSymbol.Variants is always keyed by the
		// bare struct name, matching how StructDefSymbol.Name is stored.
		if _, isVariant := unionSym.Variants[variantStructDef.Name]; !isVariant {
			a.reportError(n.Token, fmt.Sprintf("type error: '%s' is not a variant of union '%s'", n.TypeName, unionSym.Name))
		}
	}

	return &symbol.NullableSymbol{Underlying: variantStructDef}
}

func (a *Analyzer) analyzeTypeAliasStatement(n *ast.TypeAliasStatement) symbol.Symbol {
	a.requireTopLevel(n.Token, "type")
	a.checkNameAvailable(n.Token, n.Name.Value)

	var aliasedSymbol symbol.Symbol

	// Temporarily register TypeParameters into the registry to support recursive lookups (e.g. fn(T) -> T)
	for _, tp := range n.TypeParameters {
		a.declareType(tp, symbol.NewGenericSymbol(tp))
	}

	if n.Signature != nil {
		var paramTypes []symbol.Symbol

		for _, pt := range n.Signature.ParamTypes {
			paramSymbol, ok := a.resolveTypeExpr(n.Token, pt)
			if !ok {
				a.reportError(n.Token, fmt.Sprintf("type error: cannot resolve type name for %s", pt))
			}
			paramTypes = append(paramTypes, paramSymbol)
		}

		var returnType symbol.Symbol
		if n.Signature.ReturnType.Text() != "" {
			resolvedReturn, ok := a.resolveTypeExpr(n.Token, n.Signature.ReturnType)
			if !ok {
				a.reportError(n.Token, fmt.Sprintf("type error: cannot resolve type name for %s", n.Signature.ReturnType.Text()))
			}
			returnType = resolvedReturn
		}

		fnSym := symbol.NewFunctionSymbol("", n.Name.Value, nil, nil, len(n.Signature.ParamTypes), paramTypes, returnType)
		if len(n.TypeParameters) > 0 {
			fnSym.TypeParameters = n.TypeParameters
		}
		aliasedSymbol = fnSym
	} else if n.StructDefinition != nil {
		fields := make(map[string]symbol.StructFieldSymbol)
		aliasedSymbol = symbol.NewStructDefSymbol(n.Name.Value, n.TypeParameters, fields, a.globalEnv.FileName)

		// Pre-register the struct in the type registry to allow recursive definitions
		a.declareType(n.Name.Value, aliasedSymbol)
		a.recordTypeDeclaration(n.Name)

		for _, field := range n.StructDefinition.Fields {
			if _, exists := fields[field.Name.Value]; exists {
				a.reportError(n.Token, fmt.Sprintf("semantic error: duplicate field '%s' in struct '%s'", field.Name.Value, n.Name.Value))
				continue
			}
			fieldSym, ok := a.resolveTypeExpr(n.Token, field.Type)
			if !ok {
				a.reportError(n.Token, fmt.Sprintf("type error: cannot resolve type name for %s", field.Type))
			}
			fields[field.Name.Value] = symbol.StructFieldSymbol{
				Type:       fieldSym,
				IsConstant: field.IsConstant,
			}
			// The field name is the obvious thing to hover in a struct body; without
			// this it resolves to nothing, because a field declaration is never
			// analyzed as an identifier reference.
			a.recordDeclarationName(field.Name, fieldSym)
		}
	} else if n.TargetType.Text() != "" {
		resolvedSymbol, ok := a.resolveTypeExpr(n.Token, n.TargetType)
		if !ok {
			a.reportError(n.Token, fmt.Sprintf("type error: cannot resolve type name for %s", n.TargetType.Text()))
		}
		aliasedSymbol = resolvedSymbol
	}

	// Clean up temporary TypeParameters
	for _, tp := range n.TypeParameters {
		a.deleteType(tp)
	}

	a.declareType(n.Name.Value, aliasedSymbol)
	a.recordTypeDeclaration(n.Name)

	if n.IsPrivate {
		if len(a.scopes) > 1 {
			a.reportError(n.Token, "semantic error: 'private' modifier is only allowed at the top-level of a module")
		} else {
			a.privates[n.Name.Value] = true
		}
	}

	return aliasedSymbol
}

// analyzeExpressionStatement wraps the analysis of the inner expression.
func (a *Analyzer) analyzeExpressionStatement(n *ast.ExpressionStatement) symbol.Symbol {
	if conditional, ok := n.Expression.(*ast.IfExpression); ok {
		return a.analyzeConditional(conditional, a.analyzeBlockStatement)
	}
	if n.Expression != nil {
		return a.analyzeTopLevelValue(n.Expression)
	}
	return symbol.AnySymbol()
}

// analyzeIdentifier resolves the identifier in the current and outer scopes,
// logging an error if it has not been declared.
func (a *Analyzer) analyzeIdentifier(n *ast.Identifier) symbol.Symbol {
	if entry, ok := a.findVarSymbolInScope(n.Value); ok {
		// Two wildcard imports offered this name, so the bare form is
		// ambiguous. This is the only place the ambiguity is reported —
		// importing both modules is always legal, and only reaching for the
		// colliding name is an error. Analysis deliberately continues with the
		// first origin's symbol rather than bailing to Any, so a single
		// mistake produces a single error instead of a cascade.
		if len(entry.WildcardModules) > 1 {
			a.reportError(n.Token, fmt.Sprintf(
				"semantic error: ambiguous reference to '%s': wildcard-imported from %s. Suggestion: qualify it (%s)",
				n.Value,
				formatModuleList(entry.WildcardModules),
				formatQualifiedSuggestions(entry.WildcardModules, n.Value)))
		}
		if entry.IsMoved {
			a.reportError(n.Token, fmt.Sprintf("semantic error: use of moved variable '%s'", n.Value))
		}
		a.noteCapture(n, entry)
		if a.functionDepth > 0 && entry.FunctionDepth == 0 {
			if !entry.IsConstant && !entry.IsImport && entry.Sym.Type() != environment.FUNCTION_OBJ && entry.Sym.Type() != environment.MODULE_OBJ {
				a.reportError(n.Token, fmt.Sprintf("semantic error: pure functions cannot capture global/module variable '%s'. Suggestion: declare it with 'const', or pass it as a parameter", n.Value))
			}
		}
		a.nodeDefinitions[n] = entry.DefinitionToken
		a.noteFunction(n, entry.Function)
		if entry.IsImport && entry.FilePath != "" {
			// Both maps need this use-site node: GetImportedModule
			// (nodeImportedFiles) says which built-in a bare call like
			// `max(...)` means, and GetDefinition (nodeDefinitionFiles) where
			// a name from a CUSTOM module is declared.
			//
			// nodeDefinitionFiles specifically is skipped for a builtin
			// module: entry.FilePath there is a synthetic module name
			// ("math"), not a real file on disk, and GetDefinition is also
			// what the LSP's go-to-definition uses to build a URI — pointing
			// it at a nonexistent "math.caja" would be wrong.
			if _, _, isBuiltin := symbol.GetStandardModule(entry.FilePath); !isBuiltin {
				if a.nodeDefinitionFiles == nil {
					a.nodeDefinitionFiles = make(map[ast.Node]string)
				}
				a.nodeDefinitionFiles[n] = entry.FilePath
			}
			if a.nodeImportedFiles == nil {
				a.nodeImportedFiles = make(map[ast.Node]string)
			}
			a.nodeImportedFiles[n] = entry.FilePath
		}
		return a.known(n, entry)
	}

	a.reportError(n.Token, fmt.Sprintf("semantic error: undeclared variable '%s'. Use 'let' to declare it.", n.Value))
	return symbol.AnySymbol()
}

// reportMoveReactConflict reports the shared "move and react cannot be
// combined on the same argument" error if n.Right is itself a
// PrefixExpression using the *other* of move/react — called from both the
// "move" and "react" cases of analyzePrefixExpression below, since the
// conflict and its message are the same regardless of which one is
// outermost (`move react x` and `react move x` are both rejected).
func (a *Analyzer) reportMoveReactConflict(n *ast.PrefixExpression) bool {
	innerPrefix, ok := n.Right.(*ast.PrefixExpression)
	if !ok || innerPrefix.Operator == n.Operator || (innerPrefix.Operator != "move" && innerPrefix.Operator != "react") {
		return false
	}
	a.reportError(n.Token, "semantic error: 'move' and 'react' cannot be combined on the same argument — react requires re-reading the active variable on future updates, but move consumes it once")
	return true
}

// analyzePrefixExpression ensures the right side of a prefix operator
// matches the operator's expected type.
func (a *Analyzer) analyzePrefixExpression(n *ast.PrefixExpression) symbol.Symbol {
	rightSymbol := a.analyze(n.Right)
	switch n.Operator {
	case "!", "-":
		if a.reportNullable(n.Token, fmt.Sprintf("operator '%s'", n.Operator), rightSymbol) {
			return symbol.AnySymbol()
		}
	}
	switch n.Operator {
	case "!":
		if rightSymbol.Type() != environment.BOOLEAN_OBJ {
			a.reportError(n.Token, fmt.Sprintf("type error: operator '!' requires a Boolean, got %s", rightSymbol.Type()))
		}
		return symbol.NewBasicSymbol(environment.BOOLEAN_OBJ)
	case "-":
		if rightSymbol.Type() != environment.NUMBER_OBJ {
			a.reportError(n.Token, fmt.Sprintf("type error: operator '-' requires a Number, got %s", rightSymbol.Type()))
		}
		return symbol.NewBasicSymbol(environment.NUMBER_OBJ)
	case "move":
		if a.reportMoveReactConflict(n) {
			return rightSymbol
		}
		a.noteChange(n.Right, n.Token, moved)
		if ident, ok := n.Right.(*ast.Identifier); ok {
			entry, exists := a.findVarSymbolInScope(ident.Value)
			if exists && entry.IsConstant {
				a.reportError(n.Token, fmt.Sprintf("semantic error: cannot move constant variable '%s'", ident.Value))
			} else {
				a.markVarMoved(ident.Value)
			}
		}
		return rightSymbol
	case "react":
		if a.reportMoveReactConflict(n) {
			return symbol.AnySymbol()
		}
		ident, ok := n.Right.(*ast.Identifier)
		if !ok {
			a.reportError(n.Token, "semantic error: 'react' requires a plain active variable, not an expression")
			return symbol.AnySymbol()
		}
		_, isActive := a.nodeSymbols[ident].(*symbol.ActiveSymbol)
		if !isActive {
			// Skip the redundant error when rightSymbol is already ANY_OBJ
			// (e.g. an undeclared variable — analyzeIdentifier already
			// reported that on its own).
			if rightSymbol.Type() != environment.ANY_OBJ {
				a.reportError(n.Token, fmt.Sprintf("semantic error: 'react' requires an active variable, got '%s' of type %s", ident.Value, rightSymbol.String()))
			}
			return rightSymbol
		}
		return rightSymbol
	default:
		a.reportError(n.Token, fmt.Sprintf("semantic error: unknown prefix operator '%s'", n.Operator))
		return symbol.AnySymbol()
	}
}

// analyzeInfixExpression ensures that both the left and right operands
// are of appropriate types for the given operator.
// reportNullable reports the first of the values that can be nil, for a place
// that needs the value itself. Type() doesn't tell the two apart, because a
// nullable type gives the one of the value.
func (a *Analyzer) reportNullable(token lexer.Token, place string, values ...symbol.Symbol) bool {
	for _, value := range values {
		if nullable, ok := value.(*symbol.NullableSymbol); ok {
			a.reportError(token, fmt.Sprintf("type error: %s requires a value that can't be nil, got %s. Suggestion: check it first, as in 'if (x != nil)', or use '?>' to call a function with it if there is one", place, nullable))
			return true
		}
	}
	return false
}

func (a *Analyzer) analyzeInfixExpression(n *ast.InfixExpression) symbol.Symbol {
	leftSymbol, learn := a.analyzeCondition(n.Left)
	var rightSymbol symbol.Symbol
	if n.Operator == "and" || n.Operator == "or" {
		rightSymbol = a.analyzeRightSide(n.Right, n.Operator == "and", learn)
	} else {
		rightSymbol = a.analyze(n.Right)
	}

	if n.Operator != "==" && n.Operator != "!=" && a.reportNullable(n.Token, fmt.Sprintf("operator '%s'", n.Operator), leftSymbol, rightSymbol) {
		return symbol.AnySymbol()
	}

	if result := a.checkOpenTypes(n, leftSymbol, rightSymbol); result != nil {
		return result
	}

	if leftSymbol.Type() == environment.ANY_OBJ || rightSymbol.Type() == environment.ANY_OBJ {
		return symbol.NewBasicSymbol(environment.ANY_OBJ)
	}

	switch n.Operator {
	case "+":
		if leftSymbol.Type() == environment.NUMBER_OBJ && rightSymbol.Type() == environment.NUMBER_OBJ {
			return symbol.NewBasicSymbol(environment.NUMBER_OBJ)
		}
		if leftSymbol.Type() == environment.STRING_OBJ && rightSymbol.Type() == environment.STRING_OBJ {
			return symbol.NewBasicSymbol(environment.STRING_OBJ)
		}
		a.reportError(n.Token, fmt.Sprintf("type error: cannot add %s and %s", leftSymbol.Type(), rightSymbol.Type()))
		return symbol.NewBasicSymbol(environment.ANY_OBJ)

	case "-", "*", "/", "%", "^":
		if leftSymbol.Type() != environment.NUMBER_OBJ || rightSymbol.Type() != environment.NUMBER_OBJ {
			a.reportError(n.Token, fmt.Sprintf("type error: operator '%s' requires two Numbers, got %s and %s", n.Operator, leftSymbol.Type(), rightSymbol.Type()))
			return symbol.NewBasicSymbol(environment.ANY_OBJ)
		}
		return symbol.NewBasicSymbol(environment.NUMBER_OBJ)

	case "<", ">", "<=", ">=":
		a.checkOrdered(n, leftSymbol, rightSymbol)
		return symbol.NewBasicSymbol(environment.BOOLEAN_OBJ)

	case "==", "!=":
		// Allow comparison if they are the same type, or if one is NULL_OBJ and the other is a NullableSymbol, ANY_OBJ, Struct, Array, or Function.
		_, leftNullable := leftSymbol.(*symbol.NullableSymbol)
		_, rightNullable := rightSymbol.(*symbol.NullableSymbol)

		// A second check for nil isn't needed, but does no harm.
		isValid := leftSymbol.Type() == rightSymbol.Type() || a.isCheckedAgain(n)
		if !isValid {
			if leftSymbol.Type() == environment.NULL_OBJ && (rightNullable || rightSymbol.Type() == environment.ANY_OBJ || environment.IsReferenceType(rightSymbol.Type())) {
				isValid = true
			} else if rightSymbol.Type() == environment.NULL_OBJ && (leftNullable || leftSymbol.Type() == environment.ANY_OBJ || environment.IsReferenceType(leftSymbol.Type())) {
				isValid = true
			}
		}

		if !isValid {
			a.reportError(n.Token, fmt.Sprintf("type error: cannot compare %s and %s using '%s'", leftSymbol.Type(), rightSymbol.Type(), n.Operator))
		}
		return symbol.NewBasicSymbol(environment.BOOLEAN_OBJ)

	case "and", "or", "xor":
		if leftSymbol.Type() != environment.BOOLEAN_OBJ || rightSymbol.Type() != environment.BOOLEAN_OBJ {
			a.reportError(n.Token, fmt.Sprintf("type error: operator '%s' requires two Booleans, got %s and %s", n.Operator, leftSymbol.Type(), rightSymbol.Type()))
		}
		return symbol.NewBasicSymbol(environment.BOOLEAN_OBJ)
	}

	return symbol.AnySymbol()
}

// checkOpenTypes reports an operator for a value of a type parameter, which can
// stand for a type without that operator. It returns the type of the result, or
// nil if there is nothing to report.
func (a *Analyzer) checkOpenTypes(n *ast.InfixExpression, left, right symbol.Symbol) symbol.Symbol {
	open, ok := left.(*symbol.GenericSymbol)
	other := right
	if !ok {
		if open, ok = right.(*symbol.GenericSymbol); !ok {
			return nil
		}
		other = left
	}
	switch n.Operator {
	case "<", ">", "<=", ">=":
		a.reportError(n.Token, fmt.Sprintf("type error: operator '%s' can't compare values of type %s, because it can stand for a type without an order. Suggestion: add a parameter that compares them, such as 'comesBefore: fn(%s, %s) -> Boolean'", n.Operator, open, open, open))
		return symbol.NewBasicSymbol(environment.BOOLEAN_OBJ)
	case "+", "-", "*", "/", "%", "^":
		suggestion := fmt.Sprintf("add a parameter that combines them, such as 'combine: fn(%s, %s) -> %s'", open, open, open)
		if n.Operator == "+" && other.Type() == environment.STRING_OBJ {
			suggestion = "put the value into the text, as in \"${value}\""
		}
		a.reportError(n.Token, fmt.Sprintf("type error: operator '%s' can't be used with values of type %s, because it can stand for any type. Suggestion: %s", n.Operator, open, suggestion))
		return symbol.AnySymbol()
	case "and", "or", "xor":
		a.reportError(n.Token, fmt.Sprintf("type error: operator '%s' requires two Booleans, got %s and %s", n.Operator, left, right))
		return symbol.NewBasicSymbol(environment.BOOLEAN_OBJ)
	}
	return nil
}

// checkOrdered reports two values that have no order between them.
func (a *Analyzer) checkOrdered(n *ast.InfixExpression, left, right symbol.Symbol) {
	switch left.Type() {
	case environment.NUMBER_OBJ, environment.DATE_OBJ, environment.STRING_OBJ:
		if left.Type() != right.Type() {
			break
		}
		// The order of the texts behind the names would surprise: with
		// Low = "low" and High = "high", High comes first.
		for _, side := range []symbol.Symbol{left, right} {
			if enum, ok := side.(*symbol.EnumSymbol); ok && left.Type() == environment.STRING_OBJ {
				a.reportError(n.Token, fmt.Sprintf("type error: operator '%s' can't compare values of the enum %s, because its members have no order", n.Operator, enum))
				return
			}
		}
		return
	}
	a.reportError(n.Token, fmt.Sprintf("type error: operator '%s' requires two Numbers, two Strings or two Dates, got %s and %s", n.Operator, left.Type(), right.Type()))
}

// analyzeIfExpression analyzes an if whose value something uses. That is the
// one of the last expression in the branch that runs.
func (a *Analyzer) analyzeIfExpression(n *ast.IfExpression) symbol.Symbol {
	if n.Alternative == nil {
		a.reportError(n.Token, "semantic error: an 'if' used as a value needs an 'else'")
		a.analyzeConditional(n, a.analyzeBlockStatement)
		return symbol.AnySymbol()
	}
	var branches []symbol.Symbol
	expected := a.expectedTypeOf(n)
	a.analyzeConditional(n, func(block *ast.BlockStatement) symbol.Symbol {
		value := a.analyzeBranchValue(block, expected)
		if value != nil {
			branches = append(branches, value)
		}
		return value
	})
	switch len(branches) {
	case 0:
		a.reportError(n.Token, "semantic error: this 'if' has no value, because both of its branches return")
		return symbol.AnySymbol()
	case 1:
		return branches[0]
	}
	result := a.commonType(branches[0], branches[1])
	if result == nil {
		a.reportError(n.Token, fmt.Sprintf("type error: the branches of this 'if' have different types, %s and %s", branches[0], branches[1]))
		return symbol.AnySymbol()
	}
	return result
}

// analyzeBranchValue analyzes a branch of an if whose value something uses. It
// gives nil for a branch that returns, and so has no value.
func (a *Analyzer) analyzeBranchValue(block *ast.BlockStatement, expected symbol.Symbol) symbol.Symbol {
	if ast.GuaranteesReturn(block) {
		a.analyzeBlockStatement(block)
		return nil
	}
	a.pushScope()
	defer a.popScope()
	for i, statement := range block.Statements {
		last, isExpression := statement.(*ast.ExpressionStatement)
		if i == len(block.Statements)-1 && isExpression {
			if expected != nil {
				a.pushExpectedType(expected, last.Expression)
				defer a.popExpectedType()
			}
			value := a.analyze(last.Expression)
			if def, ok := value.(*symbol.StructDefSymbol); ok && def.Name == "Nothing" {
				break
			}
			return value
		}
		a.analyze(statement)
	}
	a.reportError(block.Token, "semantic error: a branch of an 'if' used as a value must end with that value")
	return symbol.AnySymbol()
}

// commonType returns the type of something that is either a one or an other,
// or nil if there is none.
func (a *Analyzer) commonType(one, other symbol.Symbol) symbol.Symbol {
	expected := a.peekExpectedType()
	switch {
	case holdsVariants(expected, []symbol.Symbol{one, other}):
		return expected
	case one.Type() == environment.NULL_OBJ && other.Type() != environment.NULL_OBJ:
		return orNil(other)
	case other.Type() == environment.NULL_OBJ && one.Type() != environment.NULL_OBJ:
		return orNil(one)
	case one.Equals(other) && !symbol.IsVague(one):
		return one
	case other.Equals(one):
		return other
	}
	return nil
}

func orNil(sym symbol.Symbol) symbol.Symbol {
	if _, ok := sym.(*symbol.NullableSymbol); ok || sym.Type() == environment.ANY_OBJ {
		return sym
	}
	return &symbol.NullableSymbol{Underlying: sym}
}

// analyzeConditional analyzes the condition, and each branch with the function
// given. It returns the type of the first branch.
func (a *Analyzer) analyzeConditional(n *ast.IfExpression, analyzeBranch func(*ast.BlockStatement) symbol.Symbol) symbol.Symbol {
	condSymbol, learn := a.analyzeCondition(n.Condition)
	if a.reportNullable(n.Token, "condition", condSymbol) {
		// already reported
	} else if condSymbol.Type() != environment.BOOLEAN_OBJ && condSymbol.Type() != environment.ANY_OBJ {
		a.reportError(n.Token, fmt.Sprintf("type error: condition must be a Boolean, got %s", condSymbol.Type()))
	}

	snapshot := a.snapshotMovedVars()
	before := maps.Clone(a.present)

	learn(true)
	trueType := analyzeBranch(n.Consequence)

	movedAfterIf := a.snapshotMovedVars()
	a.restoreMovedVars(snapshot)
	afterIf := a.present
	a.present = before

	learn(false)
	if n.Alternative != nil {
		analyzeBranch(n.Alternative)
	}

	a.unionMovedVars(movedAfterIf)
	switch {
	case ast.GuaranteesReturn(n.Consequence):
		// Only the other branch goes on after the if.
	case n.Alternative != nil && ast.GuaranteesReturn(n.Alternative):
		a.present = afterIf
	default:
		a.present = inBoth(a.present, afterIf)
	}
	return trueType
}

// analyzeCallExpression analyzes a function call to ensure the target is callable,
// verifies the number of arguments matches the function's arity, and checks
// the types of the provided arguments against the function's parameters.
func (a *Analyzer) analyzeCallExpression(n *ast.CallExpression) symbol.Symbol {
	propFn, _ := n.Function.(*ast.PropertyExpression)
	if propFn != nil {
		a.propertyCallSites[propFn] = true
	}
	sym := a.analyze(n.Function)

	// Settle a struct-receiver contest between the struct's own function field
	// and a same-named free function before anything downstream reads sym.
	// preArgs carries any arguments resolution had to analyze, so the checking
	// loop below consumes them instead of analyzing them a second time.
	var preArgs []symbol.Symbol
	if propFn != nil {
		if pending, ok := a.pendingOverloads[propFn]; ok {
			delete(a.pendingOverloads, propFn)
			sym, preArgs = a.resolveStructOverload(n, propFn, pending)
		}
	}

	_, isBuiltin := sym.(*symbol.BuiltinSymbol)
	if isBuiltin {
		if ident, ok := n.Function.(*ast.Identifier); ok {
			modName := a.GetImportedModule(ident)
			if len(n.NamedArguments) > 0 {
				fullName := ident.Value
				if modName != "" {
					fullName = modName + "." + ident.Value
				}
				a.reportError(n.Token, fmt.Sprintf("type error: named arguments are not supported for builtin module function '%s'", fullName))
				return symbol.AnySymbol()
			}
			if builtinSym, handled := a.analyzeBuiltinCall(modName, ident.Value, n); handled {
				return builtinSym
			}
		}

		if prop, ok := n.Function.(*ast.PropertyExpression); ok {
			modName := ""
			if builtinSym, ok := sym.(*symbol.BuiltinSymbol); ok {
				modName = builtinSym.ModuleName
			}
			if modName == "" {
				if objIdent, ok := prop.Object.(*ast.Identifier); ok {
					modName = objIdent.Value
				}
			}
			if len(n.NamedArguments) > 0 {
				fullName := prop.Property.Value
				if modName != "" {
					fullName = modName + "." + prop.Property.Value
				}
				a.reportError(n.Token, fmt.Sprintf("type error: named arguments are not supported for builtin module function '%s'", fullName))
				return symbol.AnySymbol()
			}
			if builtinSym, handled := a.analyzeBuiltinCall(modName, prop.Property.Value, n); handled {
				return builtinSym
			}
		}
	}

	fnSymbol, isFunction := sym.(*symbol.FunctionSymbol)
	if !isFunction {
		if a.reportNullable(n.Token, "a call", sym) {
			return symbol.AnySymbol()
		}
		if sym.Type() != environment.ANY_OBJ && sym.Type() != environment.BUILTIN_OBJ {
			a.reportError(n.Token, fmt.Sprintf("type error: cannot call a non-function (got %s)", sym.Type()))
		}
		return symbol.AnySymbol()
	}

	isUFCS := false
	if propFn != nil {
		_, isUFCS = a.ufcsMatches[propFn]
	}
	literal := a.FunctionOf(n.Function)

	// A UFCS call never supports named arguments, regardless of whether the
	// matched function is a builtin/real module's or a plain local function
	// (which would otherwise legitimately support them on a normal call) —
	// resolveCallArguments has no concept of "argument 0 is implicit",
	// so rather than silently dropping named args for a local-function UFCS
	// call, reject uniformly up front.
	if isUFCS && len(n.NamedArguments) > 0 {
		a.reportError(n.Token, fmt.Sprintf("type error: named arguments are not supported for method-call syntax '%s'", propFn.Property.Value))
		return symbol.AnySymbol()
	}

	// A standard-module function (array.push, string.toUpper, ...) called in
	// its direct qualified form never supports named arguments either — this
	// used to only be checked for BuiltinSymbol-backed modules (above);
	// FunctionSymbol is otherwise indistinguishable from a user-declared
	// function, so ModuleName is what identifies it as a standard-module call
	// here. Those with default values are the exception.
	if len(n.NamedArguments) > 0 && fnSymbol.ModuleName != "" && literal == nil {
		a.reportError(n.Token, fmt.Sprintf("type error: named arguments are not supported for builtin module function '%s'", fnSymbol.ModuleName+"."+fnSymbol.Name))
		return symbol.AnySymbol()
	}

	var argsToCheck []ast.Expression
	receivers := 0
	if isUFCS {
		receivers = 1
	}
	switch {
	case len(n.NamedArguments) > 0 || literal.HasDefault(receivers+len(n.Arguments)):
		plan, ok := a.resolveCallArguments(n, fnSymbol, receivers, literal)
		if !ok {
			return symbol.AnySymbol()
		}
		a.resolvedCallArgs[n] = plan
		argsToCheck, ok = a.GetResolvedCallArguments(n)
		if !ok {
			return symbol.AnySymbol()
		}
		if isUFCS {
			argsToCheck = append([]ast.Expression{propFn.Object}, argsToCheck...)
		}
	case isUFCS:
		if fnSymbol.Type() != environment.ANY_OBJ && len(n.Arguments)+1 != fnSymbol.Arity() {
			a.reportError(n.Token, fmt.Sprintf("arity error: expected %s arguments, got %d", argumentCount(fnSymbol.Arity(), 1, literal), len(n.Arguments)))
		}
		argsToCheck = append([]ast.Expression{propFn.Object}, n.Arguments...)
	default:
		if fnSymbol.Type() != environment.ANY_OBJ && len(n.Arguments) != fnSymbol.Arity() {
			a.reportError(n.Token, fmt.Sprintf("arity error: expected %s arguments, got %d", argumentCount(fnSymbol.Arity(), 0, literal), len(n.Arguments)))
		}
		argsToCheck = n.Arguments
	}

	fits := len(argsToCheck) == len(fnSymbol.ParamTypes())
	inferredTypes := make(map[string]symbol.Symbol)
	hasTypeArguments := len(n.TypeArguments) > 0 && len(n.TypeArguments) == len(fnSymbol.TypeParameters)
	if hasTypeArguments {
		inferredTypes = a.resolveTypeArguments(n.Token, fnSymbol, n.TypeArguments)
	}
	argSymbols := make([]symbol.Symbol, len(argsToCheck))

	for i, arg := range argsToCheck {
		if isDefault(arg) {
			// It was checked where the function is declared.
			argSymbols[i] = fnSymbol.ParamTypes()[i]
			continue
		}
		var expectedArgType symbol.Symbol
		if fnSymbol != nil && i < len(fnSymbol.ParamTypes()) {
			expectedArgType = fnSymbol.ParamTypes()[i]
			if len(fnSymbol.TypeParameters) > 0 {
				// What the arguments before it say about the types, for a
				// function that leaves some out, or an empty list.
				known := maps.Clone(inferredTypes)
				if !hasTypeArguments {
					for j, before := range argsToCheck[:i] {
						if !isEmptyLiteral(before) && !isDefault(before) {
							// A conflict is reported below.
							_ = symbol.Infer(fnSymbol.ParamTypes()[j], argSymbols[j], known)
						}
					}
				}
				expectedArgType = instantiate(expectedArgType, fnSymbol, known)
			}
			a.pushExpectedType(expectedArgType, arg)
		}

		// preArgs holds arguments a struct-overload tiebreak already analyzed;
		// its index 0 is the first EXPLICIT argument, so on a UFCS win (where
		// slot 0 is the receiver) it is offset by one.
		preIdx := i
		if isUFCS {
			preIdx = i - 1
		}

		switch {
		case isUFCS && i == 0:
			// arg is ufcsProp.Object, already analyzed by analyzePropertyExpression
			// (which is how a `move`/`react` receiver already got its side effects
			// applied) — re-analyzing here would duplicate diagnostics and, for a
			// `(move x).push(...)` receiver, double-mark the move.
			// An active receiver is only read, like any other argument.
			receiver, _ := a.GetSymbol(arg)
			argSymbols[i] = symbol.WithoutActive(receiver)
		case preIdx >= 0 && preIdx < len(preArgs):
			argSymbols[i] = preArgs[preIdx]
		default:
			argSymbols[i] = a.analyze(arg)
		}

		if expectedArgType != nil {
			a.popExpectedType()
		}
	}

	// First pass: resolve explicit type arguments or infer generic type parameters
	if len(fnSymbol.TypeParameters) > 0 {
		if len(n.TypeArguments) > 0 {
			if !hasTypeArguments {
				a.reportError(n.Token, fmt.Sprintf("arity error: expected %d generic type arguments, got %d", len(fnSymbol.TypeParameters), len(n.TypeArguments)))
			}
		} else {
			infer := func(i int) {
				if err := symbol.Infer(fnSymbol.ParamTypes()[i], argSymbols[i], inferredTypes); err != nil {
					fits = false
					a.reportError(n.Token, fmt.Sprintf("type inference error: %v", err))
				}
			}
			var generic []int
			for i := range argsToCheck {
				// An empty literal says nothing about the types, and a generic
				// function depends on what the others say.
				if i >= len(fnSymbol.ParamTypes()) || isEmptyLiteral(argsToCheck[i]) || isDefault(argsToCheck[i]) {
					continue
				}
				if function, ok := argSymbols[i].(*symbol.FunctionSymbol); ok && len(function.TypeParameters) > 0 {
					generic = append(generic, i)
					continue
				}
				infer(i)
			}
			for _, i := range generic {
				infer(i)
			}
			a.inferFromPlace(n, fnSymbol, inferredTypes)
			for i, sym := range argSymbols {
				if i < len(fnSymbol.ParamTypes()) && sym.Type() == environment.ANY_OBJ {
					symbol.InferAny(fnSymbol.ParamTypes()[i], inferredTypes)
				}
			}
		}
		for i, arg := range argsToCheck {
			if i < len(fnSymbol.ParamTypes()) && isEmptyLiteral(arg) {
				argSymbols[i] = a.typeEmptyLiteral(arg, instantiate(fnSymbol.ParamTypes()[i], fnSymbol, inferredTypes))
			}
		}
	} else if len(n.TypeArguments) > 0 {
		a.reportError(n.Token, fmt.Sprintf("arity error: expected 0 generic type arguments, got %d", len(n.TypeArguments)))
	}

	for i := range argsToCheck {
		argSymbol := argSymbols[i]

		if i < len(fnSymbol.ParamTypes()) && !isDefault(argsToCheck[i]) {
			expectedType := fnSymbol.ParamTypes()[i]
			if !instantiate(expectedType, fnSymbol, inferredTypes).Equals(argSymbol) {
				fits = false
				finalExpected := symbol.Substitute(expectedType, inferredTypes)
				a.reportError(n.Token, fmt.Sprintf("type error: argument %d expected %s, got %s", i+1, finalExpected.String(), argSymbol.String()))
			}
		}
	}

	if fnSymbol.ReturnType() != nil {
		if unknown := unknownIn(fnSymbol, inferredTypes); unknown != "" && fits {
			a.reportUnknownType(n, fnSymbol, unknown)
			return symbol.AnySymbol()
		}
		return instantiate(fnSymbol.ReturnType(), fnSymbol, inferredTypes)
	}

	return symbol.AnySymbol()
}

// analyzeDefaults checks the default values of a function that is about to be
// declared. Any other value has none.
func (a *Analyzer) analyzeDefaults(literal *ast.FunctionLiteral) {
	if literal == nil {
		return
	}
	optional := ""
	for _, parameter := range literal.Parameters {
		if parameter.Default == nil {
			if optional != "" {
				a.reportError(parameter.Token, fmt.Sprintf("semantic error: parameter '%s' needs a default value too, because '%s' before it has one", parameter.Name, optional))
			}
			continue
		}
		optional = parameter.Name
		a.analyze(parameter.DefaultFunction())
	}
}

// FunctionOf returns the literal that a function is declared with, for a use
// of its name. It is nil for anything else. For a built-in with default values,
// it only has the parameters.
func (a *Analyzer) FunctionOf(name ast.Node) *ast.FunctionLiteral {
	if property, ok := name.(*ast.PropertyExpression); ok {
		name = property.Property
	}
	return a.nodeFunctions[name]
}

func (a *Analyzer) noteFunction(name *ast.Identifier, literal *ast.FunctionLiteral) {
	if literal != nil {
		a.nodeFunctions[name] = literal
	}
}

// argumentCount says how many arguments a call takes after the receivers.
func argumentCount(arity, receivers int, literal *ast.FunctionLiteral) string {
	required := arity
	for required > receivers && literal.HasDefault(required-1) {
		required--
	}
	if required < arity {
		return fmt.Sprintf("%d to %d", required-receivers, arity-receivers)
	}
	return strconv.Itoa(arity - receivers)
}

func isDefault(argument ast.Expression) bool {
	_, ok := argument.(*ast.DefaultArgument)
	return ok
}

// isEmptyLiteral reports whether expr is an array or a map without items, or
// an array of only those.
func isEmptyLiteral(expr ast.Expression) bool {
	switch e := expr.(type) {
	case *ast.ArrayLiteral:
		return !slices.ContainsFunc(e.Elements, func(element ast.Expression) bool { return !isEmptyLiteral(element) })
	case *ast.MapLiteral:
		return len(e.Pairs) == 0
	}
	return false
}

// typeEmptyLiteral gives an empty literal the type that its place asks for, and
// returns the type it got.
func (a *Analyzer) typeEmptyLiteral(expr ast.Expression, wanted symbol.Symbol) symbol.Symbol {
	if nullable, ok := wanted.(*symbol.NullableSymbol); ok {
		wanted = nullable.Underlying
	}
	var sym symbol.Symbol
	switch e := expr.(type) {
	case *ast.ArrayLiteral:
		var item symbol.Symbol = symbol.AnySymbol()
		if array, ok := wanted.(*symbol.ArraySymbol); ok {
			item = array.ElementSymbol()
		}
		for i, element := range e.Elements {
			if elementType := a.typeEmptyLiteral(element, item); i == 0 && item.Type() == environment.ANY_OBJ {
				item = elementType
			}
		}
		sym = symbol.NewArraySymbol(item)
	default:
		sym = symbol.NewMapSymbol(symbol.AnySymbol(), symbol.AnySymbol())
		if m, ok := wanted.(*symbol.MapSymbol); ok {
			sym = m
		}
	}
	a.nodeSymbols[expr] = sym
	return sym
}

// callArgSource records where one parameter slot's argument expression lives
// in the call's AST: either an index into Arguments (positional) or into
// NamedArguments. Storing indices rather than the expressions themselves is
// what lets GetResolvedCallArguments read through to the live AST.
type callArgSource struct {
	positionalIndex int // -1 when this slot came from a named argument
	namedIndex      int // -1 when this slot came from a positional argument
	// parameter is set if the call leaves this out, and gets the default.
	parameter string
}

// resolveCallArguments maps a call's positional and named arguments onto
// fnSymbol's parameter slots, for a call that used at least one named
// argument, or leaves out some that have a default value. The first parameters
// are for the receivers of a method call, which the result leaves out.
// Positional arguments fill parameters left-to-right; named
// arguments name the remaining ones and must still appear in the function's
// declared parameter order, so a call always reads in the same order the
// function was defined. Reports every applicable error (unknown parameter
// name, out-of-order name, a parameter supplied both positionally and by
// name, a duplicate, too many positional arguments, or a still-missing
// parameter) and returns (nil, false) if any occurred -- the caller must not
// type-check a partially-resolved list.
func (a *Analyzer) resolveCallArguments(n *ast.CallExpression, fnSymbol *symbol.FunctionSymbol, receivers int, literal *ast.FunctionLiteral) ([]callArgSource, bool) {
	arity := fnSymbol.Arity() - receivers
	paramNames := fnSymbol.ParamNames[min(receivers, len(fnSymbol.ParamNames)):]
	plan := make([]callArgSource, arity)
	for i := range plan {
		plan[i] = callArgSource{positionalIndex: -1, namedIndex: -1}
	}
	filled := make([]bool, arity)
	ok := true

	// Trailing-block/lambda sugar appends its argument positionally but means
	// "bind this to the LAST parameter". With named arguments in play the
	// remaining positional slots no longer run contiguously from 0, so the
	// trailing argument has to be lifted out and placed explicitly -- left in
	// the positional run it would land in slot 0 instead.
	positionalCount := len(n.Arguments)
	hasTrailing := n.HasTrailingArgument && positionalCount > 0
	if hasTrailing {
		positionalCount--
		if arity > 0 {
			plan[arity-1] = callArgSource{positionalIndex: len(n.Arguments) - 1, namedIndex: -1}
			filled[arity-1] = true
		}
	}

	if positionalCount > arity {
		a.reportError(n.Token, fmt.Sprintf("arity error: too many positional arguments: expected at most %d, got %d", arity, positionalCount))
		ok = false
	}
	for i := 0; i < positionalCount && i < arity; i++ {
		if filled[i] {
			// Only reachable when the trailing argument already claimed this
			// slot, i.e. the call fills the last parameter twice.
			a.reportError(n.Token, fmt.Sprintf("arity error: too many positional arguments: expected at most %d, got %d", arity, positionalCount+1))
			ok = false
			continue
		}
		plan[i] = callArgSource{positionalIndex: i, namedIndex: -1}
		filled[i] = true
	}

	seen := make(map[string]bool)
	lastPos := -1
	lastName := ""
	for idx, na := range n.NamedArguments {
		pos := -1
		for i, name := range paramNames {
			if name == na.Name.Value {
				pos = i
				break
			}
		}
		if pos == -1 {
			a.reportError(na.Token, fmt.Sprintf("type error: function '%s' has no parameter '%s'", fnSymbol.Name, na.Name.Value))
			ok = false
			continue
		}
		if seen[na.Name.Value] {
			a.reportError(na.Token, fmt.Sprintf("type error: duplicate named argument '%s'", na.Name.Value))
			ok = false
			continue
		}
		// `f(width: 10)` — the label names a parameter, so hovering it should report
		// that parameter's type rather than nothing.
		if pos < len(fnSymbol.ParamTypes()) {
			a.nodeSymbols[na.Name] = fnSymbol.ParamTypes()[pos]
		}
		seen[na.Name.Value] = true
		// Naming an argument documents it; it does not license reordering the
		// call. Requiring declared order keeps a call site readable in the
		// same sequence the function was defined in.
		if pos < lastPos {
			a.reportError(na.Token, fmt.Sprintf("type error: named argument '%s' is out of order: it must come before '%s' to match the parameter order of '%s'", na.Name.Value, lastName, fnSymbol.Name))
			ok = false
			continue
		}
		lastPos = pos
		lastName = na.Name.Value
		if filled[pos] {
			a.reportError(na.Token, fmt.Sprintf("type error: parameter '%s' supplied both positionally and by name", na.Name.Value))
			ok = false
			continue
		}
		plan[pos] = callArgSource{positionalIndex: -1, namedIndex: idx}
		filled[pos] = true
	}

	for i, f := range filled {
		if !f {
			if literal.HasDefault(receivers + i) {
				plan[i].parameter = literal.Parameters[receivers+i].Name
				continue
			}
			name := "?"
			if i < len(paramNames) {
				name = paramNames[i]
			}
			a.reportError(n.Token, fmt.Sprintf("arity error: missing argument for parameter '%s'", name))
			ok = false
		}
	}

	if !ok {
		return nil, false
	}
	return plan, true
}

// analyzeIndexExpression ensures the left side is an array or map and the index is valid.
func (a *Analyzer) analyzeIndexExpression(n *ast.IndexExpression) symbol.Symbol {
	leftSym, skips := a.analyzeIndexed(n.Token, n.Left)
	indexSym := a.analyze(n.Index)
	if a.reportNullable(n.Token, "index", indexSym) {
		indexSym = symbol.AnySymbol()
	}
	item := a.itemType(n, leftSym, indexSym)
	if skips {
		return orNil(item)
	}
	return item
}

// analyzeIndexed analyzes what an index is for. That can only be nil because
// of a ?. before it, and then the index isn't used either.
func (a *Analyzer) analyzeIndexed(token lexer.Token, container ast.Expression) (sym symbol.Symbol, skips bool) {
	sym = a.analyze(container)
	nullable, isNullable := sym.(*symbol.NullableSymbol)
	if !isNullable {
		return sym, false
	}
	if a.skipsNil(container) {
		return nullable.Underlying, true
	}
	a.reportNullable(token, "an index", sym)
	return symbol.AnySymbol(), false
}

// skipsNil tells whether something is only nil if a ?. in it finds a nil.
func (a *Analyzer) skipsNil(n ast.Expression) bool {
	switch n := n.(type) {
	case *ast.PropertyExpression:
		_, isNullable := a.nodeSymbols[n.Property].(*symbol.NullableSymbol)
		return n.Safe && !isNullable
	case *ast.IndexExpression:
		return a.skipsNil(n.Left) && !holdsNil(a.nodeSymbols[n.Left])
	}
	return false
}

// holdsNil tells whether an item of an array or a map can be nil.
func holdsNil(container symbol.Symbol) bool {
	if nullable, ok := container.(*symbol.NullableSymbol); ok {
		container = nullable.Underlying
	}
	var item symbol.Symbol
	switch s := container.(type) {
	case *symbol.ArraySymbol:
		item = s.ElementSymbol()
	case *symbol.MapSymbol:
		item = s.Value
	}
	_, ok := item.(*symbol.NullableSymbol)
	return ok
}

// itemType returns the type of what the index finds in an array or a map.
func (a *Analyzer) itemType(n *ast.IndexExpression, leftSym, indexSym symbol.Symbol) symbol.Symbol {
	if leftSym.Type() == environment.ARRAY_OBJ {
		if indexSym.Type() != environment.NUMBER_OBJ && indexSym.Type() != environment.ANY_OBJ {
			a.reportError(n.Token, fmt.Sprintf("type error: array index expected Number, got %s", indexSym.Type()))
		}
		if arrSym, ok := leftSym.(*symbol.ArraySymbol); ok {
			return arrSym.ElementSymbol()
		}
	} else if leftSym.Type() == environment.MAP_OBJ {
		if mapSym, ok := leftSym.(*symbol.MapSymbol); ok {
			if !mapSym.Key.Equals(indexSym) && indexSym.Type() != environment.ANY_OBJ {
				a.reportError(n.Token, fmt.Sprintf("type error: map index must be %s, got %s", mapSym.Key, indexSym))
			}
			return mapSym.Value
		}
	} else if leftSym.Type() != environment.ANY_OBJ {
		a.reportError(n.Token, fmt.Sprintf("type error: index operator not supported for %s", leftSym.Type()))
	}

	return symbol.AnySymbol()
}

// analyzeIndexAssignmentStatement ensures that the indexed target is an array,
// the index is a number, and then evaluates the assigned value.
func (a *Analyzer) analyzeIndexAssignmentStatement(n *ast.IndexAssignmentStatement) symbol.Symbol {
	a.enforcePurity(n.Left, n.Token)
	a.noteChange(n.Left, n.Token, "changed")
	leftSym, _ := a.analyzeIndexed(n.Token, n.Left)
	idxSym := a.analyze(n.Index)
	if a.reportNullable(n.Token, "index", idxSym) {
		idxSym = symbol.AnySymbol()
	}
	valSym := a.analyze(n.Value)

	if leftSym.Type() == environment.ARRAY_OBJ {
		if idxSym.Type() != environment.NUMBER_OBJ && idxSym.Type() != environment.ANY_OBJ {
			a.reportError(n.Token, fmt.Sprintf("type error: array index must be Number, got %s", idxSym.Type()))
		}
		if arrSym, ok := leftSym.(*symbol.ArraySymbol); ok {
			if isEmptyLiteral(n.Value) {
				valSym = a.typeEmptyLiteral(n.Value, arrSym.ElementSymbol())
			}
			if !arrSym.ElementSymbol().Equals(valSym) && valSym.Type() != environment.ANY_OBJ {
				a.reportError(n.Token, fmt.Sprintf("type error: cannot assign %s to array of %s", valSym, arrSym.ElementSymbol()))
			}
		}
	} else if leftSym.Type() == environment.MAP_OBJ {
		if mapSym, ok := leftSym.(*symbol.MapSymbol); ok {
			if !mapSym.Key.Equals(idxSym) && idxSym.Type() != environment.ANY_OBJ {
				a.reportError(n.Token, fmt.Sprintf("type error: map index must be %s, got %s", mapSym.Key, idxSym))
			}
			if isEmptyLiteral(n.Value) {
				valSym = a.typeEmptyLiteral(n.Value, mapSym.Value)
			}
			if !mapSym.Value.Equals(valSym) && valSym.Type() != environment.ANY_OBJ {
				a.reportError(n.Token, fmt.Sprintf("type error: cannot assign %s to map with value type %s", valSym, mapSym.Value))
			}
		}
	} else if leftSym.Type() != environment.ANY_OBJ {
		a.reportError(n.Token, fmt.Sprintf("type error: index assignment not supported for %s", leftSym.Type()))
	}

	return valSym
}

// analyzePropertyExpression ensures that the object is a module or struct,
// checks that the property exists, and handles nullable object safe navigation.
func (a *Analyzer) analyzePropertyExpression(n *ast.PropertyExpression) symbol.Symbol {
	leftSymbol := a.analyze(n.Object)
	a.checkReadable(n)

	if leftSymbol.Type() == environment.ANY_OBJ {
		// Only short-circuit if it's the actual AnySymbol (BasicSymbol with ANY_OBJ), not StructDefSymbol which might return ANY_OBJ.
		if basic, isBasic := leftSymbol.(*symbol.BasicSymbol); isBasic && basic.Type() == environment.ANY_OBJ {
			return symbol.AnySymbol()
		}
	}

	isNullable := false
	if nullableSym, ok := leftSymbol.(*symbol.NullableSymbol); ok {
		isNullable = true
		leftSymbol = nullableSym.Underlying
	}

	if constraintSym, ok := leftSymbol.(*symbol.ConstraintSymbol); ok {
		leftSymbol = constraintSym.BaseType
	}

	if isNullable && !n.Safe {
		a.reportError(n.Token, fmt.Sprintf("semantic error: property access on nullable type requires safe navigation operator '?.' (property: %s). Suggestion: %s", n.Property.Value, checkForNil(n.Object)))
		return symbol.AnySymbol()
	} else if !isNullable && n.Safe && !a.IsCheckedForNil(n.Object) {
		a.reportError(n.Token, fmt.Sprintf("semantic error: unnecessary safe navigation on non-nullable type (property: %s)", n.Property.Value))
		return symbol.AnySymbol()
	}

	// Enum member access (e.g. `CSSProperty.Padding`) resolves against the
	// EnumSymbol itself, not against Type() (which forwards to the enum's
	// backing primitive type and would otherwise fall into the generic
	// "property access not supported for String" error below). The result
	// of accessing a member is the enum type itself, not its backing
	// type — that's what lets `style(view, CSSProperty.Padding, ...)`
	// type-check against a `property: CSSProperty` parameter.
	if enumSym, ok := leftSymbol.(*symbol.EnumSymbol); ok {
		if _, exists := enumSym.Members[n.Property.Value]; !exists {
			a.reportError(n.Token, fmt.Sprintf("semantic error: '%s' is not a member of enum '%s'", n.Property.Value, enumSym.Name))
			return symbol.AnySymbol()
		}
		a.nodeSymbols[n.Property] = enumSym
		return enumSym
	}

	var structDef *symbol.StructDefSymbol
	if inst, ok := leftSymbol.(*symbol.StructInstanceSymbol); ok {
		structDef = inst.Def
	} else if def, ok := leftSymbol.(*symbol.StructDefSymbol); ok {
		structDef = def
	}

	if leftSymbol.Type() != environment.MODULE_OBJ && structDef == nil {
		if !isNullable && a.propertyCallSites[n] {
			if matched, resolved := a.resolveUFCS(n, leftSymbol); resolved {
				return matched
			}
		}
		a.reportError(n.Token, fmt.Sprintf("type error: property access not supported for %s", leftSymbol.Type()))
		return symbol.AnySymbol()
	}

	var propType symbol.Symbol

	if modSymbol, ok := leftSymbol.(*symbol.ModuleSymbol); ok {
		if propertySymbol, ok := modSymbol.GetSymbol(n.Property.Value); ok {
			if modSymbol.IsPrivate(n.Property.Value) {
				a.reportError(n.Token, fmt.Sprintf("semantic error: property '%s' is private and cannot be accessed from outside the module", n.Property.Value))
				return symbol.AnySymbol()
			}
			propType = propertySymbol
			a.nodeSymbols[n.Property] = propertySymbol
			a.noteFunction(n.Property, modSymbol.Functions[n.Property.Value])
			if defToken, ok := modSymbol.Definitions[n.Property.Value]; ok {
				a.nodeDefinitions[n.Property] = defToken
				a.nodeDefinitionFiles[n.Property] = modSymbol.FilePath
			}
		} else {
			a.reportError(n.Token, fmt.Sprintf("semantic error: property '%s' not found on module", n.Property.Value))
			return symbol.AnySymbol()
		}
	} else if structDef != nil {
		fieldSym, exists := structDef.Fields[n.Property.Value]
		var fieldFn *symbol.FunctionSymbol
		if exists {
			fieldFn, _ = fieldSym.Type.(*symbol.FunctionSymbol)
		}

		if !isNullable && a.propertyCallSites[n] {
			if matched, resolved := a.resolveStructReceiverUFCS(n, structDef, leftSymbol, fieldFn); resolved {
				return matched
			}
		}

		if exists {
			propType = fieldSym.Type
			a.nodeSymbols[n.Property] = propType
			// We could also store definition if StructDefSymbol tracked it, but we don't have it yet.
		} else {
			a.reportError(n.Token, fmt.Sprintf("semantic error: property '%s' not found on struct '%s'", n.Property.Value, structDef.Name))
			return symbol.AnySymbol()
		}
	} else {
		return symbol.AnySymbol()
	}

	if isNullable {
		// If the object is nullable, and we safely navigated, the resulting property access is also nullable.
		if _, alreadyNullable := propType.(*symbol.NullableSymbol); !alreadyNullable {
			propType = &symbol.NullableSymbol{Underlying: propType}
		}
	}
	return propType
}

// analyzePropertyAssignmentStatement ensures that the object is a module,
// checks that the property exists, is not private and is not constant,
// and evaluates the assigned value.
func (a *Analyzer) analyzePropertyAssignmentStatement(n *ast.PropertyAssignmentStatement) symbol.Symbol {
	a.enforcePurity(n.Object, n.Token)
	a.noteChange(n.Object, n.Token, "changed")
	leftSym := a.analyze(n.Object)

	isNullable := false
	if nullableSym, ok := leftSym.(*symbol.NullableSymbol); ok {
		isNullable = true
		leftSym = nullableSym.Underlying
	}

	if isNullable && !n.Safe {
		a.reportError(n.Token, fmt.Sprintf("semantic error: property assignment on nullable type requires safe navigation operator '?.' (property: %s). Suggestion: %s", n.Property.Value, checkForNil(n.Object)))
		return symbol.AnySymbol()
	} else if !isNullable && n.Safe && !a.IsCheckedForNil(n.Object) {
		a.reportError(n.Token, fmt.Sprintf("semantic error: unnecessary safe navigation on non-nullable type (property: %s)", n.Property.Value))
		return symbol.AnySymbol()
	}

	var structDef *symbol.StructDefSymbol
	if inst, ok := leftSym.(*symbol.StructInstanceSymbol); ok {
		structDef = inst.Def
	} else if def, ok := leftSym.(*symbol.StructDefSymbol); ok {
		structDef = def
	}

	if leftSym.Type() != environment.MODULE_OBJ && leftSym.Type() != environment.ANY_OBJ && structDef == nil {
		a.reportError(n.Token, fmt.Sprintf("type error: property assignment not supported for %s", leftSym.Type()))
	}

	if modSymbol, ok := leftSym.(*symbol.ModuleSymbol); ok {
		// Module symbol is available (e.g., standard modules)
		if modSymbol.IsPrivate(n.Property.Value) {
			a.reportError(n.Token, fmt.Sprintf("semantic error: property '%s' is private and cannot be assigned from outside the module", n.Property.Value))
		}
		if modSymbol.IsConstant(n.Property.Value) {
			a.reportError(n.Token, fmt.Sprintf("semantic error: cannot assign to constant property '%s'", n.Property.Value))
		}
	} else if structDef != nil {
		fieldSym, exists := structDef.Fields[n.Property.Value]
		if !exists {
			a.reportError(n.Token, fmt.Sprintf("semantic error: property '%s' not found on struct '%s'", n.Property.Value, structDef.Name))
		} else if fieldSym.IsConstant {
			a.reportError(n.Token, fmt.Sprintf("semantic error: cannot assign to constant property '%s' on struct '%s'", n.Property.Value, structDef.Name))
		} else {
			// type check the assignment
			valSym := a.analyze(n.Value)
			if isEmptyLiteral(n.Value) {
				valSym = a.typeEmptyLiteral(n.Value, fieldSym.Type)
			}
			if !fieldSym.Type.Equals(valSym) {
				a.reportError(n.Token, fmt.Sprintf("type error: cannot assign %s to property '%s' of type %s", valSym.String(), n.Property.Value, fieldSym.Type.String()))
			}
			return symbol.AnySymbol()
		}
	}

	a.analyze(n.Value)
	return symbol.AnySymbol()
}

// reportModule reports the errors of a module that can't be imported.
func (a *Analyzer) reportModule(token lexer.Token, specifier, path string, found []ast.DiagnosticError) {
	a.reportError(token, fmt.Sprintf("semantic error: '%s' has errors", specifier))
	for _, err := range found {
		if err.File == "" {
			err.File = path
		}
		a.diagnosticErrors = append(a.diagnosticErrors, err)
	}
}

// reportError formats and appends a semantic error with the token's line and column.
func (a *Analyzer) reportError(token lexer.Token, msg string) {
	a.diagnosticErrors = append(a.diagnosticErrors, ast.DiagnosticError{Token: token, Message: msg})
}

// enforcePurity checks if the given expression is mutating an outer scope variable.
// It recursively traverses down PropertyExpression and IndexExpression to find the root Identifier.
func (a *Analyzer) enforcePurity(node ast.Node, token lexer.Token) {
	switch n := node.(type) {
	case *ast.Identifier:
		entry, exists := a.findVarSymbolInScope(n.Value)
		if exists {
			if entry.FunctionDepth < a.functionDepth {
				a.reportError(token, fmt.Sprintf("semantic error: cannot mutate outer scope variable '%s' inside a function", n.Value))
			}
			if entry.IsParameter {
				a.reportError(token, fmt.Sprintf("semantic error: cannot change the parameter '%s'. Suggestion: return a new value, or change a copy: let copy = %s", n.Value, n.Value))
			} else if entry.IsConstant {
				a.reportError(token, fmt.Sprintf("semantic error: cannot mutate property/index of constant variable '%s'", n.Value))
			}
		}
	case *ast.PropertyExpression:
		a.enforcePurity(n.Object, token)
	case *ast.IndexExpression:
		a.enforcePurity(n.Left, token)
	}
}

// analyzeAsyncExpression type-checks `async <expr>`, wrapping the analyzed
// type of Right in an AsyncSymbol. Only reachable (without a semantic error)
// when n was registered via analyzeTopLevelValue.
func (a *Analyzer) analyzeAsyncExpression(n *ast.AsyncExpression) symbol.Symbol {
	underlying := a.analyze(n.Right)
	return &symbol.AsyncSymbol{Underlying: underlying}
}

// analyzeUnwrapExpression type-checks `unwrap <expr>`, requiring Right to be
// an async value and extracting it to its underlying type. This is the only
// construct that produces a plain value out of an async handle — `await` is
// a pure synchronization barrier and never does (see analyzeAwaitStatement).
// Only reachable (without a semantic error) when n was registered via
// analyzeTopLevelValue.
func (a *Analyzer) analyzeUnwrapExpression(n *ast.UnwrapExpression) symbol.Symbol {
	rightSym := a.analyze(n.Right)
	if asyncSym, ok := rightSym.(*symbol.AsyncSymbol); ok {
		return asyncSym.Underlying
	}
	if rightSym.Type() == environment.ANY_OBJ {
		return symbol.AnySymbol()
	}
	a.reportError(n.Token, fmt.Sprintf("semantic error: 'unwrap' requires an async value, got %s", rightSym.String()))
	return rightSym
}

// analyzeAwaitStatement type-checks `await p1 & p2 & ... & pn`, a
// synchronization barrier requiring every operand to be an async value. It
// produces no result of its own (the barrier is not assignable) — individual
// results are retrieved afterward via separate `unwrap <name>` expressions.
func (a *Analyzer) analyzeAwaitStatement(n *ast.AwaitStatement) symbol.Symbol {
	for _, p := range n.Pipelines {
		sym := a.analyze(p)
		if _, ok := sym.(*symbol.AsyncSymbol); ok {
			continue
		}
		if sym.Type() == environment.ANY_OBJ {
			continue
		}
		a.reportError(n.Token, fmt.Sprintf("semantic error: 'await' operand is not an async value, got %s", sym.String()))
	}
	return symbol.AnySymbol()
}

func (a *Analyzer) analyzeSafePipeExpression(n *ast.SafePipeExpression) symbol.Symbol {
	leftSymbol := a.analyze(n.Left)

	var underlying symbol.Symbol
	if nullable, ok := leftSymbol.(*symbol.NullableSymbol); ok {
		underlying = nullable.Underlying
	} else if leftSymbol.Type() == environment.ANY_OBJ {
		underlying = symbol.AnySymbol()
	} else {
		if !a.IsCheckedForNil(n.Left) {
			a.reportError(n.Token, "semantic error: unnecessary safe pipe on non-nullable type")
		}
		underlying = leftSymbol
	}

	a.unwrappedPipeArgs[n.Left] = underlying
	resultSym := a.analyzeCallExpression(n.Call)
	delete(a.unwrappedPipeArgs, n.Left)
	a.nodeSymbols[n.Call] = resultSym

	if resultSym.Type() == environment.ANY_OBJ || resultSym.Type() == environment.NULL_OBJ {
		return resultSym
	}
	if def, ok := resultSym.(*symbol.StructDefSymbol); ok && def.Name == "Nothing" {
		return resultSym
	}
	if _, isNullable := resultSym.(*symbol.NullableSymbol); isNullable {
		return resultSym
	}
	return &symbol.NullableSymbol{Underlying: resultSym}
}

// analyzeStreamPipeExpression type-checks a streaming pipeline chain
// (|>>/?>>). Unlike |>/?>, where the whole collection flows as the next
// call's first argument, each stream stage operates per-item: the chain is
// flattened first, the source expression's array element type is threaded
// through each stage as the expected first-argument type (reusing the same
// unwrappedPipeArgs override that analyzeSafePipeExpression uses for a
// single pipe), and the overall expression's type is an array of whatever
// element type the final stage produces.
func (a *Analyzer) analyzeStreamPipeExpression(n *ast.StreamPipeExpression) symbol.Symbol {
	if n.Call == nil {
		a.reportError(n.Token, "semantic error: a parallel join group (f & g & h) must be followed by another stage that consumes its results")
		return symbol.NewArraySymbol(symbol.AnySymbol())
	}

	var stages []*ast.StreamPipeExpression
	for cur := n; ; {
		stages = append(stages, cur)
		next, ok := cur.Left.(*ast.StreamPipeExpression)
		if !ok {
			break
		}
		cur = next
	}
	// stages was collected sink-to-source; reverse it into source-to-sink order.
	for i, j := 0, len(stages)-1; i < j; i, j = i+1, j-1 {
		stages[i], stages[j] = stages[j], stages[i]
	}

	sourceExpr := stages[0].Left
	sourceSym := a.analyze(sourceExpr)

	var currentElem symbol.Symbol
	switch sym := sourceSym.(type) {
	case *symbol.ArraySymbol:
		currentElem = sym.ElementSymbol()
	default:
		if sourceSym.Type() == environment.ANY_OBJ {
			currentElem = symbol.AnySymbol()
		} else {
			a.reportError(n.Token, fmt.Sprintf("semantic error: stream pipe source must be an array, got %s", sourceSym.Type()))
			currentElem = symbol.AnySymbol()
		}
	}

	for _, stage := range stages {
		expectedElem := currentElem
		if stage.Safe {
			if nullable, ok := currentElem.(*symbol.NullableSymbol); ok {
				expectedElem = nullable.Underlying
			} else if currentElem.Type() == environment.ANY_OBJ {
				expectedElem = symbol.AnySymbol()
			} else {
				a.reportError(stage.Token, "semantic error: unnecessary safe stream pipe on non-nullable element type")
			}
		}

		a.unwrappedPipeArgs[stage.Left] = expectedElem

		var resultSym symbol.Symbol
		if stage.Join != nil {
			resultSym = a.analyzeJoinStage(stage)
		} else {
			resultSym = a.analyzeCallExpression(stage.Call)
		}

		delete(a.unwrappedPipeArgs, stage.Left)

		a.streamStageTypes[stage] = resultSym
		currentElem = resultSym
	}

	return symbol.NewArraySymbol(currentElem)
}

// analyzeJoinStage type-checks a fixed-size parallel join stage. Each call in
// stage.Join.Calls independently receives the stage's upstream element (via
// the unwrappedPipeArgs override the caller already set on stage.Left,
// shared by every call in the group since they all read the same upstream
// item), and their N result types are threaded into stage.Call's reserved
// leading argument slots (see parseStreamPipeExpressionCommon's fusion
// logic) before delegating to the normal call-analysis path, which validates
// them against stage.Call's function signature exactly like any other
// argument.
func (a *Analyzer) analyzeJoinStage(stage *ast.StreamPipeExpression) symbol.Symbol {
	n := len(stage.Join.Calls)
	placeholders := make([]*ast.Identifier, n)
	for i, joinCall := range stage.Join.Calls {
		// Analyzed via a.analyze (not a.analyzeCallExpression directly) so the
		// result is cached in nodeSymbols, where GetSymbol finds it.
		resultSym := a.analyze(joinCall)
		ph := &ast.Identifier{Value: fmt.Sprintf("_join%d", i)}
		a.unwrappedPipeArgs[ph] = resultSym
		placeholders[i] = ph
		stage.Call.Arguments[i] = ph
	}

	resultSym := a.analyzeCallExpression(stage.Call)

	for i, ph := range placeholders {
		delete(a.unwrappedPipeArgs, ph)
		stage.Call.Arguments[i] = nil
	}

	return resultSym
}

func (a *Analyzer) GlobalEnv() *environment.Environment {
	return a.globalEnv
}
