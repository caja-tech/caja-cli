package compiler

import (
	"fmt"
	"strings"

	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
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
