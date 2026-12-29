package compiler

import (
	"fmt"
	"maps"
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

// genericContext is what is known about the generic functions around some code.
type genericContext struct {
	// inner holds the generic functions that aren't at the top level in Caja.
	inner map[definition]*innerGeneric
	// keys holds which type parameters of a function are the keys of a map,
	// the only ones that Go has to know how to compare.
	keys map[*symbol.FunctionSymbol]map[string]bool
	// typeParams are the ones in scope.
	typeParams []typeParam
	// captured holds how to write the variables that a maker was given.
	captured map[definition]string
	// declared is the function whose declaration is being transpiled.
	declared *innerGeneric
}

func newGenericContext() genericContext {
	return genericContext{
		inner: map[definition]*innerGeneric{},
		keys:  map[*symbol.FunctionSymbol]map[string]bool{},
	}
}

type typeParam struct{ name, constraint string }

func (p typeParam) String() string { return goName(p.name) + " " + p.constraint }

// innerGeneric is a generic function in Go. All of them are declared outside of
// main, where they can't see the variables or the type parameters that one
// inside another function has around it in Caja. Such a function gets a maker:
//
//	func caja_generic_1_plus[T any](k *float64) func(v T) float64
//
// which returns the function itself, given those.
type innerGeneric struct {
	name     string
	params   string
	isMaker  bool
	captures []genericCapture
	outer    []typeParam // after the function's own
}

// genericCapture is a variable that is given to a maker.
type genericCapture struct {
	variable *ast.Identifier
	name     string // of a Go variable for it, both around the function and in it
	goType   string
}

func innerGenericOf(expr ast.Expression, ctx *transpileContext) *innerGeneric {
	name, ok := expr.(*ast.Identifier)
	if !ok {
		return nil
	}
	token, file, ok := ctx.analyzer.GetDefinition(name)
	if !ok {
		return nil
	}
	return ctx.inner[definition{token, file}]
}

// bindGenericFunction transpiles `let name = value` for a value that is a
// generic function, which Go only has as a function declared outside of any
// other. It returns what has to be done in the place of the statement.
func bindGenericFunction(name *ast.Identifier, value ast.Expression, function *symbol.FunctionSymbol, ctx *transpileContext) (string, error) {
	around := ctx.genericContext
	defer func() { ctx.genericContext = around }()

	generic := &innerGeneric{name: prefixIdentifier(ctx, name.Value)}
	if token, file, ok := ctx.analyzer.GetDefinition(name); ok && !isTopLevel(name, ctx.analyzer) {
		if other := innerGenericOf(value, ctx); other != nil {
			ctx.inner[definition{token, file}] = other
			return "", nil
		}
		generic.name = fmt.Sprintf("caja_generic_%d_%s", len(ctx.inner)+1, name.Value)
		ctx.inner[definition{token, file}] = generic
	}
	ctx.declared = generic

	literal, ok := value.(*ast.FunctionLiteral)
	if !ok {
		generic.params = typeParameters(function, ctx)
		return "", renameGenericFunction(generic, value, function, ctx)
	}

	ctx.keys[function] = keyParameters(function, literal, ctx)
	generic.params = typeParameters(function, ctx)
	var own []typeParam
	for _, param := range function.TypeParameters {
		own = append(own, typeParam{param, typeConstraint(function, param, ctx)})
	}
	setup, err := capture(generic, name, function, literal, ctx)
	if err != nil {
		return "", err
	}
	ctx.typeParams = append(own, generic.outer...)
	code, err := transpileExpression(literal, ctx, "")
	if err != nil || !generic.isMaker {
		return "", err
	}

	params := make([]string, len(generic.captures))
	for i, captured := range generic.captures {
		params[i] = captured.name + " " + captured.goType
	}
	typeParams := generic.params
	for _, param := range generic.outer {
		typeParams += ", " + param.String()
	}
	result, _, _ := strings.Cut(code, " {\n")
	fmt.Fprintf(ctx.packageLevelCode, "func %s[%s](%s) %s {\n\treturn %s\n}\n",
		generic.name, typeParams, strings.Join(params, ", "), result, code)
	return setup, nil
}

// capture finds out what a generic function uses of the code around it, and
// returns the code that prepares it for the maker.
func capture(generic *innerGeneric, name *ast.Identifier, function *symbol.FunctionSymbol, literal *ast.FunctionLiteral, ctx *transpileContext) (string, error) {
	variables, others := capturedLocals(literal, ctx)
	written := writtenVariables(ctx)
	unknown := ctx.currentFunctionBody == nil

	inside := map[definition]string{}
	maps.Copy(inside, ctx.captured)
	var setup strings.Builder
	var types []symbol.Symbol
	for _, variable := range variables {
		token, file, _ := ctx.analyzer.GetDefinition(variable)
		place := definition{token, file}
		if _, isDone := inside[place]; isDone && ctx.captured[place] != inside[place] {
			continue
		}
		sym, _ := ctx.analyzer.GetSymbol(variable)
		types = append(types, sym)
		captured := genericCapture{variable, fmt.Sprintf("%s_%s", generic.name, variable.Value), ctx.mapSymbolToGoType(sym)}
		code := resolveIdentifierGoName(variable, ctx)
		inside[place] = captured.name
		if unknown || written[place] {
			captured.goType = "*" + captured.goType
			code = "&" + code
			inside[place] = "(*" + captured.name + ")"
		}
		fmt.Fprintf(&setup, "%s := %s\n_ = %s\n", captured.name, code, captured.name)
		generic.captures = append(generic.captures, captured)
	}
	outer := slices.Clone(ctx.typeParams)
	for _, other := range others {
		if other == generic {
			continue
		}
		for _, captured := range other.captures {
			if !slices.ContainsFunc(generic.captures, func(c genericCapture) bool { return c.name == captured.name }) {
				generic.captures = append(generic.captures, captured)
			}
			sym, _ := ctx.analyzer.GetSymbol(captured.variable)
			types = append(types, sym)
		}
		for _, param := range other.outer {
			types = append(types, symbol.NewGenericSymbol(param.name))
		}
	}
	for _, param := range outer {
		if !slices.Contains(function.TypeParameters, param.name) {
			generic.outer = append(generic.outer, param)
			continue
		}
		if slices.ContainsFunc(types, func(sym symbol.Symbol) bool { return mentions(symbol.WithoutActive(sym), param.name) }) {
			return "", fmt.Errorf("line %d: the type parameter '%s' of '%s' has the name of one around it that '%s' uses as well: give it another name",
				name.Token.Line, param.name, name.Value, name.Value)
		}
	}
	generic.isMaker = len(generic.captures) > 0 || len(generic.outer) > 0
	ctx.captured = inside
	return setup.String(), nil
}

// renameGenericFunction declares generic as another name for the function
// value.
func renameGenericFunction(generic *innerGeneric, value ast.Expression, function *symbol.FunctionSymbol, ctx *transpileContext) error {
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
		generic.name, generic.params, strings.Join(params, ", "), result, call)
	return nil
}

// makeFunction returns the Go code for a function that has a maker.
func (g *innerGeneric) makeFunction(typeArguments []symbol.Symbol, ctx *transpileContext) string {
	typeArgs := goTypes(typeArguments, ctx)
	for _, param := range g.outer {
		typeArgs = append(typeArgs, goName(param.name))
	}
	args := make([]string, len(g.captures))
	for i, captured := range g.captures {
		args[i] = captured.name
	}
	return fmt.Sprintf("%s[%s](%s)", g.name, strings.Join(typeArgs, ", "), strings.Join(args, ", "))
}

// makeFunctionFor returns the Go code for a generic function with a maker that
// is used as a value of the type target.
func makeFunctionFor(name *ast.Identifier, generic *innerGeneric, target symbol.Symbol, ctx *transpileContext) (string, error) {
	sym, _ := ctx.analyzer.GetSymbol(name)
	if wanted, ok := withoutNil(target).(*symbol.FunctionSymbol); ok && genericFunction(sym) != nil {
		if types, ok := analyzer.InferGenericCall(genericFunction(sym), wanted); ok {
			return generic.makeFunction(types.TypeArguments, ctx), nil
		}
	}
	return "", fmt.Errorf("line %d: nothing tells the types of the generic function '%s' here: write them, as in %s::<Number>",
		name.Token.Line, name.Value, name.Value)
}

// transpileCallee returns the Go code of the function that a call calls.
func transpileCallee(call *ast.CallExpression, ctx *transpileContext) (string, error) {
	if generic := innerGenericOf(call.Function, ctx); generic != nil && generic.isMaker {
		if types, ok := ctx.analyzer.GetGenericCall(call); ok {
			return generic.makeFunction(types.TypeArguments, ctx), nil
		}
	}
	return transpileExpression(call.Function, ctx, "")
}

// transpileGenericIdentifier transpiles a generic function with its type
// arguments that isn't called.
func transpileGenericIdentifier(e *ast.GenericIdentifier, ctx *transpileContext) (string, error) {
	types, ok := ctx.analyzer.GetGenericCall(e)
	if !ok {
		return "", fmt.Errorf("line %d: '%s' is not a generic function", e.Token.Line, e.Identifier.Value)
	}
	var function string
	if generic := innerGenericOf(e.Identifier, ctx); generic != nil && generic.isMaker {
		function = generic.makeFunction(types.TypeArguments, ctx)
	} else {
		name, err := transpileExpression(e.Identifier, ctx, "")
		if err != nil {
			return "", err
		}
		function = fmt.Sprintf("%s[%s]", name, strings.Join(goTypes(types.TypeArguments, ctx), ", "))
	}

	sym, _ := ctx.analyzer.GetSymbol(e)
	own, ok := sym.(*symbol.FunctionSymbol)
	if !ok {
		return function, nil
	}
	declared := types.Function
	isDifferent := isNested(declared.ReturnType(), own.ReturnType(), ctx)
	params := make([]string, len(types.ParamTypes))
	args := make([]string, len(params))
	for i, param := range types.ParamTypes {
		arg := fmt.Sprintf("caja_arg%d", i+1)
		params[i] = arg + " " + ctx.mapSymbolToGoType(param)
		args[i] = nestNullable(arg, declared.ParamTypes()[i], param, ctx)
		isDifferent = isDifferent || args[i] != arg
	}
	if !isDifferent {
		return function, nil
	}
	call := fmt.Sprintf("%s(%s)", function, strings.Join(args, ", "))
	result := ""
	if !isNothingReturnType(own.ReturnType()) {
		result = ctx.mapSymbolToGoType(own.ReturnType())
		call = "return " + flattenNullable(call, declared.ReturnType(), own.ReturnType(), ctx)
	}
	return fmt.Sprintf("func(%s) %s { %s }", strings.Join(params, ", "), result, call), nil
}

func goTypes(types []symbol.Symbol, ctx *transpileContext) []string {
	names := make([]string, len(types))
	for i, typ := range types {
		names[i] = ctx.mapSymbolToGoType(typ)
	}
	return names
}

// typeParameters returns the type parameters of a generic function in Go.
func typeParameters(function *symbol.FunctionSymbol, ctx *transpileContext) string {
	params := make([]string, len(function.TypeParameters))
	for i, param := range function.TypeParameters {
		params[i] = typeParam{param, typeConstraint(function, param, ctx)}.String()
	}
	return strings.Join(params, ", ")
}

// typeConstraint returns what Go has to know about a type parameter.
func typeConstraint(function *symbol.FunctionSymbol, param string, ctx *transpileContext) string {
	isKey := function.ModuleName == "map" && param == "K"
	if !builtinModules[function.ModuleName] {
		keys, isKnown := ctx.keys[function]
		isKey = keys[param] || !isKnown
	}
	if isKey {
		return "comparable"
	}
	return "any"
}

// keyParameters returns the type parameters of function that are the keys of a
// map in it or in a function that it calls.
func keyParameters(function *symbol.FunctionSymbol, literal *ast.FunctionLiteral, ctx *transpileContext) map[string]bool {
	keys := map[string]bool{}
	note := func(isKey func(param string) bool) {
		for _, param := range function.TypeParameters {
			keys[param] = keys[param] || isKey(param)
		}
	}
	note(func(param string) bool { return isKeyIn(function, param, nil) })
	seen := map[ast.Node]bool{}
	var visit func(node ast.Node)
	visit = func(node ast.Node) {
		if seen[node] {
			return
		}
		seen[node] = true
		if sym, ok := ctx.analyzer.GetSymbol(node); ok {
			note(func(param string) bool { return isKeyIn(sym, param, nil) })
		}
		if expr, ok := node.(ast.Expression); ok {
			call, _ := ctx.analyzer.GetGenericCall(expr)
			for i, typeArg := range call.TypeArguments {
				if call.Function != function && typeConstraint(call.Function, call.Function.TypeParameters[i], ctx) == "comparable" {
					note(func(param string) bool { return mentions(typeArg, param) })
				}
			}
		}
		for _, child := range ast.Children(node) {
			visit(child)
		}
	}
	visit(literal.Body)
	return keys
}

// isKeyIn reports whether the type parameter name is in the key of a map that
// is a part of the type sym. structs are the ones being looked into.
func isKeyIn(sym symbol.Symbol, name string, structs []*symbol.StructDefSymbol) bool {
	has := func(part symbol.Symbol) bool { return isKeyIn(part, name, structs) }
	switch s := sym.(type) {
	case *symbol.NullableSymbol:
		return has(s.Underlying)
	case *symbol.ActiveSymbol:
		return has(s.Underlying)
	case *symbol.AsyncSymbol:
		return has(s.Underlying)
	case *symbol.ArraySymbol:
		return has(s.ElementSymbol())
	case *symbol.MapSymbol:
		return mentions(s.Key, name) || has(s.Value)
	case *symbol.FunctionSymbol:
		return slices.ContainsFunc(s.ParamTypes(), has) || has(s.ReturnType())
	}
	def := symbol.StructDefinition(sym)
	if def == nil || def.Generic == nil {
		return false
	}
	for i, typeArg := range def.InstantiatedTypes {
		if has(typeArg) || mentions(typeArg, name) && isKeyOfStruct(def.Generic, def.Generic.TypeParameters[i], structs) {
			return true
		}
	}
	return false
}

// isKeyOfStruct reports whether a type parameter of a generic struct is in the
// key of a map in its fields.
func isKeyOfStruct(def *symbol.StructDefSymbol, param string, structs []*symbol.StructDefSymbol) bool {
	if def == nil || slices.Contains(structs, def) {
		return false
	}
	structs = append(structs, def)
	for _, field := range def.Fields {
		if isKeyIn(field.Type, param, structs) {
			return true
		}
	}
	return false
}

// capturedLocals returns the uses inside a function of the variables declared
// around it, except for the ones of the top level. Generic functions around it
// come apart, because they aren't variables in Go.
func capturedLocals(function *ast.FunctionLiteral, ctx *transpileContext) (variables []*ast.Identifier, generics []*innerGeneric) {
	seen := map[ast.Node]bool{}
	var visit func(node ast.Node)
	visit = func(node ast.Node) {
		if seen[node] {
			return
		}
		seen[node] = true
		if name, ok := node.(*ast.Identifier); ok && isOutside(name, function, ctx.analyzer) {
			if generic := innerGenericOf(name, ctx); generic != nil {
				generics = append(generics, generic)
			} else {
				variables = append(variables, name)
			}
		}
		for _, child := range ast.Children(node) {
			visit(child)
		}
	}
	visit(function.Body)
	return variables, generics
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
func needsTypeArguments(call *ast.CallExpression, generic analyzer.GenericCall) bool {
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
