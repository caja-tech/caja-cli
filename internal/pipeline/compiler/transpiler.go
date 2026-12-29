package compiler

import (
	"bytes"
	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"

	"cmp"
	"fmt"
	"slices"
	"strings"
)

// TranspileOptions controls transpiler behavior that must differ between
// `caja build` (produces a standalone binary) and `caja run` (wants
// interpreter-like ergonomics from the same generated code).
type TranspileOptions struct {
	// PrintResult, when true, prints the value of the program's last
	// top-level statement. Only tests set it, to observe a value without
	// importing log: in every command, only log prints.
	PrintResult bool
}

type transpileContext struct {
	analyzer              *analyzer.Analyzer
	currentFuncName       string
	currentFunctionParams []string
	// currentFunctionReturnType is the enclosing function's declared return
	// type, as the same Go type string used in its signature (see retType at
	// both fnCtx construction sites). Passed as expectedType when
	// transpiling a ReturnStatement's value, so an ambiguous literal whose
	// own inferred type is vague (an empty array/map literal, e.g. `return
	// []` from a function declared to return [Transition]) resolves against
	// the function's actual declared type instead of its own "any" default.
	currentFunctionReturnType string
	// currentFunction is the symbol of the function being transpiled, nil at
	// the top level. A returned value and the arguments of a tail call are
	// checked against its types.
	currentFunction *symbol.FunctionSymbol
	hasTailCall     bool
	usedModules           map[string]bool
	CurrentModulePath     string
	// CurrentSourceFile is the .caja file the statement currently being
	// transpiled came from — the top-level script, or a resolved imported
	// module path. Used to emit `//line` directives (see lineDirective) so a
	// Go panic or compile error reports a .caja file/line instead of a
	// position in the generated (and later deleted) temp Go file.
	CurrentSourceFile string
	packageLevelCode  *bytes.Buffer
	inFunction        bool
	// genericContext is what is known about the generic functions around the
	// code, for generics.go.
	genericContext

	// currentFunctionBody is the *ast.BlockStatement of the OUTERMOST
	// enclosing caja function currently being transpiled — never a nested
	// closure's own body. nil at the top level (script statements outside
	// any function), where the dead-name optimization in maybeShareValue
	// never applies. Nested closures INHERIT this pointer unchanged from
	// their parent ctx (see the two fnCtx construction sites), so the
	// liveness search in maybeShareValue always scans a superset scope — a
	// strict superset can only produce extra conservative false positives (a
	// missed optimization), never a false negative (a correctness bug),
	// which is what makes it safe to catch a closure capturing an outer
	// identifier regardless of where in the function that closure is defined.
	currentFunctionBody *ast.BlockStatement

	// inLoop is true iff the function whose body is CURRENTLY being
	// transpiled (the immediate enclosing function — NOT inherited across a
	// closure boundary, unlike currentFunctionBody) will be wrapped in tail
	// call optimization's `for { ... }` (see functionBodyHasSelfTailCall).
	// When true, maybeShareValue never elides the cajaShare wrap for an
	// Identifier source, since the same rebind statement re-executes against
	// the previous iteration's value on every simulated "call".
	inLoop bool

	// topLevelFileName is the outermost script's own file identity, captured
	// once from Transpile's stable `a` parameter and never reassigned.
	// ctx.analyzer (and any local `a := ctx.analyzer` alias of it) DOES get
	// swapped to each imported module's own analyzer while that module's
	// code is being transpiled, so ctx.analyzer.GlobalEnv().FileName is only
	// correct when transpiling the top-level script itself — comparing a
	// definition's FilePath against THAT (rather than this fixed field)
	// while inside a module's own code always sees "same file" (a module
	// comparing its own FilePath against its own GlobalEnv().FileName), so
	// a struct/identifier a module refers to that is ALSO defined in that
	// same module would wrongly skip the module-prefix its own type
	// definition already got. Every "is this defined outside the top-level
	// script" check must compare against this field instead.
	topLevelFileName string

	// taskReads holds the variables that an async expression reads, by the
	// name of the copy the task uses instead. Functions inside of the
	// expression have a context of their own, so they use the variable.
	taskReads map[*ast.Identifier]string
	// usedTaskReads holds the ones of taskReads that ended up in the code.
	usedTaskReads map[*ast.Identifier]bool
}

// enableValueFormatting marks the shared caja_format_value runtime helper (and
// the stdlib imports it needs) as required. Used by both
// TranspileOptions.PrintResult and the `log.export` CSV writer, so a value never
// needs two independent formatting implementations.
func enableValueFormatting(ctx *transpileContext) {
	ctx.usedModules["format_value"] = true
	ctx.usedModules["reflect"] = true
	ctx.usedModules["sort"] = true
	ctx.usedModules["time"] = true
	ctx.usedModules["fmt"] = true
	ctx.usedModules["strings"] = true
}

// transpileInterpolatedStringLiteral emits a "${...}"-containing string
// literal as a chain of Go "+"-concatenated segments — literal text as a
// quoted Go string, each embedded expression either passed through as-is
// (already String-typed, the common case) or wrapped in caja_format_value
// (any other type), matching Kotlin's automatic toString() semantics via the
// same runtime helper log.info's args formatting already relies on. Mirrors
// string.concat's own choice of plain "+" over fmt.Sprintf/strings.Builder.
func transpileInterpolatedStringLiteral(e *ast.InterpolatedStringLiteral, ctx *transpileContext) (string, error) {
	a := ctx.analyzer
	var parts []string
	for _, seg := range e.Segments {
		if seg.Expr == nil {
			if seg.Text == "" {
				continue
			}
			parts = append(parts, fmt.Sprintf("%q", seg.Text))
			continue
		}

		val, err := transpileExpression(seg.Expr, ctx, "")
		if err != nil {
			return "", err
		}
		if sym, ok := a.GetSymbol(seg.Expr); ok && sym.Type() == environment.STRING_OBJ {
			parts = append(parts, val)
			continue
		}
		enableValueFormatting(ctx)
		parts = append(parts, fmt.Sprintf("caja_format_value(%s)", val))
	}

	if len(parts) == 0 {
		return `""`, nil
	}
	return "(" + strings.Join(parts, " + ") + ")", nil
}

// statementLine returns the .caja source line a top-level ast.Statement
// starts at, or 0 if unknown. There's no Pos()/line accessor on the
// ast.Statement interface itself, so this mirrors transpileStatement's own
// type switch — every concrete statement type embeds a Token field.
func statementLine(stmt ast.Statement) int {
	switch s := stmt.(type) {
	case *ast.LetStatement:
		return s.Token.Line
	case *ast.ConstStatement:
		return s.Token.Line
	case *ast.ImportStatement:
		return s.Token.Line
	case *ast.ReturnStatement:
		return s.Token.Line
	case *ast.AssignStatement:
		return s.Token.Line
	case *ast.BlockStatement:
		return s.Token.Line
	case *ast.TypeConstraintStatement:
		return s.Token.Line
	case *ast.TypeAliasStatement:
		return s.Token.Line
	case *ast.ExpressionStatement:
		return s.Token.Line
	case *ast.IndexAssignmentStatement:
		return s.Token.Line
	case *ast.PropertyAssignmentStatement:
		return s.Token.Line
	case *ast.AwaitStatement:
		return s.Token.Line
	default:
		return 0
	}
}

// lineDirective returns a Go `//line file:line` compiler directive that
// remaps the position Go reports (in panics, compile errors, and stack
// traces) for whatever generated code immediately follows it, back to the
// original .caja source. Must be written at column 0 with nothing else on
// its line — the Go compiler silently ignores an indented `//line` comment,
// so callers must never prepend a tab before this string.
func lineDirective(file string, line int) string {
	if file == "" || line <= 0 {
		return ""
	}
	return fmt.Sprintf("//line %s:%d\n", file, line)
}

// pinRangeToLine re-asserts the same //line directive before every internal
// line break in code, so a multi-line generated block (stream-pipe/async/
// unwrap IIFEs, which bypass transpileStatement's per-statement directives
// entirely) reports as one single .caja source line on panic, regardless of
// which physical Go line inside it actually panics. Never inserts a
// directive after the final line — callers glue real trailing code directly
// onto it with no separating newline in some contexts (e.g. array/call-
// argument position), and a dangling directive there would either get
// silently swallowed into a comment or corrupt that trailing syntax.
func pinRangeToLine(code, file string, line int) string {
	if file == "" || line <= 0 {
		return code
	}
	lines := strings.Split(code, "\n")
	if len(lines) < 2 {
		return code
	}
	directive := lineDirective(file, line)
	var buf strings.Builder
	for i, l := range lines {
		if i > 0 {
			buf.WriteString("\n")
			if !(i == len(lines)-1 && l == "") {
				buf.WriteString(directive)
			}
		}
		buf.WriteString(l)
	}
	return buf.String()
}

// splitGenericTypeArgs splits the comma-separated type arguments inside the
// outermost [...] of a generic type instantiation string (e.g.
// "cajaMap[string, float64]" -> ["string", "float64"]), respecting nested
// brackets so a nested generic type argument (e.g. a matrix's
// "cajaArray[*cajaArray[float64]]") isn't split on its own internal commas.
// Used only as a fallback when an array/map literal's element/key/value type
// can't be resolved directly from its own analyzer symbol.
func splitGenericTypeArgs(s string) []string {
	start := strings.Index(s, "[")
	end := strings.LastIndex(s, "]")
	if start == -1 || end == -1 || end <= start {
		return nil
	}
	inner := s[start+1 : end]
	var args []string
	depth := 0
	last := 0
	for i, r := range inner {
		switch r {
		case '[':
			depth++
		case ']':
			depth--
		case ',':
			if depth == 0 {
				args = append(args, strings.TrimSpace(inner[last:i]))
				last = i + 1
			}
		}
	}
	args = append(args, strings.TrimSpace(inner[last:]))
	return args
}

// ensureUnshared walks an lvalue path (an Identifier, or a chain of
// PropertyExpression/IndexExpression built on top of one — arbitrarily
// nested, e.g. `a.b[0].c` or a matrix's `matrix[i][j]`) and emits, into buf,
// whatever "if X.cajaShared { X = X.cajaClone() }" statements are needed so
// every copy-on-write-tracked container along the path is uniquely owned by
// the time execution reaches the statement that follows. Returns the Go
// lvalue expression string that reaches this exact location — reassignable,
// and safe for the caller to select/index one further step into (the caller
// is responsible for that final step; this function resolves everything up
// to, and including making unshared, the container the final step targets).
//
// This is the single mechanism behind both chained property/index
// assignment and array/map copy-on-write: Go already supports assigning
// through an arbitrarily deep chain natively (`a.B.C.D = val`), so the only
// thing missing at any level beyond the first was this check — and the
// check has the same shape everywhere, since structs, arrays, and maps all
// share the same cajaShared/cajaClone convention (see isSharableSymbol).
func ensureUnshared(expr ast.Expression, ctx *transpileContext, buf *bytes.Buffer) (string, error) {
	a := ctx.analyzer
	switch e := expr.(type) {
	case *ast.PropertyExpression:
		parent, err := ensureUnshared(e.Object, ctx, buf)
		if err != nil {
			return "", err
		}
		if objSym, _ := a.GetSymbol(e.Object); objSym != nil {
			if modSym, ok := objSym.(*symbol.ModuleSymbol); ok && modSym.FilePath != "" {
				// A module-level binding, not a COW-tracked container —
				// resolve exactly like the normal read path does, no chain
				// to cascade through.
				return fmt.Sprintf("%s_%s", sanitizeIdentifier(modSym.FilePath), e.Property.Value), nil
			}
		}
		exportedName := strings.ToUpper(e.Property.Value[:1]) + e.Property.Value[1:]
		fieldExpr := fmt.Sprintf("%s.%s", parent, exportedName)
		if objSym, _ := a.GetSymbol(e.Object); hasNestedNullable(objSym, e.Property.Value, ctx) {
			// A copy of the object has the same pointer here, so the pointer
			// must be replaced as well.
			value := fmt.Sprintf("(*%s)", fieldExpr)
			if isSharableSymbol(withoutNil(fieldType(objSym, e.Property.Value))) {
				ctx.usedModules["cow_shared"] = true
				buf.WriteString(fmt.Sprintf("if %s.cajaShared {\n%s = cajaNest(%s.cajaClone())\n}\n", value, fieldExpr, value))
			}
			return value, nil
		}
		if sym, ok := a.GetSymbol(e); ok && isSharableSymbol(sym) {
			ctx.usedModules["cow_shared"] = true
			buf.WriteString(fmt.Sprintf("if %s.cajaShared {\n%s = %s.cajaClone()\n}\n", fieldExpr, fieldExpr, fieldExpr))
		}
		return fieldExpr, nil
	case *ast.IndexExpression:
		parent, err := ensureUnshared(e.Left, ctx, buf)
		if err != nil {
			return "", err
		}
		index, err := transpileExpression(e.Index, ctx, "")
		if err != nil {
			return "", err
		}
		leftSym, _ := a.GetSymbol(e.Left)
		var elemExpr string
		if _, isArr := symbol.WithoutActive(leftSym).(*symbol.ArraySymbol); isArr {
			elemExpr = fmt.Sprintf("%s.Data[int(%s)]", parent, index)
		} else {
			if indexSym, _ := a.GetSymbol(e.Index); isStructKeySymbol(indexSym) {
				index += ".Key()"
			}
			elemExpr = fmt.Sprintf("%s.Data[%s]", parent, index)
		}
		if sym, ok := a.GetSymbol(e); ok && isSharableSymbol(sym) {
			ctx.usedModules["cow_shared"] = true
			buf.WriteString(fmt.Sprintf("if %s.cajaShared {\n%s = %s.cajaClone()\n}\n", elemExpr, elemExpr, elemExpr))
		}
		return elemExpr, nil
	default:
		// A plain Identifier (the base case — mirrors the single-level
		// struct-COW check this function generalizes), or any other
		// expression shape we don't specifically cascade through: transpile
		// normally, and if it's an Identifier resolving to a COW-tracked
		// container, apply the same check with no chain to walk.
		name, err := transpileExpression(expr, ctx, "")
		if err != nil {
			return "", err
		}
		if _, ok := expr.(*ast.Identifier); ok {
			sym, ok := a.GetSymbol(expr)
			if isActive(sym) {
				name = activeValue // see writeInto
			}
			if ok && isSharableSymbol(sym) {
				ctx.usedModules["cow_shared"] = true
				buf.WriteString(fmt.Sprintf("if %s.cajaShared {\n%s = %s.cajaClone()\n}\n", name, name, name))
			}
		}
		return name, nil
	}
}

// activeValue is the Go variable that holds the contents of an active variable
// while part of them is written.
const activeValue = "_active"

// activeRoot returns the active variable that a path starts at, or nil.
func activeRoot(path ast.Expression, a *analyzer.Analyzer) *ast.Identifier {
	switch e := path.(type) {
	case *ast.PropertyExpression:
		return activeRoot(e.Object, a)
	case *ast.IndexExpression:
		return activeRoot(e.Left, a)
	case *ast.Identifier:
		if sym, _ := a.GetSymbol(e); isActive(sym) {
			return e
		}
	}
	return nil
}

// writeInto returns the statements that store val in one part of container,
// which place spells given the Go expression for the container.
func writeInto(container ast.Expression, safe []ast.Expression, val string, ctx *transpileContext, place func(container string) (string, error)) (string, error) {
	var buf bytes.Buffer
	left, err := ensureUnshared(container, ctx, &buf)
	if err != nil {
		return "", err
	}
	target, err := place(left)
	if err != nil {
		return "", err
	}

	root := activeRoot(container, ctx.analyzer)
	if root == nil {
		buf.WriteString(fmt.Sprintf("%s = %s", target, val))
		return guardSafeWrite(safe, buf.String(), ctx)
	}

	// Set is what updates everything that reacts to the variable. The value
	// comes first because computing it may write to the same variable.
	cell := resolveIdentifierGoName(root, ctx)
	value := val
	var before string
	if val != "nil" {
		value = "_value"
		before = fmt.Sprintf("_value := %s\n", val)
	}
	buf.WriteString(fmt.Sprintf("%s = %s\n%s.Set(%s)", target, value, cell, activeValue))
	code, err := guardSafeWrite(safe, buf.String(), ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("{\n%s%s := %s.Get()\n%s\n}", before, activeValue, cell, code), nil
}

func isActive(sym symbol.Symbol) bool {
	_, ok := sym.(*symbol.ActiveSymbol)
	return ok
}

// guardSafeWrite makes the statement code, which writes to a path, run only if
// everything before a `?.` in that path has a value. objects are the parts of
// the path that must not be nil, outermost first (see safeObjects).
func guardSafeWrite(objects []ast.Expression, code string, ctx *transpileContext) (string, error) {
	if len(objects) == 0 {
		return code, nil
	}
	checks := make([]string, len(objects))
	for i, object := range objects {
		// The checks before this one make the plain path safe to read, and
		// reading it needs no unsharing.
		path, err := ensureUnshared(object, ctx, &bytes.Buffer{})
		if err != nil {
			return "", err
		}
		if pointer, isNested := strings.CutPrefix(path, "(*"); isNested {
			path = fmt.Sprintf("cajaFlatten(%s)", strings.TrimSuffix(pointer, ")"))
		}
		checks[i] = path + " != nil"
	}
	return fmt.Sprintf("if %s {\n%s\n}", strings.Join(checks, " && "), code), nil
}

// safeObjects returns the objects read with `?.` in a path, outermost first:
// a and a?.b for `a?.b?.c`.
func safeObjects(path ast.Expression) []ast.Expression {
	switch e := path.(type) {
	case *ast.PropertyExpression:
		objects := safeObjects(e.Object)
		if e.Safe {
			objects = append(objects, e.Object)
		}
		return objects
	case *ast.IndexExpression:
		return safeObjects(e.Left)
	}
	return nil
}

// isSharableSymbol unwraps a NullableSymbol (mirroring the exact unwrapping
// ctx.mapSymbolToGoType already does, since a nullable struct/array/map type
// is still just a pointer under the hood) and reports whether the resolved
// type beneath is one of the copy-on-write-tracked containers: a struct
// (StructInstanceSymbol for a variable holding a struct value, StructDefSymbol
// for e.g. how a function parameter's struct type resolves — both map to the
// identical "*StructName" Go type), an array, or a map. Arrays and maps
// compile to *cajaArray[T]/*cajaMap[K,V] (see mapSymbolToGoType), which carry
// the same cajaShared/cajaSetShared/cajaClone convention as generated struct
// types, so one predicate covers all three uniformly.
func isSharableSymbol(sym symbol.Symbol) bool {
	if sym == nil {
		return false
	}
	if nullableSym, ok := sym.(*symbol.NullableSymbol); ok {
		return isSharableSymbol(nullableSym.Underlying)
	}
	if isActive(sym) {
		return isSharableSymbol(symbol.WithoutActive(sym))
	}
	switch s := sym.(type) {
	case *symbol.StructInstanceSymbol, *symbol.StructDefSymbol, *symbol.ArraySymbol, *symbol.MapSymbol:
		return true
	case *symbol.ConstraintSymbol:
		return isSharableSymbol(s.BaseType)
	}
	return false
}

// isStructKeySymbol reports whether sym resolves to a struct (either
// StructInstanceSymbol, or StructDefSymbol — the same instance-vs-declared-
// type split isSharableSymbol unwraps, e.g. a variable declared with an
// explicit struct type annotation resolves to StructDefSymbol on later
// references, not StructInstanceSymbol), used as a map key. A struct map key
// must expose a `key() -> String` field (validated at analysis time), so its
// Go map index expression needs a trailing ".Key()" to call that closure and
// get the actual string key, instead of using the struct pointer itself.
func isStructKeySymbol(sym symbol.Symbol) bool {
	switch sym.(type) {
	case *symbol.StructInstanceSymbol, *symbol.StructDefSymbol:
		return true
	}
	return false
}

// functionBodyHasSelfTailCall reports whether body contains, anywhere within
// the recursion topology transpileStatement itself uses when sharing a
// single ctx across nested transpilation (a plain BlockStatement, or an
// IfExpression's Consequence/Alternative — every other construct containing
// a block is a FunctionLiteral, which always forks a fresh transpileContext
// rather than reusing this one), a `return funcName(...)` that
// transpileStatement's ReturnStatement case rewrites into `continue` inside
// a `for{}` wrapper around the whole function body. Must run as a pre-pass
// before transpileStatement(body, fnCtx) — ctx.hasTailCall is only known
// partway through that same forward pass, too late for an earlier
// maybeShareValue call in the body to see it.
func functionBodyHasSelfTailCall(body *ast.BlockStatement, funcName string) bool {
	if body == nil || funcName == "" {
		return false
	}
	for _, stmt := range body.Statements {
		switch s := stmt.(type) {
		case *ast.ReturnStatement:
			if call, ok := s.ReturnValue.(*ast.CallExpression); ok {
				if ident, ok := call.Function.(*ast.Identifier); ok && ident.Value == funcName {
					return true
				}
			}
		case *ast.ExpressionStatement:
			if ifExpr, ok := s.Expression.(*ast.IfExpression); ok {
				if functionBodyHasSelfTailCall(ifExpr.Consequence, funcName) {
					return true
				}
				if ifExpr.Alternative != nil && functionBodyHasSelfTailCall(ifExpr.Alternative, funcName) {
					return true
				}
			}
		}
	}
	return false
}

// selfReferenceSurvives reports whether the already-transpiled Go text for a
// let/const-bound function literal still contains a call to its own name —
// i.e. whether a self-reference survived past whatever the tail-call
// rewrite (functionBodyHasSelfTailCall / the ReturnStatement "continue"
// rewrite) already erased. Checking the transpiled text rather than the raw
// AST means a function with two self-calls, one in tail position (erased)
// and one not, is still correctly flagged — walking the AST for "any
// self-reference at all" would have missed that the tail one no longer
// exists in the actual generated code, and incorrectly skipped the fix for
// the surviving one. A false positive here (e.g. another identifier that
// happens to end in this name, like "myFactorial(" containing "factorial(")
// only costs an unneeded declare/assign split, never an incorrect one.
func selfReferenceSurvives(val, goName string) bool {
	return strings.Contains(val, goName+"(")
}

// afterPos reports whether (line, col) is strictly after (afterLine, afterCol)
// in source-position order.
func afterPos(line, col, afterLine, afterCol int) bool {
	if line != afterLine {
		return line > afterLine
	}
	return col > afterCol
}

// identifierReadAfter reports whether name may still be read anywhere within
// node's subtree after source position (afterLine, afterCol) — a "read"
// meaning any place *ast.Identifier{Value: name} appears in an expression
// position that gets evaluated (write targets like an AssignStatement's own
// Name, or a PropertyExpression's field name, are excluded). Any occurrence
// found inside a nested *ast.FunctionLiteral body counts as "read after"
// unconditionally, regardless of its own position relative to
// (afterLine, afterCol) — a closure can be invoked at an arbitrary future
// time, even one defined textually before the point being checked, so
// position comparison inside one is meaningless. An unrecognized node type
// falls through to the default case, which conservatively returns true
// (assume it could contain a read) rather than silently under-approximating.
func identifierReadAfter(node ast.Node, name string, afterLine, afterCol int) bool {
	return identifierReadAfterWalk(node, name, afterLine, afterCol, false)
}

// selfReferencingFunctionDecl handles a `let`/`const` binding whose value is
// a function literal that references its own bound name anywhere in its
// body — self-recursion that isn't a pure tail self-call (return
// name(args), which the *ast.ReturnStatement case above rewrites into a
// loop with no actual reference left behind), or the function simply
// passing/storing its own name as a value. Go can't resolve `name` inside a
// closure literal that's part of the SAME `var name T = <closure>` /
// `name := <closure>` statement — a variable's scope begins only after its
// own declaration, even though the closure body isn't evaluated until
// called much later. The fix is the standard Go idiom for a
// self-referencing closure: declare the variable first with no initializer,
// then assign the closure to it as a separate statement, so by the time the
// closure literal is compiled `name` already denotes a real (zero-valued,
// but declared) variable it can close over by reference.
//
// Reports ok=false (leaving the caller's normal single-statement codegen in
// place) whenever the value isn't a function literal, or is one that never
// references its own name — the overwhelmingly common case, where the
// simpler single-statement form is fine (and, for a pure tail-recursive
// function, is what the TCO loop-rewrite above already expects, since it
// never introduces a real self-reference to begin with).
func selfReferencingFunctionDecl(goName, cajaName string, value ast.Expression, varType, val string) (string, bool) {
	fnLit, ok := value.(*ast.FunctionLiteral)
	if !ok || !identifierReadAfter(fnLit.Body, cajaName, 0, 0) {
		return "", false
	}
	// mapSymbolToGoType always resolves a *symbol.FunctionSymbol to a
	// concrete "func(...)..." string (built directly from its param/return
	// types, never falling through to the generic any-producing switch), so
	// varType is never empty/"any" here in practice — this is just the one
	// declaration this whole function exists to produce.
	return fmt.Sprintf("var %s %s\n%s = %s", goName, varType, goName, val), true
}

func identifierReadAfterWalk(node ast.Node, name string, afterLine, afterCol int, insideClosure bool) bool {
	rec := func(n ast.Node) bool {
		return identifierReadAfterWalk(n, name, afterLine, afterCol, insideClosure)
	}
	switch n := node.(type) {
	case nil:
		return false
	case *ast.Identifier:
		if n.Value != name {
			return false
		}
		if insideClosure {
			return true
		}
		return afterPos(n.Token.Line, n.Token.Column, afterLine, afterCol)
	case *ast.BlockStatement:
		for _, s := range n.Statements {
			if rec(s) {
				return true
			}
		}
		return false
	case *ast.LetStatement:
		return rec(n.Value)
	case *ast.ConstStatement:
		return rec(n.Value)
	case *ast.ImportStatement:
		return false
	case *ast.ReturnStatement:
		return rec(n.ReturnValue)
	case *ast.AssignStatement:
		return rec(n.Value)
	case *ast.TypeConstraintStatement:
		return rec(n.Predicate)
	case *ast.TypeAliasStatement:
		return false
	case *ast.ExpressionStatement:
		return rec(n.Expression)
	case *ast.IndexAssignmentStatement:
		return rec(n.Left) || rec(n.Index) || rec(n.Value)
	case *ast.PropertyAssignmentStatement:
		return rec(n.Object) || rec(n.Value)
	case *ast.AwaitStatement:
		for _, p := range n.Pipelines {
			if rec(p) {
				return true
			}
		}
		return false
	case *ast.NilLiteral, *ast.NumberLiteral, *ast.StringLiteral, *ast.BooleanLiteral, *ast.DateLiteral:
		return false
	case *ast.ArrayLiteral:
		for _, el := range n.Elements {
			if rec(el) {
				return true
			}
		}
		return false
	case *ast.FunctionLiteral:
		return identifierReadAfterWalk(n.Body, name, afterLine, afterCol, true)
	case *ast.StructLiteral:
		for _, v := range n.Fields {
			if rec(v) {
				return true
			}
		}
		return false
	case *ast.GenericIdentifier:
		return rec(n.Identifier)
	case *ast.PrefixExpression:
		return rec(n.Right)
	case *ast.InfixExpression:
		return rec(n.Left) || rec(n.Right)
	case *ast.IfExpression:
		if rec(n.Condition) || rec(n.Consequence) {
			return true
		}
		return n.Alternative != nil && rec(n.Alternative)
	case *ast.CallExpression:
		if rec(n.Function) {
			return true
		}
		for _, a := range n.Arguments {
			if rec(a) {
				return true
			}
		}
		return false
	case *ast.IndexExpression:
		return rec(n.Left) || rec(n.Index)
	case *ast.PropertyExpression:
		return rec(n.Object)
	case *ast.MapLiteral:
		for k, v := range n.Pairs {
			if rec(k) || rec(v) {
				return true
			}
		}
		return false
	case *ast.SafePipeExpression:
		return rec(n.Left) || (n.Call != nil && rec(n.Call))
	case *ast.StreamPipeExpression:
		if rec(n.Left) {
			return true
		}
		if n.Join != nil && rec(n.Join) {
			return true
		}
		return n.Call != nil && rec(n.Call)
	case *ast.JoinGroupExpression:
		for _, c := range n.Calls {
			if rec(c) {
				return true
			}
		}
		return false
	case *ast.AsyncExpression:
		return rec(n.Right)
	case *ast.UnwrapExpression:
		return rec(n.Right)
	default:
		return true // fail safe: unrecognized node type, assume it could read name
	}
}

// maybeShareValue is the single copy-on-write "aliasing" check, called
// wherever a value currently gets aliased into a new binding (let/const,
// assignment, return, a call argument, a struct-literal field). If
// sourceExpr resolves to a struct value and isn't a freshly-constructed,
// definitely-unaliased temporary (isOwned — a call result, a struct
// literal, or an explicit `move`), the generated code marks it shared via
// cajaShare before handing it off. Checking the source expression's own
// resolved type (rather than a callee's declared parameter type) keeps this
// uniform across all call sites without needing to resolve callee
// signatures.
//
// When sourceExpr is a plain identifier whose name is never read again
// within the enclosing function (see identifierReadAfter), this rebind is
// just a move of the last live reference to the object, not a new alias —
// nothing needs marking, and whatever cajaShared state the object already
// carries (set correctly by an earlier, real aliasing event, if any) is left
// untouched. This is skipped entirely inside a self-tail-recursive function
// body (ctx.inLoop), since the same rebind statement re-executes against the
// previous "iteration"'s value there and a skipped share would let one
// iteration's in-place mutation corrupt what the next iteration reads.
func maybeShareValue(sourceExpr ast.Expression, code string, ctx *transpileContext) string {
	sym, _ := ctx.analyzer.GetSymbol(sourceExpr)
	_, isGeneric := withoutNil(sym).(*symbol.GenericSymbol)
	if !isGeneric && !isSharableSymbol(sym) || isOwned(sourceExpr) {
		return code
	}

	if ident, ok := sourceExpr.(*ast.Identifier); ok &&
		!ctx.inLoop &&
		ctx.currentFunctionBody != nil &&
		ident.Token.Line > 0 { // exclude synthetic zero-position identifiers spliced
		// in during stream-pipe/join codegen — a zero line/col isn't a real
		// source position and must not feed the liveness comparison.
		if !identifierReadAfter(ctx.currentFunctionBody, ident.Value, ident.Token.Line, ident.Token.Column) {
			return code
		}
	}

	ctx.usedModules["cow_shared"] = true
	if isGeneric && isNullableGeneric(sym) {
		return fmt.Sprintf("cajaShareNullable(%s)", code)
	}
	if isGeneric {
		// Whether it can be shared is only known for the type it stands for.
		return fmt.Sprintf("cajaShareGeneric(%s)", code)
	}
	return fmt.Sprintf("cajaShare(%s)", code)
}

// isNothingReturnType reports whether sym is the built-in "Nothing" type
// analyzer.go injects as a global (analyzeProgram: `analyzer.types[0]["Nothing"]
// = symbol.NewStructDefSymbol("Nothing", ...)`) so a function can declare
// "-> Nothing" to mean "returns no value" — the analyzer already treats it
// exactly like a void return for guaranteed-return checking (see its own
// isNothing checks in analyzeFunctionLiteral). Nothing has no corresponding
// Go type emitted anywhere in the generated program (it's a synthetic
// analyzer-only placeholder, not a real `type ... struct{}` from user source),
// so codegen must treat it as void too: NULL_OBJ (the sentinel builtin
// functions like log.info use for the same purpose) and Nothing both mean
// "no Go return type, no returned value" here.
func isNothingReturnType(sym symbol.Symbol) bool {
	if sym == nil || sym.Type() == environment.NULL_OBJ {
		return true
	}
	structDef, ok := sym.(*symbol.StructDefSymbol)
	return ok && structDef.Name == "Nothing"
}

// isNothingCall tells whether n is a call that gives no value, which Go only
// accepts as a statement.
func isNothingCall(n ast.Expression, ctx *transpileContext) bool {
	switch n.(type) {
	case *ast.CallExpression, *ast.SafePipeExpression:
	default:
		return false
	}
	sym, ok := ctx.analyzer.GetSymbol(n)
	return ok && isNothingReturnType(sym)
}

// ctx.mapSymbolToGoType converts a semantic symbol to a static Go type string.
func (ctx *transpileContext) mapSymbolToGoType(sym symbol.Symbol) string {
	if sym == nil {
		return "any"
	}
	if structDef, ok := sym.(*symbol.StructDefSymbol); ok && structDef.Name == "Nothing" {
		// As a part of another type, such as the array a stream gives. A
		// function that returns it has no result in Go.
		return "any"
	}

	if constraint, ok := sym.(*symbol.ConstraintSymbol); ok {
		return "*" + goName(constraint.Name)
	}

	// Interface checks must happen BEFORE sym.Type() because some symbols
	// (like NullableSymbol) forward their Type() to their underlying symbol!
	if nullableSym, ok := sym.(*symbol.NullableSymbol); ok {
		underlyingType := ctx.mapSymbolToGoType(nullableSym.Underlying)
		if strings.HasPrefix(underlyingType, "*") || strings.HasPrefix(underlyingType, "map[") ||
			strings.HasPrefix(underlyingType, "[]") || strings.HasPrefix(underlyingType, "func(") ||
			underlyingType == "any" {
			return underlyingType
		}
		return "*" + underlyingType
	}
	if _, ok := sym.(*symbol.AsyncSymbol); ok {
		// AsyncSymbol.Type() forwards to its underlying symbol (like
		// NullableSymbol above), so this check must also happen before the
		// generic sym.Type() switch below. asyncTask stores its value as
		// `any` internally (see transpileAsyncExpression), so every async
		// value shares this one non-generic Go type regardless of its
		// underlying element type.
		return "*asyncTask"
	}
	if activeSym, ok := sym.(*symbol.ActiveSymbol); ok {
		// ActiveSymbol.Type() also forwards to its underlying symbol (see
		// its own doc comment for why that's safe here), so this check must
		// also happen before the generic sym.Type() switch below. Unlike
		// asyncTask, cajaActive is itself generic over the underlying Go
		// type, so every active value's Go type still varies by element.
		ctx.usedModules["active_cell"] = true
		return "*cajaActive[" + ctx.mapSymbolToGoType(activeSym.Underlying) + "]"
	}
	if arrSym, ok := sym.(*symbol.ArraySymbol); ok {
		elType := ctx.mapSymbolToGoType(arrSym.ElementSymbol())
		if elType == "" {
			elType = "any"
		}
		ctx.usedModules["cow_array"] = true
		return "*cajaArray[" + elType + "]"
	}
	if mapSym, ok := sym.(*symbol.MapSymbol); ok {
		kType := ctx.mapSymbolToGoType(mapSym.Key)
		vType := ctx.mapSymbolToGoType(mapSym.Value)
		if kType == "" {
			kType = "any"
		} else if strings.HasPrefix(kType, "*") {
			kType = "string"
		}
		if vType == "" {
			vType = "any"
		}
		ctx.usedModules["cow_map"] = true
		return "*cajaMap[" + kType + ", " + vType + "]"
	}
	if fnSym, ok := sym.(*symbol.FunctionSymbol); ok {
		var paramTypes []string
		for _, p := range fnSym.ParamTypes() {
			pt := ctx.mapSymbolToGoType(p)
			if pt == "" {
				pt = "any"
			}
			paramTypes = append(paramTypes, pt)
		}

		retType := ""
		if !isNothingReturnType(fnSym.ReturnType()) {
			retType = ctx.mapSymbolToGoType(fnSym.ReturnType())
		}

		goFunc := fmt.Sprintf("func(%s)", strings.Join(paramTypes, ", "))
		if retType != "" {
			goFunc += " " + retType
		}
		return goFunc
	}
	if structDef, ok := sym.(*symbol.StructDefSymbol); ok {
		// The http builtin module's Client type (getHTTPStandardModule,
		// analyzer/symbol/symbol.go) is only otherwise flagged as used at an
		// actual http.newClient(...) call site (compiler/builtins.go) — which
		// misses a function that merely takes/returns a Client without ever
		// constructing one itself (e.g. a library's exported "withClient"
		// helper). Since every reference to the type — a function's param or
		// return type, a variable's declared type, anywhere — routes through
		// this same mapSymbolToGoType call, catching it here (mirroring how
		// ArraySymbol/MapSymbol/ActiveSymbol below set their own usedModules
		// flags as a side effect of being mapped) covers every such
		// reference, not just call sites. FilePath=="" matches how
		// getHTTPStandardModule registers every http struct type (no
		// user-module origin) — the one false-positive this can't rule out
		// is a user's own top-level `type Client struct {...}` of the exact
		// same name, which would already collide on the emitted Go type name
		// "Client" regardless of this check.
		if structDef.Name == "Client" && structDef.FilePath == "" {
			ctx.usedModules["http_client"] = true
			// Client's Go glue (below, gated on http_client) itself embeds
			// *Response fields and lives inside the shared "http" glue block
			// (Response/Request/etc.), so a program that references the
			// Client type without ever calling any http.* function (e.g. a
			// named import, `import { Client } from "http"`, used only as a
			// parameter/return type) must still pull that surrounding block
			// in -- transpileBuiltinCall (builtins.go) is the only other
			// place "http" gets set, and it never runs when there's no call.
			ctx.usedModules["http"] = true
			// The http glue block (Client, and the Request/Response types it
			// sits alongside) reaches for both *cajaMap[K, V] (headers/query)
			// and *cajaArray[T] (queryAll/headersAll) fields. Every
			// call-driven path into http already touches a map or array and
			// so pulls these in as a side effect, but a bare type reference
			// with zero calls doesn't, so they must be requested explicitly
			// here too.
			ctx.usedModules["cow_map"] = true
			ctx.usedModules["cow_array"] = true
		}
		baseName := structDef.Name
		if structDef.FilePath != "" && ctx != nil && structDef.FilePath != ctx.topLevelFileName {
			baseName = sanitizeIdentifier(structDef.FilePath) + "_" + baseName
		}
		if len(structDef.InstantiatedTypes) > 0 {
			var typeArgs []string
			for _, t := range structDef.InstantiatedTypes {
				typeArgs = append(typeArgs, ctx.mapSymbolToGoType(t))
			}
			return fmt.Sprintf("*%s[%s]", baseName, strings.Join(typeArgs, ", "))
		}
		return "*" + baseName
	}
	if unionSym, ok := sym.(*symbol.UnionSymbol); ok {
		baseName := unionSym.Name
		if unionSym.FilePath != "" && ctx != nil && unionSym.FilePath != ctx.topLevelFileName {
			baseName = sanitizeIdentifier(unionSym.FilePath) + "_" + baseName
		}
		return baseName
	}
	if structInst, ok := sym.(*symbol.StructInstanceSymbol); ok {
		baseName := structInst.Def.Name
		if structInst.Def.FilePath != "" && ctx != nil && structInst.Def.FilePath != ctx.topLevelFileName {
			baseName = sanitizeIdentifier(structInst.Def.FilePath) + "_" + baseName
		}
		if len(structInst.Def.InstantiatedTypes) > 0 {
			var typeArgs []string
			for _, t := range structInst.Def.InstantiatedTypes {
				typeArgs = append(typeArgs, ctx.mapSymbolToGoType(t))
			}
			return fmt.Sprintf("*%s[%s]", baseName, strings.Join(typeArgs, ", "))
		}
		return "*" + baseName
	}

	switch sym.Type() {
	case environment.ANY_OBJ:
		if genSym, ok := sym.(*symbol.GenericSymbol); ok {
			return goName(genSym.Name)
		}
		return "any"
	case environment.NUMBER_OBJ:
		return "float64"
	case environment.STRING_OBJ:
		return "string"
	case environment.BOOLEAN_OBJ:
		return "bool"
	case environment.DATE_OBJ:
		return "time.Time"
	case environment.INSTANT_OBJ:
		return "time.Time"
	case environment.DURATION_OBJ:
		return "time.Duration"
	case environment.SCRIPT_OBJ:
		// A Script is opaque to Caja but erases to a plain string here: it
		// only ever holds JavaScript source the analyzer already parsed.
		// It registers no usedModules entry: a Script is just text.
		return "string"
	default:
		return ""
	}
}

// Transpile walks the AST and returns the equivalent Go source code.
func Transpile(program *ast.Program, a *analyzer.Analyzer, opts TranspileOptions) (string, error) {
	streamPipeCounter = 0

	var bodyBuf bytes.Buffer
	var declarations topLevelDeclarations
	var pkgLevelBuf bytes.Buffer

	topSourceFile := ""
	if a.GlobalEnv() != nil {
		topSourceFile = a.GlobalEnv().FileName
	}

	ctx := &transpileContext{
		analyzer:          a,
		usedModules:       make(map[string]bool),
		packageLevelCode:  &pkgLevelBuf,
		CurrentSourceFile: topSourceFile,
		topLevelFileName:  topSourceFile,
		genericContext:    newGenericContext(),
	}

	// Prepend imported custom modules in topological order
	if a.GlobalEnv() != nil {
		orderedModules := getOrderedModules(program, a)
		for _, modPath := range orderedModules {
			modAST := a.GlobalEnv().ModuleASTs[modPath]
			modAnalyzer := a.GlobalEnv().ModuleAnalyzers[modPath].(*analyzer.Analyzer)
			ctx.analyzer = modAnalyzer
			ctx.CurrentModulePath = modPath
			ctx.CurrentSourceFile = a.GlobalEnv().ModuleFilePaths[modPath]
			bodyBuf.WriteString(fmt.Sprintf("\t// --- Module: %s ---\n", modPath))
			for _, stmt := range modAST.Statements {
				code, err := transpileStatement(stmt, ctx)
				if err != nil {
					return "", err
				}
				if code == "" {
					continue
				}

				_, isTypeAlias := stmt.(*ast.TypeAliasStatement)
				_, isUnion := stmt.(*ast.UnionStatement)
				if isTypeAlias || isUnion {
					ctx.packageLevelCode.WriteString(code + "\n")
					continue
				}

				bodyBuf.WriteString(lineDirective(ctx.CurrentSourceFile, statementLine(stmt)))
				bodyBuf.WriteString("\t")
				bodyBuf.WriteString(declarations.add(stmt, code, ctx))
				bodyBuf.WriteString("\n")

				if letStmt, ok := stmt.(*ast.LetStatement); ok {
					bodyBuf.WriteString(fmt.Sprintf("\t_ = %s\n", sanitizeIdentifier(ctx.CurrentModulePath)+"_"+letStmt.Name.Value))
				} else if constStmt, ok := stmt.(*ast.ConstStatement); ok {
					bodyBuf.WriteString(fmt.Sprintf("\t_ = %s\n", sanitizeIdentifier(ctx.CurrentModulePath)+"_"+constStmt.Name.Value))
				}
			}
			bodyBuf.WriteString("\n")
		}
	}
	ctx.CurrentModulePath = ""
	ctx.CurrentSourceFile = topSourceFile
	ctx.analyzer = a

	for i, stmt := range program.Statements {
		code, err := transpileStatement(stmt, ctx)
		if err != nil {
			return "", err
		}
		if code == "" {
			continue
		}

		_, isTypeAlias := stmt.(*ast.TypeAliasStatement)
		_, isUnion := stmt.(*ast.UnionStatement)
		if isTypeAlias || isUnion {
			ctx.packageLevelCode.WriteString(code + "\n")
			continue
		}

		if opts.PrintResult && i == len(program.Statements)-1 {
			if exprStmt, ok := stmt.(*ast.ExpressionStatement); ok {
				// An if is a statement in Go, so it has no value to print.
				_, isIf := exprStmt.Expression.(*ast.IfExpression)
				if sym, ok := a.GetSymbol(exprStmt.Expression); ok && !isIf && !isNothingReturnType(sym) {
					code, err := transpileExpression(exprStmt.Expression, ctx, "")
					if err != nil {
						return "", err
					}
					ctx.usedModules["print_result"] = true
					enableValueFormatting(ctx)
					bodyBuf.WriteString(lineDirective(ctx.CurrentSourceFile, statementLine(stmt)))
					bodyBuf.WriteString(fmt.Sprintf("\t_cajaResult := %s\n\tcaja_print_result(_cajaResult)\n", code))
					continue
				}
			}
			// A top-level `return <expr>` as the script's final statement is
			// the interpreter-era convention for "this is the script's
			// result" (transpileStatement's *ast.ReturnStatement case
			// otherwise discards the value via `_ = val` at top level, since
			// a bare Go `return` can't carry one out of func main). Print it
			// the same way a trailing bare expression is printed, instead of
			// re-emitting the original discarding form.
			if retStmt, ok := stmt.(*ast.ReturnStatement); ok && retStmt.ReturnValue != nil {
				if sym, ok := a.GetSymbol(retStmt.ReturnValue); ok && !isNothingReturnType(sym) {
					val, err := transpileExpression(retStmt.ReturnValue, ctx, "")
					if err != nil {
						return "", err
					}
					val = maybeShareValue(retStmt.ReturnValue, val, ctx)
					ctx.usedModules["print_result"] = true
					enableValueFormatting(ctx)
					bodyBuf.WriteString(lineDirective(ctx.CurrentSourceFile, statementLine(stmt)))
					bodyBuf.WriteString(fmt.Sprintf("\t_cajaResult := %s\n\tcaja_print_result(_cajaResult)\n", val))
					continue
				}
			}
		}

		bodyBuf.WriteString(lineDirective(ctx.CurrentSourceFile, statementLine(stmt)))
		bodyBuf.WriteString("\t")
		bodyBuf.WriteString(declarations.add(stmt, code, ctx))
		bodyBuf.WriteString("\n")

		// Add dummy usage for variables to prevent "declared but not used" errors
		if letStmt, ok := stmt.(*ast.LetStatement); ok {
			bodyBuf.WriteString(fmt.Sprintf("\t_ = %s\n", goName(letStmt.Name.Value)))
		} else if constStmt, ok := stmt.(*ast.ConstStatement); ok {
			bodyBuf.WriteString(fmt.Sprintf("\t_ = %s\n", goName(constStmt.Name.Value)))
		}
	}

	bodyCode := declarations.place(bodyBuf.String(), &pkgLevelBuf)

	var finalBuf bytes.Buffer
	finalBuf.WriteString("package main\n\n")

	// fmt, os, runtime, and strings are always needed: every generated
	// main() opens with a recover handler (see below) that uses all four —
	// runtime.Callers/CallersFrames plus strings.HasSuffix to locate the
	// .caja source line a panic originated at — regardless of whether the
	// caja source itself needs them.
	finalBuf.WriteString("import \"fmt\"\n")
	finalBuf.WriteString("import \"os\"\n")
	finalBuf.WriteString("import \"runtime\"\n")
	finalBuf.WriteString("import \"strings\"\n")
	if ctx.usedModules["reflect"] || ctx.usedModules["json"] {
		// caja_to_jsonable needs it.
		finalBuf.WriteString("import \"reflect\"\n")
	}
	if ctx.usedModules["sort"] {
		finalBuf.WriteString("import \"sort\"\n")
	}
	if ctx.usedModules["csv"] {
		finalBuf.WriteString("import \"encoding/csv\"\n")
	}
	if ctx.usedModules["math"] || ctx.usedModules["math_rand"] {
		finalBuf.WriteString("import \"math\"\n")
	}
	if ctx.usedModules["math_rand"] {
		finalBuf.WriteString("import \"math/rand\"\n")
	}
	if ctx.usedModules["utf8"] {
		finalBuf.WriteString("import \"unicode/utf8\"\n")
	}
	if ctx.usedModules["json"] {
		finalBuf.WriteString("import \"encoding/json\"\n")
	}
	if ctx.usedModules["strconv"] {
		finalBuf.WriteString("import \"strconv\"\n")
	}
	if ctx.usedModules["http"] {
		finalBuf.WriteString("import \"net/http\"\n")
		finalBuf.WriteString("import \"net\"\n")
		finalBuf.WriteString("import \"io\"\n")
		finalBuf.WriteString("import \"context\"\n")
		finalBuf.WriteString("import \"os/signal\"\n")
		finalBuf.WriteString("import \"syscall\"\n")
	}
	if ctx.usedModules["http_distributed_rate_limiter"] {
		finalBuf.WriteString("import \"bufio\"\n")
	}
	if strings.Contains(bodyCode, "sync.") || ctx.usedModules["sync"] {
		finalBuf.WriteString("import \"sync\"\n")
	}
	if ctx.usedModules["unsafe"] {
		finalBuf.WriteString("import \"unsafe\"\n")
	}
	if ctx.usedModules["doc_write"] {
		finalBuf.WriteString("import \"path/filepath\"\n")
	}

	importsTime := strings.Contains(bodyCode, "time.") || ctx.usedModules["time"] || ctx.usedModules["http"] || ctx.usedModules["json"]
	if importsTime {
		finalBuf.WriteString("import \"time\"\n")
	}

	finalBuf.WriteString("\nfunc main() {\n")
	// Turn an unhandled runtime panic into a clean, .caja-source-located
	// message instead of a raw Go stack trace pointing at line numbers
	// inside a deleted temp dir. caja_panic_location (builtins.go) walks the
	// preserved panic stack for the first frame whose file the `//line`
	// directives (emitted per-statement above) mapped to a .caja file.
	finalBuf.WriteString("\tdefer func() {\n\t\tif r := recover(); r != nil {\n\t\t\tif loc := caja_panic_location(); loc != \"\" {\n\t\t\t\tfmt.Fprintf(os.Stderr, \"error: %v\\n    at %s\\n\", r, loc)\n\t\t\t} else {\n\t\t\t\tfmt.Fprintln(os.Stderr, \"error:\", r)\n\t\t\t}\n\t\t\tos.Exit(1)\n\t\t}\n\t}()\n")
	if ctx.usedModules["log_export"] {
		finalBuf.WriteString("\tdefer caja_flush_export()\n")
	}
	finalBuf.WriteString(bodyCode)
	if ctx.usedModules["async_panic_guard"] {
		// Best-effort safety net for a fire-and-forget async/pipe task that
		// panicked but was never unwrap/await-ed: not watertight (a task
		// that's truly never synchronized with could still be abandoned
		// mid-execution when main returns, same as any non-panicking
		// goroutine would be), but catches the common case where it finishes
		// before the rest of the script does.
		finalBuf.WriteString("\tcaja_check_async_panic()\n")
	}
	finalBuf.WriteString("}\n")

	// A `//line` directive stays in effect until the next one or EOF — reset
	// it here so it doesn't leak into the injected runtime helpers below
	// (which aren't .caja source) and get misreported as one by
	// caja_panic_location's suffix check.
	finalBuf.WriteString(lineDirective("caja-runtime", 1))

	injectBuiltinDependencies(ctx, &finalBuf)

	// asyncTask is the runtime representation of an async/await value. Value is
	// stored as any (rather than a distinct monomorphized struct per element
	// type) and type-asserted back at each await site, since the analyzer
	// already guarantees the assertion is safe. Completion is signaled by
	// closing done, not by sending on it, so a task can be awaited more than
	// once (e.g. once inside a WaitGroup-style join barrier, then again
	// individually) — receiving from a closed channel never blocks and can be
	// done any number of times.
	if ctx.usedModules["async_task"] {
		finalBuf.WriteString(`
type asyncTask struct {
	done chan struct{}
	val  any
}
`)
	}

	if importsTime {
		finalBuf.WriteString(`
// cajaDateZone is the zone of every Date and of no Instant, which is how they
// are told apart: both are a time.Time.
var cajaDateZone = time.FixedZone("UTC", 0)
`)
	}
	if ctx.usedModules["parse_date"] {
		finalBuf.WriteString(`
func parseDate(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02", s, cajaDateZone)
	if err != nil {
		panic(fmt.Sprintf("invalid date '%s': write it like 2026-12-28", s))
	}
	return t
}
`)
	}

	finalBuf.WriteString("\n")
	finalBuf.WriteString(pkgLevelBuf.String())

	return finalBuf.String(), nil
}

// parseDateCall emits a call to the generated parseDate helper and records
// that the program needs it, wherever in the program the call ends up.
func parseDateCall(arg string, ctx *transpileContext) string {
	ctx.usedModules["parse_date"] = true
	ctx.usedModules["time"] = true
	return fmt.Sprintf("parseDate(%s)", arg)
}

// comparableGoTypes are the Go types produced by mapSymbolToGoType that are
// already valid map/sync.Map keys on their own. Anything else (slices, maps,
// struct pointers) is written into a string via caja_memo_key instead.
var comparableGoTypes = map[string]bool{
	"float64":   true,
	"string":    true,
	"bool":      true,
	"time.Time": true,
}

// transpileMemoBinding emits a memoized function bound via `let`/`const` as
// two predeclared local closures: `name` is the caching wrapper (checks and
// populates a sync.Map keyed on the arguments and on what it captured that
// can change), and
// `name_impl` holds the original function body. Both are predeclared before
// either is assigned so they can safely reference each other and anything
// else in scope — needed for recursive memoized functions (e.g. Fibonacci)
// and for closures over outer variables, since neither can be a real
// package-level Go func (see the memoization plan for why).
func transpileMemoBinding(name string, fnLit *ast.FunctionLiteral, ctx *transpileContext) (string, error) {
	a := ctx.analyzer
	sym, _ := a.GetSymbol(fnLit)
	fnSym, _ := sym.(*symbol.FunctionSymbol)

	var params []string
	var paramNames []string
	var paramGoTypes []string
	for i, param := range fnLit.Parameters {
		pt := "any"
		if fnSym != nil && i < len(fnSym.ParamTypes()) {
			if t := ctx.mapSymbolToGoType(fnSym.ParamTypes()[i]); t != "" {
				pt = t
			}
		}
		params = append(params, fmt.Sprintf("%s %s", goName(param.Name), pt))
		paramNames = append(paramNames, goName(param.Name))
		paramGoTypes = append(paramGoTypes, pt)
	}

	retType := ""
	if fnSym != nil && !isNothingReturnType(fnSym.ReturnType()) {
		retType = ctx.mapSymbolToGoType(fnSym.ReturnType())
	}

	fnCtx := &transpileContext{
		analyzer:                  a,
		currentFunctionParams:     paramNames,
		currentFunctionReturnType: retType,
		currentFunction:           fnSym,
		usedModules:               ctx.usedModules,
		CurrentModulePath:         ctx.CurrentModulePath,
		CurrentSourceFile:         ctx.CurrentSourceFile,
		packageLevelCode:          ctx.packageLevelCode,
		genericContext:            ctx.genericContext,
		topLevelFileName:          ctx.topLevelFileName,
		inFunction:                true,
	}
	// currentFuncName stays empty: a tail call that jumps back to the start would
	// leave the results of the calls it replaces out of the cache.
	if ctx.currentFunctionBody != nil {
		fnCtx.currentFunctionBody = ctx.currentFunctionBody
	} else {
		fnCtx.currentFunctionBody = fnLit.Body
	}

	body, err := transpileStatement(fnLit.Body, fnCtx)
	if err != nil {
		return "", err
	}

	wrapperName := prefixIdentifier(ctx, name)
	implName := wrapperName + "_impl"
	cacheVar := "_memo_" + wrapperName

	sig := fmt.Sprintf("func(%s)", strings.Join(params, ", "))
	if retType != "" {
		sig += " " + retType
	}

	keyParts, keyTypes := paramNames, paramGoTypes
	byContent := slices.ContainsFunc(keyTypes, func(goType string) bool { return !comparableGoTypes[goType] })

	var keyExpr string
	switch {
	case byContent:
		keyExpr = fmt.Sprintf("caja_memo_key(%s)", strings.Join(keyParts, ", "))
		ctx.usedModules["memo_key"] = true
		enableInspection(ctx)
		ctx.usedModules["sort"] = true
	case len(keyParts) == 0:
		keyExpr = "struct{}{}"
	case len(keyParts) == 1:
		keyExpr = keyParts[0]
	default:
		var fields []string
		for i := range keyParts {
			fields = append(fields, fmt.Sprintf("F%d %s", i, keyTypes[i]))
		}
		keyExpr = fmt.Sprintf("struct{ %s }{ %s }", strings.Join(fields, "; "), strings.Join(keyParts, ", "))
	}

	ctx.usedModules["sync"] = true

	var out bytes.Buffer
	if ctx.inFunction {
		// Each call of the enclosing function makes a new closure, whose
		// results may depend on what that call captured, so the closure gets
		// a cache of its own.
		out.WriteString(fmt.Sprintf("var %s sync.Map\n", cacheVar))
	} else {
		ctx.packageLevelCode.WriteString(fmt.Sprintf("var %s sync.Map\n", cacheVar))
	}
	out.WriteString(fmt.Sprintf("var %s %s\n", wrapperName, sig))
	out.WriteString(fmt.Sprintf("var %s %s\n", implName, sig))
	out.WriteString(fmt.Sprintf("%s = %s {\n", wrapperName, sig))
	entry, stored := "v", "_result"
	if byContent {
		out.WriteString(fmt.Sprintf("_key, _keep := %s\n", keyExpr))
		entry, stored = "v.(cajaMemoEntry).result", "cajaMemoEntry{_result, _keep}"
	} else {
		out.WriteString(fmt.Sprintf("_key := %s\n", keyExpr))
	}
	out.WriteString(fmt.Sprintf("if v, ok := %s.Load(_key); ok {\n", cacheVar))
	out.WriteString(fmt.Sprintf("_cached, _ := %s.(%s) // nil has no type to assert\nreturn _cached\n", entry, retType))
	out.WriteString("}\n")
	out.WriteString(fmt.Sprintf("_result := %s(%s)\n", implName, strings.Join(paramNames, ", ")))
	if fnSym != nil && isSharableSymbol(fnSym.ReturnType()) {
		// The cache is a long-lived second owner of whatever gets stored
		// here, regardless of whether the impl's own return statement saw
		// it as a fresh, uniquely-owned value (e.g. a struct literal
		// returned directly, trusted as "owned" and left unmarked there).
		// Without this, the very first call's result is stored unshared,
		// and mutating the caller's copy corrupts the cached entry for
		// every future call with the same key. Marking it once here is
		// enough — cajaShared lives on the struct instance itself, so it
		// stays set across every future cache hit that hands out this
		// same pointer (see the `return v.(...)` cache-hit path above).
		ctx.usedModules["cow_shared"] = true
		out.WriteString("_result = cajaShare(_result)\n")
	}
	out.WriteString(fmt.Sprintf("%s.Store(_key, %s)\n", cacheVar, stored))
	out.WriteString("return _result\n")
	out.WriteString("}\n")
	out.WriteString(fmt.Sprintf("%s = %s %s", implName, sig, body))

	return out.String(), nil
}

func transpileStatement(stmt ast.Statement, ctx *transpileContext) (string, error) {
	a := ctx.analyzer
	switch s := stmt.(type) {
	case *ast.LetStatement:
		if fnLit, ok := s.Value.(*ast.FunctionLiteral); ok && fnLit.IsMemo {
			return transpileMemoBinding(s.Name.Value, fnLit, ctx)
		}

		sym, ok := a.GetSymbol(s)
		if function := genericFunction(sym); function != nil {
			return bindGenericFunction(s.Name, s.Value, function, ctx)
		}
		varType := ""
		if ok {
			varType = ctx.mapSymbolToGoType(sym)
		}

		// sym is nil (ok == false) when a.GetSymbol found nothing, but a nil
		// interface always fails a concrete-type assertion cleanly, so
		// isActive is already false in that case with no need to also
		// check ok here.
		if activeSym, isActive := sym.(*symbol.ActiveSymbol); isActive {
			if callExpr, deps, isReactive := reactiveCallInfo(s.Value); isReactive {
				val, err := transpileReactiveCallExpression(callExpr, deps, activeSym, ctx)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("var %s %s = %s", prefixIdentifier(ctx, s.Name.Value), varType, val), nil
			}

			// Plain "source" active variable: the initializer is transpiled
			// against the *underlying* type (not varType, which is the
			// wrapped *cajaActive[T]) and wrapped in newCajaActive.
			underlyingType := ctx.mapSymbolToGoType(activeSym.Underlying)
			val, err := transpileValue(s.Value, ctx, underlyingType, activeSym.Underlying)
			if err != nil || val == "" {
				return "", err
			}
			return fmt.Sprintf("var %s %s = newCajaActive(%s)", prefixIdentifier(ctx, s.Name.Value), varType, val), nil
		}

		val, err := transpileValue(s.Value, ctx, varType, sym)
		if err != nil || val == "" {
			return "", err
		}

		if decl, ok := selfReferencingFunctionDecl(prefixIdentifier(ctx, s.Name.Value), s.Name.Value, s.Value, varType, val); ok {
			return decl, nil
		}

		if varType != "" && varType != "any" {
			return fmt.Sprintf("var %s %s = %s", prefixIdentifier(ctx, s.Name.Value), varType, val), nil
		}
		return fmt.Sprintf("%s := %s", prefixIdentifier(ctx, s.Name.Value), val), nil

	case *ast.ConstStatement:
		if fnLit, ok := s.Value.(*ast.FunctionLiteral); ok && fnLit.IsMemo {
			return transpileMemoBinding(s.Name.Value, fnLit, ctx)
		}

		sym, ok := a.GetSymbol(s)
		if function := genericFunction(sym); function != nil {
			return bindGenericFunction(s.Name, s.Value, function, ctx)
		}
		varType := ""
		if ok {
			varType = ctx.mapSymbolToGoType(sym)
		}

		val, err := transpileValue(s.Value, ctx, varType, sym)
		if err != nil || val == "" {
			return "", err
		}

		// See the matching LetStatement case above: a self-referential
		// function literal can't use Go's ":=" short form either, for the
		// same "name not yet in scope inside its own initializer" reason.
		// Appends "// const" to match the plain (non-self-referencing) const
		// case just below, which does the same for the ordinary ":=" form.
		if decl, ok := selfReferencingFunctionDecl(prefixIdentifier(ctx, s.Name.Value), s.Name.Value, s.Value, varType, val); ok {
			return decl + " // const", nil
		}

		return fmt.Sprintf("%s := %s // const", prefixIdentifier(ctx, s.Name.Value), val), nil

	case *ast.ReturnStatement:
		if callNode, ok := s.ReturnValue.(*ast.CallExpression); ok {
			if ident, ok := callNode.Function.(*ast.Identifier); ok && ctx.currentFuncName != "" && ident.Value == ctx.currentFuncName {
				ctx.hasTailCall = true
				var buf bytes.Buffer
				for i, arg := range callNode.Arguments {
					argStr, err := transpileValue(arg, ctx, "", parameterType(ctx.currentFunction, i))
					if err != nil {
						return "", err
					}
					buf.WriteString(fmt.Sprintf("_tco%d := %s\n", i, argStr))
				}
				for i, param := range ctx.currentFunctionParams {
					buf.WriteString(fmt.Sprintf("%s = _tco%d\n", param, i))
				}
				buf.WriteString("continue")
				return buf.String(), nil
			}
		}

		// A bare `Nothing {}` literal has no backing Go type anywhere in the
		// generated program (it's the analyzer's synthetic void-marker
		// struct, never a real `type Nothing struct{}` from user source — see
		// isNothingReturnType), and being a fields-less literal it can't have
		// side effects worth preserving, so skip transpiling it rather than
		// emit a reference to an undefined "Nothing" Go type.
		if structLit, ok := s.ReturnValue.(*ast.StructLiteral); ok && structLit.StructName == "Nothing" {
			s = &ast.ReturnStatement{Token: s.Token}
		}

		var returnType symbol.Symbol
		if ctx.currentFunction != nil {
			returnType = ctx.currentFunction.ReturnType()
		}
		val, err := transpileValue(s.ReturnValue, ctx, ctx.currentFunctionReturnType, returnType)
		if err != nil {
			return "", err
		}
		// A void Go function (top level, or a "-> Nothing" Caja function —
		// see isNothingReturnType) can't take a return value even when the
		// Caja source explicitly wrote one (e.g. `return Nothing {}`), so the
		// transpiled value is evaluated for side effects only and discarded.
		if !ctx.inFunction || ctx.currentFunctionReturnType == "" {
			if val != "" {
				// "return otherFn(...)" where otherFn ALSO returns Nothing
				// (not the enclosing function calling itself — that's the
				// tail-call-rewrite case above) transpiles otherFn's call to
				// a Go call with zero return values, since a "-> Nothing"
				// Caja function has no Go return value at all (unlike a
				// value-returning function whose result this branch would
				// otherwise legitimately need to `_ = `-discard). Wrapping
				// a zero-value call in "_ = ..." is itself invalid Go
				// ("(no value) used as value") — confirmed failing for both
				// a plain two-function case and @caja/std's
				// forEachIndexed/_forEachIndexed wrapper pair, which is
				// exactly this shape. Only skip the "_ = " wrap for that
				// specific case; every other discarded value still needs it.
				if isNothingCall(s.ReturnValue, ctx) {
					return fmt.Sprintf("%s\n\treturn", val), nil
				}
				return fmt.Sprintf("_ = %s\n\treturn", val), nil
			}
			return "return", nil
		}
		return fmt.Sprintf("return %s", val), nil
	case *ast.AssignStatement:
		targetSym, _ := a.GetSymbol(s.Name)
		if genericFunction(targetSym) != nil {
			return "", fmt.Errorf("line %d: '%s' is a generic function, so it can't be replaced by another", s.Token.Line, s.Name.Value)
		}
		activeSym, isActive := targetSym.(*symbol.ActiveSymbol)
		if isActive {
			targetSym = activeSym.Underlying
		}
		val, err := transpileValue(s.Value, ctx, "", targetSym)
		if err != nil {
			return "", err
		}
		targetName := resolveIdentifierGoName(s.Name, ctx)
		if isActive {
			return fmt.Sprintf("%s.Set(%s)", targetName, val), nil
		}
		return fmt.Sprintf("%s = %s", targetName, val), nil
	case *ast.ExpressionStatement:
		val, err := transpileExpression(s.Expression, ctx, "")
		if err != nil {
			return "", err
		}
		if _, isIf := s.Expression.(*ast.IfExpression); isIf || val == "" {
			return val, nil
		}
		// Go rejects most expressions as statements, so a value nothing uses
		// is discarded explicitly.
		if _, isNil := s.Expression.(*ast.NilLiteral); isNil {
			return "", nil
		}
		if sym, ok := a.GetSymbol(s.Expression); ok && !isNothingReturnType(sym) {
			return "_ = " + val, nil
		}
		return val, nil
	case *ast.AwaitStatement:
		return transpileAwaitStatement(s, ctx)
	case *ast.IndexAssignmentStatement:
		container, _ := a.GetSymbol(s.Left)
		val, err := transpileValue(s.Value, ctx, "", itemType(container))
		if err != nil {
			return "", err
		}

		return writeInto(s.Left, safeObjects(s.Left), val, ctx, func(left string) (string, error) {
			index, err := transpileExpression(s.Index, ctx, "")
			if err != nil {
				return "", err
			}
			if _, isArr := symbol.WithoutActive(container).(*symbol.ArraySymbol); isArr {
				return fmt.Sprintf("%s.Data[int(%s)]", left, index), nil
			}
			if indexSym, _ := a.GetSymbol(s.Index); isStructKeySymbol(indexSym) {
				index += ".Key()"
			}
			return fmt.Sprintf("%s.Data[%s]", left, index), nil
		})
	case *ast.PropertyAssignmentStatement:
		objSym, _ := a.GetSymbol(s.Object)
		val, err := transpileValue(s.Value, ctx, "", fieldType(objSym, s.Property.Value))
		if err != nil {
			return "", err
		}

		val = nestNullable(val, genericFieldType(objSym, s.Property.Value), fieldType(objSym, s.Property.Value), ctx)

		if modSym, ok := objSym.(*symbol.ModuleSymbol); ok && modSym.FilePath != "" {
			return fmt.Sprintf("%s_%s = %s", sanitizeIdentifier(modSym.FilePath), s.Property.Value, val), nil
		}

		objects := safeObjects(s.Object)
		if s.Safe {
			objects = append(objects, s.Object)
		}
		return writeInto(s.Object, objects, val, ctx, func(left string) (string, error) {
			return left + "." + strings.ToUpper(s.Property.Value[:1]) + s.Property.Value[1:], nil
		})
	case *ast.BlockStatement:
		var buf bytes.Buffer
		buf.WriteString("{\n")
		for _, bstmt := range s.Statements {
			code, err := transpileStatement(bstmt, ctx)
			if err != nil {
				return "", err
			}
			buf.WriteString(lineDirective(ctx.CurrentSourceFile, statementLine(bstmt)))
			buf.WriteString("\t")
			buf.WriteString(code)
			buf.WriteString("\n")
			if name := declaredName(bstmt); name != nil && code != "" && innerGenericOf(name, ctx) == nil {
				// Go rejects a variable that nothing uses.
				buf.WriteString(fmt.Sprintf("\t_ = %s\n", prefixIdentifier(ctx, name.Value)))
			}
		}
		buf.WriteString("}")
		return buf.String(), nil
	case *ast.ImportStatement:
		return fmt.Sprintf("// import %s", s.Path), nil
	case *ast.TypeConstraintStatement:
		baseTypeGo := ctx.mapSymbolToGoType(func() symbol.Symbol { sym, _ := a.GetSymbol(s.BaseType); return sym }())
		baseTypeNoPtr := strings.TrimPrefix(baseTypeGo, "*")
		predGo, err := transpileExpression(s.Predicate, ctx, "")
		if err != nil {
			return "", err
		}
		var buf bytes.Buffer
		// An alias, so that an accepted value keeps the copy-on-write methods
		// of its base type and can be used as one. Struct types may refer to
		// it, and those are declared at package level.
		alias := fmt.Sprintf("type %s = %s\n", goName(s.Name.Value), baseTypeNoPtr)
		if ctx.packageLevelCode != nil {
			ctx.packageLevelCode.WriteString(alias)
		} else {
			buf.WriteString(alias)
		}
		accepts, result := "pred(val)", "&val"
		if strings.HasPrefix(baseTypeGo, "*") {
			accepts, result = "val != nil && pred(val)", "val"
		}
		buf.WriteString(fmt.Sprintf("var validate_%s func(%s) *%s = func(val %s) *%s {\n	pred := %s\n	if %s {\n		return %s\n	}\n	return nil\n}\n", s.Name.Value, baseTypeGo, goName(s.Name.Value), baseTypeGo, goName(s.Name.Value), predGo, accepts, result))
		buf.WriteString(fmt.Sprintf("var _ = validate_%s", s.Name.Value)) // Go rejects unused variables
		return buf.String(), nil
	case *ast.TypeAliasStatement:
		if s.StructDefinition != nil {
			var buf bytes.Buffer
			baseName := prefixIdentifier(ctx, s.Name.Value)
			structName := baseName
			receiverType := baseName
			if len(s.TypeParameters) > 0 {
				var tps, names []string
				for _, tp := range s.TypeParameters {
					constraint := "any"
					if def, ok := a.GetSymbol(s); ok && isKeyOfStruct(symbol.StructDefinition(def), tp, nil) {
						constraint = "comparable"
					}
					tps = append(tps, goName(tp)+" "+constraint)
					names = append(names, goName(tp))
				}
				structName = fmt.Sprintf("%s[%s]", baseName, strings.Join(tps, ", "))
				receiverType = fmt.Sprintf("%s[%s]", baseName, strings.Join(names, ", "))
			}
			buf.WriteString(fmt.Sprintf("type %s struct {\n", structName))
			var sharableFieldNames, genericFieldNames, nullableFieldNames []string
			sym, ok := a.GetSymbol(s)
			if ok {
				if structDef, isStruct := sym.(*symbol.StructDefSymbol); isStruct {
					for _, field := range s.StructDefinition.Fields {
						fieldSym := structDef.Fields[field.Name.Value]
						goType := ctx.mapSymbolToGoType(fieldSym.Type)
						if goType == "" {
							goType = "any"
						}
						// Capitalize field name to make it exported in Go
						exportedName := strings.ToUpper(field.Name.Value[:1]) + field.Name.Value[1:]
						buf.WriteString(fmt.Sprintf("\t%s %s\n", exportedName, goType))
						if isSharableSymbol(fieldSym.Type) {
							sharableFieldNames = append(sharableFieldNames, exportedName)
						} else if _, isGeneric := fieldSym.Type.(*symbol.GenericSymbol); isGeneric {
							genericFieldNames = append(genericFieldNames, exportedName)
						} else if isNullableGeneric(fieldSym.Type) {
							nullableFieldNames = append(nullableFieldNames, exportedName)
						}
					}
				}
			}
			// cajaShared backs the copy-on-write scheme: once a struct value
			// is aliased into a second binding (see maybeShareValue), it's
			// marked shared permanently until a mutation clones it
			// (cajaClone) — a conservative "shared bit", not a refcount,
			// since Go gives no hook for detecting when an alias goes out of
			// scope. Unexported, so it can never collide with a user field
			// (every user field name is capitalized above) — but that also
			// means caja_format_value must skip unexported fields, or this
			// would leak into printed/exported struct output.
			buf.WriteString("\tcajaShared bool\n")
			buf.WriteString("}")

			ctx.usedModules["cow_shared"] = true
			var cascade strings.Builder
			for _, fieldName := range sharableFieldNames {
				// Aliasing this struct implicitly aliases everything
				// reachable through it — s.Books is the same pointer either
				// way the struct itself is reached, so it must be marked
				// shared too, or a later `lib.books[i] = x` (which only
				// checks lib.Books' own bit, not lib's) would mutate an
				// array another binding still sees. cajaSetShared's own
				// nil-guard makes this safe to call unconditionally even
				// for a nullable/unset field.
				cascade.WriteString(fmt.Sprintf("\ts.%s.cajaSetShared()\n", fieldName))
			}
			for _, fieldName := range genericFieldNames {
				// Whether a type parameter stands for something shared is only
				// known once the struct is instantiated.
				cascade.WriteString(fmt.Sprintf("\tif v, ok := any(s.%s).(cajaSharable); ok {\n\t\tv.cajaSetShared()\n\t}\n", fieldName))
			}
			for _, fieldName := range nullableFieldNames {
				cascade.WriteString(fmt.Sprintf("\tcajaShareNullable(s.%s)\n", fieldName))
			}
			buf.WriteString(fmt.Sprintf(`
func (s *%s) cajaSetShared() {
	if s == nil {
		return
	}
	s.cajaShared = true
%s}
func (s *%s) cajaClone() *%s {
	if s == nil {
		return nil
	}
	clone := *s
	clone.cajaShared = false
	return &clone
}
`, receiverType, cascade.String(), receiverType, receiverType))

			return buf.String(), nil
		}
		if s.TargetType.Text() != "" || s.Signature != nil {
			sym, ok := a.GetSymbol(s)
			if ok {
				goType := ctx.mapSymbolToGoType(sym)
				if goType != "" && goType != "any" {
					return fmt.Sprintf("type %s %s", prefixIdentifier(ctx, s.Name.Value), goType), nil
				}
			}
		}
		return fmt.Sprintf("// type %s ...", prefixIdentifier(ctx, s.Name.Value)), nil

	case *ast.EnumStatement:
		// An enum has no Go type of its own — mapSymbolToGoType deliberately
		// has no EnumSymbol case, so every use of an enum-typed value already
		// transpiles as its backing primitive type (see the PropertyExpression
		// case below, which emits an enum member access as the member's raw
		// literal value). The declaration itself therefore emits nothing.
		return "", nil

	case *ast.UnionStatement:
		var buf bytes.Buffer
		unionName := prefixIdentifier(ctx, s.Name.Value)
		buf.WriteString(fmt.Sprintf("type %s interface{ is%s() }\n", unionName, unionName))
		sym, ok := a.GetSymbol(s)
		if ok {
			if unionSym, isUnion := sym.(*symbol.UnionSymbol); isUnion {
				for _, variantIdent := range s.Variants {
					variantDef, exists := unionSym.Variants[variantIdent.Value]
					if !exists {
						continue
					}
					// Use the same prefixing prefixIdentifier applies to the
					// variant's own `type X struct {...}` declaration (not
					// mapSymbolToGoType's cross-file-relative prefixing,
					// which is wrong here: within a module's own transpile
					// pass, a struct declared in that same module is never
					// "foreign" relative to itself, so it would come back
					// unprefixed and the method would land on a Go type
					// name that's never actually declared).
					variantGoType := "*" + prefixIdentifier(ctx, variantDef.Name)
					buf.WriteString(fmt.Sprintf("func (%s) is%s() {}\n", variantGoType, unionName))
				}
			}
		}
		return buf.String(), nil

	default:
		// Fallback for unsupported statements
		return fmt.Sprintf("// unsupported statement: %T", stmt), nil
	}
}

func transpileExpression(expr ast.Expression, ctx *transpileContext, expectedType string) (string, error) {
	return transpileExpressionInternal(expr, ctx, expectedType, nil)
}

// transpileValue transpiles a value that is stored in, passed to or returned
// as something of the type target (nil if unknown). Every such place must use
// it: this is where a shared value is marked, and where a value becomes nil if
// it doesn't meet target's constraint.
func transpileValue(expr ast.Expression, ctx *transpileContext, expectedType string, target symbol.Symbol) (string, error) {
	val, err := transpileExpressionInternal(expr, ctx, expectedType, target)
	if err != nil || val == "" {
		return "", err
	}
	val = maybeShareValue(expr, val, ctx)

	switch expr.(type) {
	case *ast.ArrayLiteral, *ast.MapLiteral:
		return val, nil // each item was checked on its own
	}
	given, _ := ctx.analyzer.GetSymbol(expr)
	if constraint := uncheckedConstraint(given, target); constraint != nil {
		return fmt.Sprintf("validate_%s(%s)", constraint.Name, val), nil
	}
	if uncheckedConstraint(itemType(given), itemType(target)) != nil {
		return "", fmt.Errorf("line %d: %s can't be used as %s, because its items were not checked", ast.StartToken(expr).Line, given, target)
	}
	return makeNullable(val, given, target, ctx), nil
}

// uncheckedConstraint returns the constraint a value of the type given has to
// be tested against to be used as wanted, or nil if there is none.
func uncheckedConstraint(given, wanted symbol.Symbol) *symbol.ConstraintSymbol {
	nullable, ok := wanted.(*symbol.NullableSymbol)
	if !ok {
		return nil
	}
	constraint, ok := nullable.Underlying.(*symbol.ConstraintSymbol)
	if !ok {
		return nil
	}
	if _, isNil := given.(*symbol.NullSymbol); isNil {
		return nil
	}
	if from, ok := withoutNil(given).(*symbol.ConstraintSymbol); ok && from.Name == constraint.Name {
		return nil
	}
	return constraint
}

func withoutNil(sym symbol.Symbol) symbol.Symbol {
	sym = symbol.WithoutActive(sym)
	if nullable, ok := sym.(*symbol.NullableSymbol); ok {
		return nullable.Underlying
	}
	return sym
}

// itemType returns the type of an array's elements or a map's values, or nil.
func itemType(container symbol.Symbol) symbol.Symbol {
	switch c := withoutNil(container).(type) {
	case *symbol.ArraySymbol:
		return c.ElementSymbol()
	case *symbol.MapSymbol:
		return c.Value
	}
	return nil
}

// fieldType returns the type of a struct's field, or nil.
func fieldType(object symbol.Symbol, name string) symbol.Symbol {
	switch s := withoutNil(object).(type) {
	case *symbol.StructInstanceSymbol:
		return s.Def.Fields[name].Type
	case *symbol.StructDefSymbol:
		return s.Fields[name].Type
	}
	return nil
}

// parameterType returns the type of a function's parameter, or nil.
func parameterType(function *symbol.FunctionSymbol, index int) symbol.Symbol {
	if function == nil || index >= len(function.ParamTypes()) {
		return nil
	}
	return function.ParamTypes()[index]
}

// literalType returns the type to give an array or map literal: target if that
// one has constrained items, since the literal's own type, own, only knows
// what the items are before they are checked, or if an empty literal leaves
// part of it unknown.
func literalType(own, target symbol.Symbol) symbol.Symbol {
	for item := itemType(target); item != nil; item = itemType(item) {
		if _, ok := withoutNil(item).(*symbol.ConstraintSymbol); ok {
			return withoutNil(target)
		}
	}
	wanted := withoutNil(target)
	if constraint, ok := wanted.(*symbol.ConstraintSymbol); ok {
		wanted = constraint.BaseType
	}
	if itemType(wanted) != nil && symbol.IsVague(own) {
		return wanted
	}
	return own
}

// reactiveCallInfo reports whether expr is a call expression with at least
// one `react`-marked argument, and if so returns the call and the
// identifiers of each react-marked dependency (in argument order) — used
// by transpileStatement's *ast.LetStatement case to route to
// transpileReactiveCallExpression instead of ordinary call codegen.
func reactiveCallInfo(expr ast.Expression) (*ast.CallExpression, []*ast.Identifier, bool) {
	callExpr, ok := expr.(*ast.CallExpression)
	if !ok {
		return nil, nil, false
	}
	var deps []*ast.Identifier
	for _, arg := range callExpr.Arguments {
		if prefix, ok := arg.(*ast.PrefixExpression); ok && prefix.Operator == "react" {
			if ident, ok := prefix.Right.(*ast.Identifier); ok {
				deps = append(deps, ident)
			}
		}
	}
	if len(deps) == 0 {
		return nil, nil, false
	}
	return callExpr, deps, true
}

// transpileReactiveCallExpression compiles a call with one or more
// react-marked arguments into an IIFE that computes the initial value,
// registers the result cell as a dependent of each dependency (via
// addDependent), and returns the cell. A dependency's own eventual Set call
// triggers cajaPropagate, which recomputes this cell (via cajaRecompute,
// calling the recompute closure defined here) in topological order relative
// to every other transitively-affected cell — not immediately/inline the
// way a plain per-edge subscriber callback would, which is what let a
// shared downstream consumer of two changed dependencies (a "diamond")
// observe a torn intermediate state and recompute twice. See cajaPropagate
// and cajaActive.Set's doc comments (builtins.go) for the full design and
// the verified reason goroutine-based propagation was rejected instead.
//
// A react-marked argument that is itself a derived active value (chained
// reactivity, e.g. `d = h(react b)` where `b = f(react a)`) is fully
// supported, not rejected: callExpr is transpiled through the ordinary
// call-codegen path, which already auto-unwraps any active identifier
// (including a derived one) via .Get() — chaining requires no special
// handling here at all, only cajaPropagate's topological ordering to be
// correct once fan-in is involved.
func transpileReactiveCallExpression(callExpr *ast.CallExpression, deps []*ast.Identifier, resultSym *symbol.ActiveSymbol, ctx *transpileContext) (string, error) {
	ctx.usedModules["active_cell"] = true
	resultGoType := ctx.mapSymbolToGoType(resultSym.Underlying)

	callStr, err := transpileExpression(callExpr, ctx, "")
	if err != nil {
		return "", err
	}

	var buf bytes.Buffer
	buf.WriteString(fmt.Sprintf("func() *cajaActive[%s] {\n", resultGoType))
	buf.WriteString(fmt.Sprintf("cell := newCajaActive(%s)\n", callStr))
	buf.WriteString(fmt.Sprintf("cell.recompute = func() { cell.cajaSetFromRecompute(%s) }\n", callStr))
	for _, dep := range deps {
		buf.WriteString(fmt.Sprintf("%s.addDependent(cell)\n", resolveIdentifierGoName(dep, ctx)))
	}
	buf.WriteString("return cell\n}()")
	return buf.String(), nil
}

// resolveIdentifierGoName resolves an Identifier to its bare (possibly
// cross-module-prefixed) Go variable name, with no active-unwrap applied —
// the raw name a declaration/assignment target or a `react` operand needs.
// Ordinary reads go through transpileExpressionInternal's *ast.Identifier
// case instead, which calls this and then conditionally appends .Get().
func resolveIdentifierGoName(e *ast.Identifier, ctx *transpileContext) string {
	a := ctx.analyzer
	if generic := innerGenericOf(e, ctx); generic != nil {
		return generic.name
	}
	token, filePath, ok := a.GetDefinition(e)
	if name, isCaptured := ctx.captured[definition{token, filePath}]; ok && isCaptured {
		return name
	}
	// Deliberately compared against a.GlobalEnv().FileName here, NOT the
	// stable ctx.topLevelFileName used for struct/union symbol names
	// elsewhere: entry.FilePath (see analyzer/scope.go's declare/
	// declareImport) is set to "whichever file's analyzer processed this
	// declaration" for EVERY binding, local params/lets included — there's
	// no such thing as a "local struct type" the way there is a local
	// variable, so the struct-symbol case can safely treat "not the
	// top-level script" as "always prefixed". Here, comparing against
	// ctx.topLevelFileName would wrongly module-prefix a perfectly
	// ordinary function parameter or local `let` just because the function
	// enclosing it happens to live inside an imported module's file —
	// a.GlobalEnv().FileName instead reflects "the file whose code is
	// CURRENTLY being transpiled" (ctx.analyzer is swapped per-module
	// during that loop), which is what a local binding needs to be
	// compared against to correctly stay unprefixed while its own
	// enclosing module's code is what's being generated, and only get
	// prefixed when referenced from elsewhere.
	if ok && filePath != "" && filePath != a.GlobalEnv().FileName {
		// Identifier was defined in another module
		return sanitizeIdentifier(filePath) + "_" + e.Value
	}
	// If it's a global variable defined in the current module being transpiled (not main)
	if ctx.CurrentModulePath != "" {
		tok, filePath, ok := a.GetDefinition(e)
		if entry, isGlobal := a.GlobalScope()[e.Value]; isGlobal && ok && filePath == ctx.CurrentModulePath && tok == entry.DefinitionToken {
			// The tok == entry.DefinitionToken check is load-bearing, not
			// redundant with the surrounding conditions: a same-named local
			// (a function parameter, or a `let` inside a nested scope) that
			// merely shadows a module-level binding of the same name also
			// satisfies "a global with this name exists" (isGlobal, a pure
			// name lookup into GlobalScope) and "this identifier's own
			// definition lives in the current module's file" (filePath ==
			// ctx.CurrentModulePath, trivially true for ANY binding declared
			// in this same file, local or global) without actually
			// referring to the global at all. Only comparing this
			// occurrence's own resolved definition token against the
			// global scope entry's recorded token confirms this identifier
			// really does resolve to the module-level binding — otherwise a
			// local shadowing a sibling global name got module-prefixed by
			// mistake and resolved to the wrong (global) variable at
			// runtime, a real, confirmed miscompilation for e.g. a
			// module-level `text` function and an unrelated function
			// elsewhere in that same module with its own `text` parameter.
			return sanitizeIdentifier(ctx.CurrentModulePath) + "_" + e.Value
		}
	}
	return goName(e.Value)
}

func transpileExpressionInternal(expr ast.Expression, ctx *transpileContext, expectedType string, target symbol.Symbol) (string, error) {
	if expr == nil {
		return "", nil
	}
	a := ctx.analyzer
	switch e := expr.(type) {
	case *ast.Identifier:
		importedMod := a.GetImportedModule(e)
		if importedMod != "" && builtinModules[importedMod] {
			return transpileBuiltinProperty(importedMod, e.Value, ctx)
		}
		if name, ok := ctx.taskReads[e]; ok {
			ctx.usedTaskReads[e] = true
			return name, nil
		}
		if generic := innerGenericOf(e, ctx); generic != nil && generic.isMaker {
			return makeFunctionFor(e, generic, target, ctx)
		}
		name := resolveIdentifierGoName(e, ctx)
		// An ordinary read of an `active` identifier transparently unwraps
		// to its underlying value here — the one, centralized place every
		// identifier read flows through — so arithmetic, function
		// arguments, string interpolation, etc. all just work with no
		// per-call-site handling (see ActiveSymbol's doc comment). A
		// `react`-marked argument reads through this exact path too (its
		// PrefixExpression codegen just forwards here, like move does) —
		// the *dependency list* used to wire addDependent calls is extracted
		// separately, directly off the AST (see reactiveCallInfo), never
		// from this transpiled text.
		if sym, ok := a.GetSymbol(e); ok {
			if _, isActive := sym.(*symbol.ActiveSymbol); isActive {
				return name + ".Get()", nil
			}
		}
		return name, nil
	case *ast.GenericIdentifier:
		return transpileGenericIdentifier(e, ctx)
	case *ast.NumberLiteral:
		return formatNumberLiteral(e.Value), nil
	case *ast.StringLiteral:
		return fmt.Sprintf("%q", e.Value), nil
	case *ast.InterpolatedStringLiteral:
		return transpileInterpolatedStringLiteral(e, ctx)
	case *ast.BooleanLiteral:
		return fmt.Sprintf("%v", e.Value), nil
	case *ast.NilLiteral:
		return "nil", nil
	case *ast.DateLiteral:
		return parseDateCall(fmt.Sprintf("%q", e.Value), ctx), nil
	case *ast.StructLiteral:
		var buf bytes.Buffer
		sym, _ := a.GetSymbol(e)
		goType := e.StructName
		if sym != nil {
			goType = strings.TrimPrefix(ctx.mapSymbolToGoType(sym), "*")
		}

		// Wrapped in an outer (...): `&Type{...}` immediately followed by a
		// selector/index (e.g. this literal used as a bare `Point{x:1}.x`
		// expression, or piped into something that appends `.Field`/`[i]`)
		// would otherwise parse as `&(Type{...}.Field)` — Go's `&` binds
		// looser than `.`/`[]` — which fails to compile since a struct
		// literal's field/element isn't addressable. The parens make `&`
		// bind to the whole literal first, matching what's actually meant.
		buf.WriteString(fmt.Sprintf("(&%s{\n", goType))
		for _, name := range e.FieldNames() {
			val := e.Fields[name]
			valStr, err := transpileValue(val, ctx, "", fieldType(sym, name))
			if err != nil {
				return "", err
			}
			valStr = nestNullable(valStr, genericFieldType(sym, name), fieldType(sym, name), ctx)
			exportedName := strings.ToUpper(name[:1]) + name[1:]
			buf.WriteString(fmt.Sprintf("%s: %s,\n", exportedName, valStr))
		}
		buf.WriteString("})")
		return buf.String(), nil
	case *ast.ArrayLiteral:
		sym, _ := a.GetSymbol(e)
		sym = literalType(sym, target)
		goType := ctx.mapSymbolToGoType(sym)
		usedFallback := false
		// An empty array literal's own symbol is ArraySymbol(Any) — a
		// non-empty but vague "*cajaArray[any]" that would otherwise never
		// let expectedType (e.g. a function's declared [Transition] return
		// type) correct it, exactly the bug already fixed for MapLiteral's
		// equivalent "*cajaMap[any, any]" case below.
		if (goType == "" || goType == "*cajaArray[any]") && expectedType != "" {
			goType = expectedType
			usedFallback = true
		}
		if goType == "" {
			goType = "*cajaArray[any]"
		}
		ctx.usedModules["cow_array"] = true
		wrapperType := strings.TrimPrefix(goType, "*")
		elemType := "any"
		if arrSym, ok := sym.(*symbol.ArraySymbol); ok && !usedFallback {
			if et := ctx.mapSymbolToGoType(arrSym.ElementSymbol()); et != "" {
				elemType = et
			}
		} else if args := splitGenericTypeArgs(wrapperType); len(args) == 1 {
			elemType = args[0]
		}
		var elements []string
		for _, el := range e.Elements {
			elStr, err := transpileValue(el, ctx, "", itemType(sym))
			if err != nil {
				return "", err
			}
			elements = append(elements, elStr)
		}
		// Parenthesized for the same reason StructLiteral's is — see its comment.
		return fmt.Sprintf("(&%s{Data: []%s{%s}})", wrapperType, elemType, strings.Join(elements, ", ")), nil
	case *ast.MapLiteral:
		sym, _ := a.GetSymbol(e)
		sym = literalType(sym, target)
		goType := ctx.mapSymbolToGoType(sym)
		usedFallback := false
		if goType == "" || goType == "*cajaMap[any, any]" {
			if expectedType != "" {
				goType = expectedType
				usedFallback = true
			} else {
				goType = "*cajaMap[any, any]"
			}
		}
		ctx.usedModules["cow_map"] = true
		wrapperType := strings.TrimPrefix(goType, "*")
		kType, vType := "any", "any"
		// When goType came from expectedType (sym's own key/value types were
		// empty or vaguely "any, any" — that's exactly why the fallback
		// fired), extract kType/vType from the corrected wrapperType instead
		// of re-deriving from that same unhelpful sym.
		if mapSym, ok := sym.(*symbol.MapSymbol); ok && !usedFallback {
			if kt := ctx.mapSymbolToGoType(mapSym.Key); kt != "" {
				kType = kt
				if strings.HasPrefix(kType, "*") {
					kType = "string"
				}
			}
			if vt := ctx.mapSymbolToGoType(mapSym.Value); vt != "" {
				vType = vt
			}
		} else if args := splitGenericTypeArgs(wrapperType); len(args) == 2 {
			kType, vType = args[0], args[1]
		}
		var pairs []string
		for _, k := range e.Keys() {
			v := e.Pairs[k]
			kStr, err := transpileExpression(k, ctx, "")
			if err != nil {
				return "", err
			}
			if kSym, _ := a.GetSymbol(k); isStructKeySymbol(kSym) {
				kStr += ".Key()"
			}

			vStr, err := transpileValue(v, ctx, "", itemType(sym))
			if err != nil {
				return "", err
			}
			pairs = append(pairs, fmt.Sprintf("%s: %s", kStr, vStr))
		}
		// Parenthesized for the same reason StructLiteral's is — see its comment.
		return fmt.Sprintf("(&%s{Data: map[%s]%s{%s}})", wrapperType, kType, vType, strings.Join(pairs, ", ")), nil
	case *ast.IndexExpression:
		left, err := transpileExpression(e.Left, ctx, "")
		if err != nil {
			return "", err
		}
		index, err := transpileExpression(e.Index, ctx, "")
		if err != nil {
			return "", err
		}
		leftSym, _ := a.GetSymbol(e.Left)
		leftSym = symbol.WithoutActive(leftSym)
		if _, isArr := leftSym.(*symbol.ArraySymbol); isArr {
			return fmt.Sprintf("%s.Data[int(%s)]", left, index), nil
		}

		if _, isMap := leftSym.(*symbol.MapSymbol); !isMap {
			// analyzeIndexExpression only lets an ArraySymbol, a MapSymbol, or
			// ANY_OBJ reach here -- so a leftSym that's neither of the first two
			// is ANY_OBJ, meaning its concrete shape (map vs array, or neither)
			// is only known at runtime. This happens once a value has passed
			// through one level of a Map<_, Any>/parsed-JSON-style container:
			// the container itself is a concrete MapSymbol, but each value
			// pulled out of it widens to Any, losing the "it's actually a map"
			// static information a second level of indexing would need. Emit a
			// runtime type-switch instead of assuming .Data exists on whatever
			// Go type this expression happens to have -- it won't, for a bare
			// `any`, and this is exactly how a nested JSON object/array read
			// via http.parseJSON is reached (parsed["a"]["b"]).
			ctx.usedModules["dynamic_index"] = true
			ctx.usedModules["cow_map"] = true
			ctx.usedModules["cow_array"] = true
			return fmt.Sprintf("caja_dynamic_index(%s, %s)", left, index), nil
		}

		if indexSym, _ := a.GetSymbol(e.Index); isStructKeySymbol(indexSym) {
			index += ".Key()"
		}

		return fmt.Sprintf("%s.Data[%s]", left, index), nil
	case *ast.PrefixExpression:
		right, err := transpileExpression(e.Right, ctx, "")
		if err != nil {
			return "", err
		}
		if e.Operator == "move" || e.Operator == "react" {
			// Go doesn't have move; just return the underlying identifier.
			// react's operand already goes through the ordinary Identifier
			// codegen above, which auto-appends .Get() for an active
			// identifier — exactly what's needed here, since this text
			// becomes an ordinary call argument (e.g. reactFn(counter.Get())).
			// The *dependency list* used to wire addDependent calls is
			// extracted separately, directly off the AST (see
			// reactiveCallInfo), not from this codegen path.
			return right, nil
		}
		if e.Operator == "!" {
			return fmt.Sprintf("(!%s)", right), nil
		}
		return fmt.Sprintf("(%s%s)", e.Operator, right), nil
	case *ast.IfExpression:
		cond, err := transpileExpression(e.Condition, ctx, "")
		if err != nil {
			return "", err
		}
		consequence, err := transpileStatement(e.Consequence, ctx)
		if err != nil {
			return "", err
		}
		res := fmt.Sprintf("if %s %s", cond, consequence)
		if e.Alternative != nil {
			alt, err := transpileStatement(e.Alternative, ctx)
			if err != nil {
				return "", err
			}
			res += fmt.Sprintf(" else %s", alt)
		}
		return res, nil
	case *ast.InfixExpression:
		left, err := transpileExpression(e.Left, ctx, "")
		if err != nil {
			return "", err
		}
		right, err := transpileExpression(e.Right, ctx, "")
		if err != nil {
			return "", err
		}
		if e.Operator == "==" {
			return transpileEquality(e, left, right, ctx), nil
		}
		if e.Operator == "!=" {
			return "(!" + transpileEquality(e, left, right, ctx) + ")", nil
		}
		if e.Operator == "%" {
			ctx.usedModules["math"] = true
			return fmt.Sprintf("math.Mod(%s, %s)", left, right), nil
		}
		if e.Operator == "^" {
			ctx.usedModules["math"] = true
			return fmt.Sprintf("math.Pow(%s, %s)", left, right), nil
		}
		// Caja spells its boolean operators as keywords; Go spells them with
		// symbols. Without this lowering the keyword was interpolated
		// verbatim below, producing `(a and b)` — source the analyzer had
		// already accepted (it type-checks and/or/xor as two Booleans) but
		// that no Go compiler would parse. The failure surfaced only at the
		// final `go build`, as a syntax error pointing at Go the user never
		// wrote.
		//
		// && and || short-circuit, which is the conventional reading of
		// `and`/`or` and the behaviour the analyzer's Boolean-only
		// type-check implies. xor lowers to !=, not to Go's ^: for two
		// booleans inequality IS exclusive-or, whereas ^ is BITWISE xor and
		// only defined on integers. Unlike the other two it cannot
		// short-circuit, since the result depends on both operands — which
		// is correct for xor.
		goOperator := e.Operator
		switch e.Operator {
		case "and":
			goOperator = "&&"
		case "or":
			goOperator = "||"
		case "xor":
			goOperator = "!="
		}
		return fmt.Sprintf("(%s %s %s)", left, goOperator, right), nil
	case *ast.IsExpression:
		left, err := transpileExpression(e.Left, ctx, "")
		if err != nil {
			return "", err
		}

		variantGoType := "any"
		if sym, ok := a.GetSymbol(e); ok {
			if nullSym, isNullable := sym.(*symbol.NullableSymbol); isNullable {
				variantGoType = ctx.mapSymbolToGoType(nullSym.Underlying)
			}
		}

		return fmt.Sprintf("func() %s { if v, ok := (%s).(%s); ok { return v }; return nil }()", variantGoType, left, variantGoType), nil
	case *ast.SafePipeExpression:
		leftExpr, err := transpileExpressionInternal(e.Left, ctx, "", nil)
		if err != nil {
			return "", err
		}

		leftSym, _ := ctx.analyzer.GetSymbol(e.Left)
		leftGoType := ctx.mapSymbolToGoType(leftSym)
		if leftGoType == "" {
			leftGoType = "any"
		}

		resultSym, _ := ctx.analyzer.GetSymbol(e)
		resultGoType := ctx.mapSymbolToGoType(resultSym)
		if resultGoType == "" {
			resultGoType = "any"
		}

		needsDeref := false
		if nullableSym, ok := leftSym.(*symbol.NullableSymbol); ok {
			underlyingType := ctx.mapSymbolToGoType(nullableSym.Underlying)
			if !(strings.HasPrefix(underlyingType, "*") || strings.HasPrefix(underlyingType, "map[") ||
				strings.HasPrefix(underlyingType, "[]") || strings.HasPrefix(underlyingType, "func(") ||
				underlyingType == "any") {
				needsDeref = true
			}
		}

		valName := "_val"
		if needsDeref {
			valName = "*_val"
		}

		originalArg := e.Call.Arguments[0]
		e.Call.Arguments[0] = &ast.Identifier{Value: valName}

		callExpr, err := transpileExpressionInternal(e.Call, ctx, "", nil)

		e.Call.Arguments[0] = originalArg

		if err != nil {
			return "", err
		}

		if isNothingReturnType(resultSym) {
			return fmt.Sprintf("func(_val %s) { if _val != nil { %s } }(%s)", leftGoType, callExpr, leftExpr), nil
		}
		give := "return " + callExpr
		if callSym, _ := ctx.analyzer.GetSymbol(e.Call); resultGoType != "any" && ctx.mapSymbolToGoType(callSym) != resultGoType {
			// The function gives a plain value, which can't be nil in Go.
			give = fmt.Sprintf("v := %s; return &v", callExpr)
		}
		return fmt.Sprintf("func(_val %s) %s { if _val != nil { %s }; return nil }(%s)", leftGoType, resultGoType, give, leftExpr), nil
	case *ast.StreamPipeExpression:
		return transpileStreamPipeExpression(e, ctx)
	case *ast.AsyncExpression:
		return transpileAsyncExpression(e, ctx)
	case *ast.UnwrapExpression:
		return transpileUnwrapExpression(e, ctx)
	case *ast.CallExpression:
		if prop, ok := e.Function.(*ast.PropertyExpression); ok {
			objSym, _ := a.GetSymbol(prop.Object)
			if modSym, isMod := objSym.(*symbol.ModuleSymbol); isMod && builtinModules[modSym.FilePath] {
				return transpileBuiltinCall(modSym.FilePath, prop.Property.Value, e.Arguments, ctx)
			}
			// UFCS sugar: receiver.fn(args...) where receiver is a plain value
			// (not a module), resolved by the analyzer against a function
			// exported by an imported module (builtin or real) or declared
			// as a top-level function in this file, whose first parameter
			// type matches the receiver's type. Route through the same
			// codegen the direct/qualified call form for that function
			// already uses, with the receiver spliced in as argument 0.
			if modulePath, isUFCS := a.GetUFCSModulePath(prop); isUFCS {
				return transpileUFCSCall(modulePath, e, prop, ctx)
			}
		} else if ident, ok := e.Function.(*ast.Identifier); ok {
			importedMod := a.GetImportedModule(ident)
			if importedMod != "" && builtinModules[importedMod] {
				return transpileBuiltinCall(importedMod, ident.Value, e.Arguments, ctx)
			}
		}

		fn, err := transpileCallee(e, ctx)
		if err != nil {
			return "", err
		}
		if fn == "print" {
			fn = "fmt.Println"
		}

		callArgs := e.Arguments
		if resolved, ok := a.GetResolvedCallArguments(e); ok {
			callArgs = resolved
		}
		return transpileCallWithArgs(fn, e, e.Function, callArgs, ctx)
	case *ast.PropertyExpression:
		objSym, _ := a.GetSymbol(e.Object)
		if modSym, ok := objSym.(*symbol.ModuleSymbol); ok {
			if builtinModules[modSym.Name()] {
				return transpileBuiltinProperty(modSym.Name(), e.Property.Value, ctx)
			} else if modSym.FilePath != "" {
				name := sanitizeIdentifier(modSym.FilePath) + "_" + e.Property.Value
				if member, _ := a.GetSymbol(e); isActive(member) {
					name += ".Get()"
				}
				return name, nil
			}
		}
		if enumSym, ok := objSym.(*symbol.EnumSymbol); ok {
			// An enum has no Go type/value of its own (see the
			// *ast.EnumStatement case above) — a member access transpiles
			// directly to the member's underlying literal value, already a
			// plain Go value of the backing type, so it drops straight into
			// any context expecting that type (a string parameter, a
			// map[string]string key/value, ...) with no wrapping or cast.
			value := enumSym.Members[e.Property.Value]
			return fmt.Sprintf("%q", value), nil
		}

		obj, err := transpileExpression(e.Object, ctx, "")
		if err != nil {
			return "", err
		}
		prop := strings.ToUpper(e.Property.Value[:1]) + e.Property.Value[1:]

		if e.Safe {
			objSym, _ := a.GetSymbol(e.Object)
			objType := ctx.mapSymbolToGoType(objSym)
			if objType == "" {
				objType = "any"
			}

			propSym, _ := a.GetSymbol(e)
			propType := ctx.mapSymbolToGoType(propSym)
			if propType == "" {
				propType = "any"
			}

			// We need to know if the actual struct field is a primitive value type so we can take its address.
			fieldIsValueType := false
			if nullableObj, isNullable := objSym.(*symbol.NullableSymbol); isNullable {
				objSym = nullableObj.Underlying
			}
			if constraint, isConstraint := objSym.(*symbol.ConstraintSymbol); isConstraint {
				objSym = constraint.BaseType
			}
			var structDef *symbol.StructDefSymbol
			if inst, isInst := objSym.(*symbol.StructInstanceSymbol); isInst {
				structDef = inst.Def
			} else if def, isDef := objSym.(*symbol.StructDefSymbol); isDef {
				structDef = def
			}

			if structDef != nil {
				if fieldSym, exists := structDef.Fields[e.Property.Value]; exists {
					fieldGoType := ctx.mapSymbolToGoType(fieldSym.Type)
					if fieldGoType == "float64" || fieldGoType == "bool" || fieldGoType == "string" {
						fieldIsValueType = true
					}
				}
			}

			if !fieldIsValueType {
				field := flattenNullable("obj."+prop, genericFieldType(objSym, e.Property.Value), fieldType(objSym, e.Property.Value), ctx)
				return fmt.Sprintf(`func(obj %s) %s { if obj != nil { return %s }; return nil }(%s)`, objType, propType, field, obj), nil
			} else {
				return fmt.Sprintf(`func(obj %s) %s { if obj != nil { v := obj.%s; return &v }; return nil }(%s)`, objType, propType, prop, obj), nil
			}
		}

		return flattenNullable(fmt.Sprintf("%s.%s", obj, prop), genericFieldType(objSym, e.Property.Value), fieldType(objSym, e.Property.Value), ctx), nil
	case *ast.FunctionLiteral:
		sym, _ := a.GetSymbol(e)
		fnSym, _ := sym.(*symbol.FunctionSymbol)
		var params []string
		var paramNames []string
		for i, param := range e.Parameters {
			pt := "any"
			if fnSym != nil && i < len(fnSym.ParamTypes()) {
				t := ctx.mapSymbolToGoType(fnSym.ParamTypes()[i])
				if t != "" {
					pt = t
				}
			}
			params = append(params, fmt.Sprintf("%s %s", goName(param.Name), pt))
			paramNames = append(paramNames, goName(param.Name))
		}
		retType := ""
		if fnSym != nil && !isNothingReturnType(fnSym.ReturnType()) {
			retType = ctx.mapSymbolToGoType(fnSym.ReturnType())
		}

		fnCtx := &transpileContext{
			analyzer:                  a,
			currentFuncName:           "",
			currentFunctionParams:     paramNames,
			currentFunctionReturnType: retType,
			currentFunction:           fnSym,
			hasTailCall:               false,
			usedModules:               ctx.usedModules,
			CurrentModulePath:         ctx.CurrentModulePath,
			CurrentSourceFile:         ctx.CurrentSourceFile,
			packageLevelCode:          ctx.packageLevelCode,
			genericContext:            ctx.genericContext,
			topLevelFileName:          ctx.topLevelFileName,
			inFunction:                true,
		}
		if fnSym != nil {
			fnCtx.currentFuncName = fnSym.Name
		}
		if ctx.currentFunctionBody != nil {
			fnCtx.currentFunctionBody = ctx.currentFunctionBody
		} else {
			fnCtx.currentFunctionBody = e.Body
		}
		if fnCtx.currentFuncName != "" {
			fnCtx.inLoop = functionBodyHasSelfTailCall(e.Body, fnCtx.currentFuncName)
		}

		body, err := transpileStatement(e.Body, fnCtx)
		if err != nil {
			return "", err
		}

		if fnCtx.hasTailCall {
			body = fmt.Sprintf("{\nfor %s\n}", body)
		}

		goFunc := fmt.Sprintf("func(%s)", strings.Join(params, ", "))

		isGeneric := fnSym != nil && len(fnSym.TypeParameters) > 0
		if isGeneric && !ctx.declared.isMaker {
			goFunc = fmt.Sprintf("func %s[%s](%s)", ctx.declared.name, ctx.declared.params, strings.Join(params, ", "))
		}

		if retType != "" {
			goFunc += " " + retType
		}

		if isGeneric && !ctx.declared.isMaker {
			ctx.packageLevelCode.WriteString(fmt.Sprintf("%s %s\n", goFunc, body))
			return "", nil
		}

		return fmt.Sprintf("%s %s", goFunc, body), nil
	default:
		// Fallback for unsupported expressions
		return fmt.Sprintf("UnsupportedExpr(%T)", expr), nil
	}
}

// streamPipeCounter generates collision-free variable names for the
// goroutine/channel plumbing emitted per stream pipeline expression. It is
// package-level (rather than carried on transpileContext) because nested
// transpileContexts built for function literals (see the *ast.FunctionLiteral
// case above) do not copy every context field into child contexts, so a
// context-carried counter could silently diverge across sibling closures.
var streamPipeCounter int

// transpileStreamPipeExpression generates a Go IIFE implementing a
// channel-based concurrency pipeline (generator -> N single-worker stages ->
// sink) for a |>>/?>> chain, following the classic "Concurrency in Go"
// pattern. Each stage is exactly one goroutine reading its in-channel in
// write order and writing to its out-channel, so ordering is preserved
// end-to-end without any fan-out/fan-in bookkeeping, while still letting item
// N move on to the next stage before item N+1 finishes the previous one.
func transpileStreamPipeExpression(e *ast.StreamPipeExpression, ctx *transpileContext) (string, error) {
	a := ctx.analyzer
	ctx.usedModules["async_panic_guard"] = true
	ctx.usedModules["sync"] = true

	// Flatten the nested chain (e.Left may itself be a *StreamPipeExpression)
	// into source-to-sink order.
	var stages []*ast.StreamPipeExpression
	for cur := e; ; {
		stages = append(stages, cur)
		next, ok := cur.Left.(*ast.StreamPipeExpression)
		if !ok {
			break
		}
		cur = next
	}
	for i, j := 0, len(stages)-1; i < j; i, j = i+1, j-1 {
		stages[i], stages[j] = stages[j], stages[i]
	}

	sourceExpr := stages[0].Left
	sourceStr, err := transpileExpressionInternal(sourceExpr, ctx, "", nil)
	if err != nil {
		return "", err
	}

	var elemSym symbol.Symbol
	if sourceSym, ok := a.GetSymbol(sourceExpr); ok {
		if arrSym, ok := sourceSym.(*symbol.ArraySymbol); ok {
			elemSym = arrSym.ElementSymbol()
		}
	}
	elemType := ctx.mapSymbolToGoType(elemSym)
	if elemType == "" {
		elemType = "any"
	}

	resultSym, _ := a.GetSymbol(e)
	resultGoType := ctx.mapSymbolToGoType(resultSym)
	if resultGoType == "" {
		resultGoType = "any"
	}

	id := streamPipeCounter
	streamPipeCounter++
	prefix := fmt.Sprintf("_stream%d", id)

	var buf bytes.Buffer
	buf.WriteString(fmt.Sprintf("func() %s {\n", resultGoType))
	buf.WriteString(fmt.Sprintf("%s_done := make(chan struct{})\n", prefix))
	buf.WriteString(fmt.Sprintf("defer close(%s_done)\n\n", prefix))

	buf.WriteString(fmt.Sprintf("%s_ch0 := make(chan %s)\n", prefix, elemType))
	buf.WriteString("go func() {\n")
	buf.WriteString(fmt.Sprintf("defer close(%s_ch0)\n", prefix))
	buf.WriteString("defer caja_catch_async_panic()\n")
	buf.WriteString(fmt.Sprintf("for _, v := range %s.Data {\n", sourceStr))
	buf.WriteString("select {\n")
	buf.WriteString(fmt.Sprintf("case %s_ch0 <- v:\n", prefix))
	buf.WriteString(fmt.Sprintf("case <-%s_done:\n", prefix))
	buf.WriteString("return\n")
	buf.WriteString("}\n}\n}()\n\n")

	prevCh := prefix + "_ch0"
	finalElemType := elemType
	for i, stage := range stages {
		var outElemSym symbol.Symbol
		if sym, ok := a.GetStreamStageType(stage); ok {
			outElemSym = sym
		}
		outElemType := ctx.mapSymbolToGoType(outElemSym)
		if outElemType == "" {
			outElemType = "any"
		}
		finalElemType = outElemType
		outCh := fmt.Sprintf("%s_ch%d", prefix, i+1)

		var stageBody bytes.Buffer
		if stage.Join != nil {
			if err := writeJoinStageBody(&stageBody, stage, ctx, prefix, i); err != nil {
				return "", err
			}
		} else {
			originalArg := stage.Call.Arguments[0]
			stage.Call.Arguments[0] = &ast.Identifier{Value: "v"}
			callExpr, err := transpileExpressionInternal(stage.Call, ctx, "", nil)
			stage.Call.Arguments[0] = originalArg
			if err != nil {
				return "", err
			}
			writeStageResult(&stageBody, stage, callExpr, ctx)
		}

		buf.WriteString(fmt.Sprintf("%s := make(chan %s)\n", outCh, outElemType))
		buf.WriteString("go func() {\n")
		buf.WriteString(fmt.Sprintf("defer close(%s)\n", outCh))
		buf.WriteString("defer caja_catch_async_panic()\n")
		buf.WriteString(fmt.Sprintf("for v := range %s {\n", prevCh))
		if stage.Safe {
			buf.WriteString("if v == nil {\ncontinue\n}\n")
		}
		buf.Write(stageBody.Bytes())
		buf.WriteString("select {\n")
		buf.WriteString(fmt.Sprintf("case %s <- out:\n", outCh))
		buf.WriteString(fmt.Sprintf("case <-%s_done:\n", prefix))
		buf.WriteString("return\n")
		buf.WriteString("}\n}\n}()\n\n")

		prevCh = outCh
	}

	buf.WriteString(fmt.Sprintf("%s_out := &cajaArray[%s]{}\n", prefix, finalElemType))
	buf.WriteString(fmt.Sprintf("for v := range %s {\n", prevCh))
	buf.WriteString(fmt.Sprintf("%s_out.Data = append(%s_out.Data, v)\n", prefix, prefix))
	buf.WriteString("}\n")
	buf.WriteString("caja_check_async_panic()\n")
	buf.WriteString(fmt.Sprintf("return %s_out\n", prefix))
	buf.WriteString("}()")

	return pinRangeToLine(buf.String(), ctx.CurrentSourceFile, e.Token.Line), nil
}

// writeJoinStageBody generates the per-item body of a fixed-size parallel
// join stage: each of stage.Join.Calls is invoked concurrently (one
// goroutine per call, joined via a sync.WaitGroup — not a worker pool, since
// the count is fixed and known at compile time), then stage.Call is invoked
// with the N results substituted into its reserved leading argument slots
// (see parseStreamPipeExpressionCommon's fusion logic and
// analyzeJoinStage), plus whatever extra curried arguments follow them.
func writeJoinStageBody(buf *bytes.Buffer, stage *ast.StreamPipeExpression, ctx *transpileContext, prefix string, stageIdx int) error {
	a := ctx.analyzer
	n := len(stage.Join.Calls)
	joinVarNames := make([]string, n)

	for j, joinCall := range stage.Join.Calls {
		joinVarNames[j] = fmt.Sprintf("%s_stage%d_join%d", prefix, stageIdx, j)

		var joinElemSym symbol.Symbol
		if sym, ok := a.GetSymbol(joinCall); ok {
			joinElemSym = sym
		}
		joinElemType := ctx.mapSymbolToGoType(joinElemSym)
		if joinElemType == "" {
			joinElemType = "any"
		}
		buf.WriteString(fmt.Sprintf("var %s %s\n", joinVarNames[j], joinElemType))
	}

	wgName := fmt.Sprintf("%s_stage%d_wg", prefix, stageIdx)
	buf.WriteString(fmt.Sprintf("var %s sync.WaitGroup\n", wgName))
	buf.WriteString(fmt.Sprintf("%s.Add(%d)\n", wgName, n))

	for j, joinCall := range stage.Join.Calls {
		originalArg := joinCall.Arguments[0]
		joinCall.Arguments[0] = &ast.Identifier{Value: "v"}
		callExpr, err := transpileExpressionInternal(joinCall, ctx, "", nil)
		joinCall.Arguments[0] = originalArg
		if err != nil {
			return err
		}
		buf.WriteString(fmt.Sprintf("go func() {\ndefer %s.Done()\ndefer caja_catch_async_panic()\n%s = %s\n}()\n", wgName, joinVarNames[j], callExpr))
	}
	buf.WriteString(fmt.Sprintf("%s.Wait()\n", wgName))

	for j, name := range joinVarNames {
		stage.Call.Arguments[j] = &ast.Identifier{Value: name}
	}
	callExpr, err := transpileExpressionInternal(stage.Call, ctx, "", nil)
	for j := range joinVarNames {
		stage.Call.Arguments[j] = nil
	}
	if err != nil {
		return err
	}
	writeStageResult(buf, stage, callExpr, ctx)

	return nil
}

// writeStageResult puts what a stage gives for an element in out. That is nil
// for a function that returns nothing.
func writeStageResult(buf *bytes.Buffer, stage *ast.StreamPipeExpression, callExpr string, ctx *transpileContext) {
	if sym, ok := ctx.analyzer.GetStreamStageType(stage); ok && isNothingReturnType(sym) {
		buf.WriteString(fmt.Sprintf("%s\nvar out any\n", callExpr))
		return
	}
	buf.WriteString(fmt.Sprintf("out := %s\n", callExpr))
}

// transpileAsyncExpression compiles `async <expr>` to an IIFE that starts a
// goroutine immediately (eager start) and returns a pointer to a shared
// asyncTask. Completion is signaled by closing the `done` channel rather
// than sending the value over it, because closing (unlike a single-value
// send) can be observed by any number of receives — required so that a
// binding can be awaited more than once (e.g. once inside a
// `await p1 & p2 & p3` barrier and again individually afterward). Go's
// memory model guarantees a receive that observes the close happens-after
// the write to `val` that preceded it, so no extra locking is needed.
func transpileAsyncExpression(node *ast.AsyncExpression, ctx *transpileContext) (string, error) {
	ctx.usedModules["async_task"] = true
	ctx.usedModules["async_panic_guard"] = true
	ctx.usedModules["sync"] = true

	// The task may start after the code below it has changed a variable, so it
	// gets copies that are made here.
	reads := taskReads(node.Right, ctx.analyzer)
	copies := make([]string, len(reads))
	names := map[*ast.Identifier]string{}
	for i, read := range reads {
		code, err := transpileExpression(read, ctx, "")
		if err != nil {
			return "", err
		}
		names[read] = fmt.Sprintf("_task_%d", i)
		copies[i] = fmt.Sprintf("%s := %s\n", names[read], maybeShareValue(read, code, ctx))
	}
	ctx.taskReads, ctx.usedTaskReads = names, map[*ast.Identifier]bool{}
	defer func() { ctx.taskReads, ctx.usedTaskReads = nil, nil }()

	rightExpr, err := transpileExpression(node.Right, ctx, "")
	if err != nil {
		return "", err
	}
	var setup strings.Builder
	for i, read := range reads {
		if ctx.usedTaskReads[read] {
			setup.WriteString(copies[i])
		}
	}

	// close(t.done) must be deferred (not a plain trailing statement) so a
	// panic in the task body still wakes up any unwrap/await waiting on it
	// instead of leaving them blocked forever; the recover-defer is
	// registered after it so the panic is recorded before that close fires.
	run := "t.val = " + rightExpr
	if isNothingCall(node.Right, ctx) {
		run = rightExpr
	}
	code := fmt.Sprintf(
		"func() *asyncTask {\n%st := &asyncTask{done: make(chan struct{})}\ngo func() {\ndefer close(t.done)\ndefer caja_catch_async_panic()\n%s\n}()\nreturn t\n}()",
		setup.String(), run,
	)
	return pinRangeToLine(code, ctx.CurrentSourceFile, node.Token.Line), nil
}

// taskReads returns the names in an expression that read a variable, except
// for the ones in functions inside of it.
func taskReads(root ast.Expression, a *analyzer.Analyzer) []*ast.Identifier {
	var reads []*ast.Identifier
	seen := map[ast.Node]bool{}
	var visit func(node ast.Node)
	children := func(node ast.Node) {
		for _, child := range ast.Children(node) {
			visit(child)
		}
	}
	visit = func(node ast.Node) {
		// The parser puts the input of a pipe in the call after it as well.
		if seen[node] {
			return
		}
		seen[node] = true
		switch n := node.(type) {
		case *ast.FunctionLiteral, *ast.GenericIdentifier:
			// A generic function is not a value in Go.
		case *ast.Identifier:
			if module := a.GetImportedModule(n); module != "" && builtinModules[module] {
				return
			}
			sym, ok := a.GetSymbol(n)
			if function, isFunction := sym.(*symbol.FunctionSymbol); ok && !(isFunction && len(function.TypeParameters) > 0) {
				reads = append(reads, n)
			}
		case *ast.PropertyExpression:
			switch sym, _ := a.GetSymbol(n.Object); sym.(type) {
			case *symbol.ModuleSymbol:
				return
			case *symbol.EnumSymbol:
				// The name of a member, not a field of a value.
				return
			}
			visit(n.Object)
		case *ast.IsExpression:
			visit(n.Left)
		case *ast.NamedArgument:
			visit(n.Value)
		case *ast.StructLiteral:
			for _, value := range n.Fields {
				visit(value)
			}
		case *ast.PrefixExpression:
			if n.Operator != "react" {
				children(n)
			}
		default:
			children(n)
		}
	}
	visit(root)
	slices.SortFunc(reads, func(x, y *ast.Identifier) int {
		return cmp.Or(cmp.Compare(x.Token.Line, y.Token.Line), cmp.Compare(x.Token.Column, y.Token.Column))
	})
	return reads
}

// transpileUnwrapExpression compiles `unwrap <expr>` to blocking on the
// task's completion signal and type-asserting the cached value back to its
// known element type. This is the only construct that extracts a value out
// of an async handle — `await` is a pure synchronization barrier and never
// does (see transpileAwaitStatement). Safe to call any number of times on
// the same task, since closing `done` is repeatable.
func transpileUnwrapExpression(node *ast.UnwrapExpression, ctx *transpileContext) (string, error) {
	ctx.usedModules["async_task"] = true
	ctx.usedModules["async_panic_guard"] = true
	ctx.usedModules["sync"] = true

	rightExpr, err := transpileExpressionInternal(node.Right, ctx, "", nil)
	if err != nil {
		return "", err
	}

	elemType := "any"
	if sym, ok := ctx.analyzer.GetSymbol(node); ok {
		if isNothingReturnType(sym) {
			code := fmt.Sprintf("func() {\n<-(%s).done\ncaja_check_async_panic()\n}()", rightExpr)
			return pinRangeToLine(code, ctx.CurrentSourceFile, node.Token.Line), nil
		}
		if t := ctx.mapSymbolToGoType(sym); t != "" {
			elemType = t
		}
	}

	// caja_check_async_panic runs before the type assertion: if the async
	// task's body panicked, .val is still its zero value, and asserting that
	// into elemType would panic again with a confusing generic "interface
	// conversion" error that masks the real one.
	code := fmt.Sprintf(
		"func() %s {\n<-(%s).done\ncaja_check_async_panic()\nreturn (%s).val.(%s)\n}()",
		elemType, rightExpr, rightExpr, elemType,
	)
	return pinRangeToLine(code, ctx.CurrentSourceFile, node.Token.Line), nil
}

// transpileAwaitStatement compiles the WaitGroup-style join barrier
// `await p1 & p2 & ... & pn` to sequential blocking waits on each task's
// completion signal, values discarded (this form produces no result — see
// ast.AwaitStatement). No sync.WaitGroup is needed: every async binding
// already started its own goroutine at creation (eager start), so the
// sequential waits achieve the same result.
func transpileAwaitStatement(node *ast.AwaitStatement, ctx *transpileContext) (string, error) {
	ctx.usedModules["async_task"] = true
	ctx.usedModules["async_panic_guard"] = true
	ctx.usedModules["sync"] = true

	var buf bytes.Buffer
	for i, p := range node.Pipelines {
		pExpr, err := transpileExpressionInternal(p, ctx, "", nil)
		if err != nil {
			return "", err
		}
		if i > 0 {
			buf.WriteString("\n")
		}
		buf.WriteString(fmt.Sprintf("<-(%s).done", pExpr))
	}
	// Checked once, after every pipeline in the barrier has signaled
	// completion (not per-pipeline) — must wait for all of them before
	// deciding whether to abort.
	buf.WriteString("\ncaja_check_async_panic()")
	return buf.String(), nil
}

// getOrderedModules returns the IDs of the modules p imports, directly or
// not, each one after the modules it imports itself. a is p's analyzer.
func getOrderedModules(p *ast.Program, a *analyzer.Analyzer) []string {
	asts := a.GlobalEnv().ModuleASTs
	analyzers := a.GlobalEnv().ModuleAnalyzers
	var ordered []string
	visited := make(map[string]bool)
	var visit func(prog *ast.Program, a *analyzer.Analyzer)
	visit = func(prog *ast.Program, a *analyzer.Analyzer) {
		for _, stmt := range prog.Statements {
			if imp, ok := stmt.(*ast.ImportStatement); ok {
				modPath := a.ImportedModuleID(imp)
				if asts[modPath] != nil && !visited[modPath] {
					visited[modPath] = true
					visit(asts[modPath], analyzers[modPath].(*analyzer.Analyzer))
					ordered = append(ordered, modPath)
				}
			}
		}
	}
	visit(p, a)
	return ordered
}

// formatNumberLiteral renders a Caja Number literal as Go source text that is
// unambiguously an untyped *float* constant, never an untyped int constant.
// Go decides a numeric literal's default kind purely syntactically (whether
// the text contains '.'/'e'/'E'), and %v alone drops the decimal point for
// whole numbers (5.0 -> "5"). That's harmless for a normal (non-generic)
// float64 parameter, since Go implicitly converts an untyped int constant to
// float64 there — but it breaks generic calls: Go infers a type parameter
// from an untyped int constant's *default* type (int), not from the
// call's surrounding context, so e.g. identity(5) against
// func identity[T comparable](x T) T infers T=int even though Caja's Number
// is always float64, producing generated Go that fails to compile.
func formatNumberLiteral(v float64) string {
	s := fmt.Sprintf("%v", v)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

func sanitizeIdentifier(path string) string {
	s := strings.ReplaceAll(path, "/", "_")
	s = strings.ReplaceAll(s, ".", "_")
	s = strings.ReplaceAll(s, "-", "_")
	s = strings.ReplaceAll(s, "@", "_") // scoped node_modules-style paths, e.g. "@caja/query"
	return s
}

// transpileCallWithArgs transpiles a call to fn (a Go expression string
// already resolved to callable form) applied to args. callee is the node whose
// symbol is the function called. It shares the per-argument logic used by every
// non-builtin call path: the generic function-call codegen and UFCS calls
// routed to a real module's function or a same-file top-level function.
func transpileCallWithArgs(fn string, call *ast.CallExpression, callee ast.Expression, args []ast.Expression, ctx *transpileContext) (string, error) {
	calleeSym, _ := ctx.analyzer.GetSymbol(callee)
	function, _ := calleeSym.(*symbol.FunctionSymbol)
	generic, isGeneric := ctx.analyzer.GetGenericCall(call)
	argStrs := make([]string, len(args))
	for i, arg := range args {
		target := parameterType(function, i)
		if isGeneric && i < len(generic.ParamTypes) {
			target = generic.ParamTypes[i]
		}
		argStr, err := transpileValue(arg, ctx, "", target)
		if err != nil {
			return "", err
		}
		argStrs[i] = nestNullable(argStr, parameterType(function, i), target, ctx)
	}
	if isGeneric {
		if inner := innerGenericOf(callee, ctx); (inner == nil || !inner.isMaker) && needsTypeArguments(call, generic) {
			fn = fmt.Sprintf("%s[%s]", fn, strings.Join(goTypes(generic.TypeArguments, ctx), ", "))
		}
		result, _ := ctx.analyzer.GetSymbol(call)
		return flattenNullable(fmt.Sprintf("%s(%s)", fn, strings.Join(argStrs, ", ")), generic.Function.ReturnType(), result, ctx), nil
	}
	return fmt.Sprintf("%s(%s)", fn, strings.Join(argStrs, ", ")), nil
}

// transpileUFCSCall transpiles a UFCS-matched call (receiver.fn(args...))
// to whatever the direct/qualified call form for the matched function
// already emits, with the receiver spliced in as argument 0:
//   - a builtin module's function (modulePath is a builtinModules key):
//     the same transpileBuiltinCall dispatcher a real array.push(...) call
//     uses.
//   - a real (non-builtin) module's function: the same
//     sanitizeIdentifier(modulePath)+"_"+name Go identifier the module's own
//     definition is transpiled under (see prefixIdentifier) and that a
//     direct qualified call to it already resolves to (see the
//     *ast.PropertyExpression case above). Note this uses the callee's own
//     module path, not ctx.CurrentModulePath (the caller's) — they only
//     coincide when the UFCS call is inside the same module that declares
//     the function.
//   - a same-file top-level function (modulePath == ""): named exactly
//     as its own `let` binding was, via the same prefixIdentifier(ctx, name)
//     the definition site used — including the case where ctx itself is
//     transpiling the entry script under a non-empty CurrentModulePath (the
//     entry script is transpiled like any other module), so a bare name is
//     NOT always correct here.
func transpileUFCSCall(modulePath string, call *ast.CallExpression, prop *ast.PropertyExpression, ctx *transpileContext) (string, error) {
	args := append([]ast.Expression{prop.Object}, call.Arguments...)
	if modulePath == "" {
		return transpileCallWithArgs(prefixIdentifier(ctx, prop.Property.Value), call, prop.Property, args, ctx)
	}
	if builtinModules[modulePath] {
		return transpileBuiltinCall(modulePath, prop.Property.Value, args, ctx)
	}
	return transpileCallWithArgs(sanitizeIdentifier(modulePath)+"_"+prop.Property.Value, call, prop.Property, args, ctx)
}

func prefixIdentifier(ctx *transpileContext, name string) string {
	if ctx.CurrentModulePath != "" {
		_, isGlobalVar := ctx.analyzer.GlobalScope()[name]
		_, isGlobalType := ctx.analyzer.GetGlobalType(name)
		if isGlobalVar || isGlobalType {
			return sanitizeIdentifier(ctx.CurrentModulePath) + "_" + name
		}
	}
	return goName(name)
}

// declaredName returns the name that a let or const statement declares, or nil.
func declaredName(statement ast.Statement) *ast.Identifier {
	switch s := statement.(type) {
	case *ast.LetStatement:
		return s.Name
	case *ast.ConstStatement:
		return s.Name
	}
	return nil
}
