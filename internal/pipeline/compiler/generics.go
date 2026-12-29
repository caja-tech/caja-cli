package compiler

import (
	"fmt"
	"slices"
	"strings"

	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"caja-cli/internal/pipeline/lexer"
)

// definition is the place where a name is declared.
type definition struct {
	token lexer.Token
	file  string
}

// genericFunction returns the type of a generic function, or nil if sym is
// something else.
func genericFunction(sym symbol.Symbol) *symbol.FunctionSymbol {
	if function, ok := sym.(*symbol.FunctionSymbol); ok && len(function.TypeParameters) > 0 {
		return function
	}
	return nil
}

// bindGenericFunction transpiles `let name = value` for a value that is a
// generic function. Go has no such values, only functions declared outside of
// any other. One that isn't at the top level in Caja gets a name of its own there.
func bindGenericFunction(name *ast.Identifier, value ast.Expression, function *symbol.FunctionSymbol, ctx *transpileContext) error {
	outer := ctx.genericName
	defer func() { ctx.genericName = outer }()
	ctx.genericName = prefixIdentifier(ctx, name.Value)
	if token, file, ok := ctx.analyzer.GetDefinition(name); ok && !isTopLevel(name, ctx.analyzer) {
		ctx.genericName = fmt.Sprintf("caja_generic_%d_%s", len(ctx.innerGenerics)+1, name.Value)
		ctx.innerGenerics[definition{token, file}] = ctx.genericName
	}

	if literal, ok := value.(*ast.FunctionLiteral); ok {
		if captured := capturedLocals(literal, ctx); len(captured) > 0 {
			return fmt.Errorf("line %d: the generic function '%s' can't use '%s', which is declared around it: pass it as a parameter",
				captured[0].Token.Line, name.Value, captured[0].Value)
		}
		_, err := transpileExpression(literal, ctx, "")
		return err
	}

	// Another name for a function that has one already.
	target, err := transpileExpression(value, ctx, "")
	if err != nil {
		return err
	}
	params := make([]string, len(function.ParamTypes()))
	args := make([]string, len(params))
	for i, typ := range function.ParamTypes() {
		args[i] = fmt.Sprintf("caja_arg%d", i+1)
		params[i] = args[i] + " " + ctx.mapSymbolToGoType(typ)
	}
	typeArgs := make([]string, len(function.TypeParameters))
	for i, param := range function.TypeParameters {
		typeArgs[i] = goName(param)
	}
	call := fmt.Sprintf("%s[%s](%s)", target, strings.Join(typeArgs, ", "), strings.Join(args, ", "))
	result := ""
	if !isNothingReturnType(function.ReturnType()) {
		result = ctx.mapSymbolToGoType(function.ReturnType())
		call = "return " + call
	}
	fmt.Fprintf(ctx.packageLevelCode, "func %s[%s](%s) %s {\n\t%s\n}\n",
		ctx.genericName, typeParameters(function), strings.Join(params, ", "), result, call)
	return nil
}

// typeParameters returns the type parameters of a generic function in Go.
func typeParameters(function *symbol.FunctionSymbol) string {
	params := make([]string, len(function.TypeParameters))
	for i, param := range function.TypeParameters {
		constraint := "comparable"
		if builtinModules[function.ModuleName] && !(function.ModuleName == "map" && param == "K") {
			constraint = "any"
		}
		params[i] = goName(param) + " " + constraint
	}
	return strings.Join(params, ", ")
}

// capturedLocals returns the uses inside a function of the variables declared
// around it, except for the ones of the top level.
func capturedLocals(function *ast.FunctionLiteral, ctx *transpileContext) []*ast.Identifier {
	var captured []*ast.Identifier
	seen := map[ast.Node]bool{}
	var visit func(node ast.Node)
	visit = func(node ast.Node) {
		if seen[node] {
			return
		}
		seen[node] = true
		if name, ok := node.(*ast.Identifier); ok && isOutside(name, function, ctx.analyzer) {
			token, file, _ := ctx.analyzer.GetDefinition(name)
			if _, isGeneric := ctx.innerGenerics[definition{token, file}]; !isGeneric {
				captured = append(captured, name)
			}
		}
		for _, child := range ast.Children(node) {
			visit(child)
		}
	}
	visit(function.Body)
	return captured
}

// isOutside reports whether name, which is used in function, is a variable
// declared around it but not at the top level.
func isOutside(name *ast.Identifier, function *ast.FunctionLiteral, a *analyzer.Analyzer) bool {
	token, file, ok := a.GetDefinition(name)
	if !ok || file != a.GlobalEnv().FileName || isTopLevel(name, a) {
		return false
	}
	start := function.Token
	return token.Line < start.Line || token.Line == start.Line && token.Column < start.Column
}

// isTopLevel reports whether name stands for something declared at the top
// level.
func isTopLevel(name *ast.Identifier, a *analyzer.Analyzer) bool {
	token, _, ok := a.GetDefinition(name)
	global, isGlobal := a.GlobalScope()[name.Value]
	return ok && isGlobal && global.DefinitionToken == token
}

// A `T?` in something generic is a *T in Go. Outside of it, where T is known,
// that may not be how a nullable T is written: nil fits in the pointer of a
// struct, so a `Point?` is a *Point and not a **Point. The functions below
// convert between the two.

func isNullableGeneric(sym symbol.Symbol) bool {
	nullable, ok := sym.(*symbol.NullableSymbol)
	if !ok {
		return false
	}
	_, ok = nullable.Underlying.(*symbol.GenericSymbol)
	return ok
}

// isNested reports whether something declared as a `T?` has a pointer more in
// Go than the type it has outside, actual.
func isNested(declared, actual symbol.Symbol, ctx *transpileContext) bool {
	if !isNullableGeneric(declared) {
		return false
	}
	nullable, ok := symbol.WithoutActive(actual).(*symbol.NullableSymbol)
	return ok && ctx.mapSymbolToGoType(nullable) == ctx.mapSymbolToGoType(nullable.Underlying)
}

// nestNullable converts code, a value of the type actual, to its form in
// something generic that declares it as declared.
func nestNullable(code string, declared, actual symbol.Symbol, ctx *transpileContext) string {
	if code == "nil" || !isNested(declared, actual, ctx) {
		return code
	}
	enableNullable(ctx)
	return fmt.Sprintf("cajaNest[%s](%s)", ctx.mapSymbolToGoType(actual), code)
}

// flattenNullable is the opposite of nestNullable.
func flattenNullable(code string, declared, actual symbol.Symbol, ctx *transpileContext) string {
	if !isNested(declared, actual, ctx) {
		return code
	}
	enableNullable(ctx)
	return fmt.Sprintf("cajaFlatten(%s)", code)
}

// makeNullable converts code, a value of the type given, to the nullable type
// wanted if Go writes that as a pointer to a plain value.
func makeNullable(code string, given, wanted symbol.Symbol, ctx *transpileContext) string {
	nullable, ok := wanted.(*symbol.NullableSymbol)
	if !ok || code == "nil" || given == nil {
		return code
	}
	given = symbol.WithoutActive(given)
	if _, ok := given.(*symbol.NullableSymbol); ok {
		return code
	}
	goType := ctx.mapSymbolToGoType(nullable.Underlying)
	if ctx.mapSymbolToGoType(given) != goType || ctx.mapSymbolToGoType(nullable) != "*"+goType {
		return code
	}
	enableNullable(ctx)
	return fmt.Sprintf("cajaSome[%s](%s)", goType, code)
}

// needValue returns code, the Go code of expr, for a place that needs the number,
// string or boolean itself. If the value can be nil, that place stops the
// program when it is.
func needValue(code string, expr ast.Expression, ctx *transpileContext) string {
	sym, ok := ctx.analyzer.GetSymbol(expr)
	if !ok {
		return code
	}
	sym = symbol.WithoutActive(sym)
	switch sym.Type() {
	case environment.NUMBER_OBJ, environment.STRING_OBJ, environment.BOOLEAN_OBJ:
	default:
		return code
	}
	if !strings.HasPrefix(ctx.mapSymbolToGoType(sym), "*") {
		return code
	}
	enableNullable(ctx)
	return fmt.Sprintf("cajaNeed(%s)", code)
}

func enableNullable(ctx *transpileContext) {
	ctx.usedModules["nullable"] = true
	ctx.usedModules["reflect"] = true
}

// genericFieldType returns the type of a field as the generic struct declares
// it, or nil if the struct isn't generic.
func genericFieldType(object symbol.Symbol, name string) symbol.Symbol {
	if def := symbol.StructDefinition(withoutNil(object)); def != nil && def.Generic != nil {
		return def.Generic.Fields[name].Type
	}
	return nil
}

func hasNestedNullable(object symbol.Symbol, name string, ctx *transpileContext) bool {
	if !isNested(genericFieldType(object, name), fieldType(object, name), ctx) {
		return false
	}
	enableNullable(ctx)
	return true
}

// needsTypeArguments reports whether Go has to be told the type arguments of a
// call, because it can't find them or would find others.
func needsTypeArguments(call *ast.CallExpression, generic analyzer.GenericCall, ctx *transpileContext) bool {
	if len(call.TypeArguments) > 0 {
		return true
	}
	params := generic.Function.ParamTypes()
	for i, param := range params {
		if i < len(generic.ParamTypes) && isNullableGeneric(param) {
			return true
		}
	}
	for _, name := range generic.Function.TypeParameters {
		if !slices.ContainsFunc(params, func(param symbol.Symbol) bool { return mentions(param, name) }) {
			return true
		}
	}
	return false
}

// mentions reports whether a type has the type parameter name in it.
func mentions(sym symbol.Symbol, name string) bool {
	has := func(part symbol.Symbol) bool { return mentions(part, name) }
	switch s := sym.(type) {
	case *symbol.GenericSymbol:
		return s.Name == name
	case *symbol.NullableSymbol:
		return has(s.Underlying)
	case *symbol.ArraySymbol:
		return has(s.ElementSymbol())
	case *symbol.MapSymbol:
		return has(s.Key) || has(s.Value)
	case *symbol.FunctionSymbol:
		return slices.ContainsFunc(s.ParamTypes(), has) || has(s.ReturnType())
	case *symbol.StructDefSymbol:
		return slices.ContainsFunc(s.InstantiatedTypes, has)
	case *symbol.StructInstanceSymbol:
		return has(s.Def)
	}
	return false
}
