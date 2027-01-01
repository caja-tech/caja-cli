package analyzer

import (
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"caja-cli/internal/pipeline/lexer"
	"fmt"
	"maps"
	"strings"
)

// resolveTypeArguments returns the types written for the type parameters of
// function, which must be as many.
func (a *Analyzer) resolveTypeArguments(token lexer.Token, function *symbol.FunctionSymbol, names []string) map[string]symbol.Symbol {
	types := make(map[string]symbol.Symbol)
	for i, name := range names {
		typeArg, ok := a.resolveTypeRef(token, name)
		if !ok {
			a.reportError(token, fmt.Sprintf("type error: cannot resolve type name for %s", name))
			typeArg = symbol.AnySymbol()
		}
		types[function.TypeParameters[i]] = typeArg
	}
	return types
}

// analyzeGenericIdentifier analyzes a generic function with its type arguments
// that isn't called, such as `same::<Number>`. It is a value like any other
// function.
func (a *Analyzer) analyzeGenericIdentifier(n *ast.GenericIdentifier) symbol.Symbol {
	sym := a.analyze(n.Identifier)
	function, ok := sym.(*symbol.FunctionSymbol)
	if !ok || len(function.TypeParameters) == 0 {
		if !ok && sym.Type() == environment.ANY_OBJ {
			return symbol.AnySymbol() // already reported
		}
		a.reportError(n.Token, fmt.Sprintf("type error: '%s' is not a generic function", n.Identifier.Value))
		return symbol.AnySymbol()
	}
	if len(n.TypeArguments) != len(function.TypeParameters) {
		a.reportError(n.Token, fmt.Sprintf("arity error: expected %d generic type arguments, got %d", len(function.TypeParameters), len(n.TypeArguments)))
		return symbol.AnySymbol()
	}
	types := a.resolveTypeArguments(n.Token, function, n.TypeArguments)
	return symbol.Substitute(function, types)
}

// instantiate replaces the type parameters of function in part, one of its own
// types. The ones that a call says nothing about become Any.
func instantiate(part symbol.Symbol, function *symbol.FunctionSymbol, inferred map[string]symbol.Symbol) symbol.Symbol {
	if len(function.TypeParameters) == 0 {
		return part
	}
	all := make(map[string]symbol.Symbol, len(function.TypeParameters))
	for _, param := range function.TypeParameters {
		all[param] = symbol.AnySymbol()
	}
	maps.Copy(all, inferred)
	return symbol.Substitute(part, all)
}

// inferFromPlace finds out what the type parameters that the arguments of a call
// say nothing about stand for, from the type that its place asks for.
func (a *Analyzer) inferFromPlace(n *ast.CallExpression, function *symbol.FunctionSymbol, inferred map[string]symbol.Symbol) {
	expected, result := a.expectedTypeOf(n), function.ReturnType()
	if expected == nil || result == nil {
		return
	}
	if nullable, ok := expected.(*symbol.NullableSymbol); ok {
		if _, isNullable := result.(*symbol.NullableSymbol); !isNullable {
			expected = nullable.Underlying
		}
	}
	// Whether the types fit together is checked where the result goes.
	types := maps.Clone(inferred)
	_ = symbol.Infer(result, expected, types)
	for name, typ := range types {
		if _, isKnown := inferred[name]; !isKnown && typ.Type() != environment.ANY_OBJ {
			inferred[name] = typ
		}
	}
}

// unknownIn returns a type parameter in the result of function that nothing
// says anything about, or "".
func unknownIn(function *symbol.FunctionSymbol, inferred map[string]symbol.Symbol) string {
	for _, name := range function.TypeParameters {
		if _, isKnown := inferred[name]; !isKnown && symbol.Mentions(function.ReturnType(), name) {
			return name
		}
	}
	return ""
}

func (a *Analyzer) reportUnknownType(n *ast.CallExpression, function *symbol.FunctionSymbol, name string) {
	types, callee := strings.Join(function.TypeParameters, ", "), n.Function.String()
	if property, ok := n.Function.(*ast.PropertyExpression); ok {
		callee = property.Object.String() + "." + property.Property.Value
	}
	a.reportError(n.Token, fmt.Sprintf("type error: nothing says what %s stands for in this call of '%s'. Suggestion: write the type, as in %s::<%s>(...), with a type like Number for %s",
		name, callee, callee, types, name))
}
