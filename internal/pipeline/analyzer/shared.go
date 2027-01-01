package analyzer

import (
	"fmt"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"caja-cli/internal/pipeline/lexer"
)

// reportSharedUse reports an expression that is a shared value where the program
// can't have one. Nothing can hold it but a constant of the program, so
// everybody who reads or changes it names it.
func (a *Analyzer) reportSharedUse(node ast.Node, sym symbol.Symbol) bool {
	expression, ok := node.(ast.Expression)
	if _, isShared := sym.(*symbol.SharedSymbol); !ok || !isShared || expression == a.sharedPlace {
		return false
	}
	if call, isCall := expression.(*ast.CallExpression); isCall {
		a.reportError(call.Token, "semantic error: shared.new only gives the value of a constant at the top level. Suggestion: write it as in const visits = shared.new(0)")
		return true
	}
	a.reportError(nameToken(expression), fmt.Sprintf(
		"semantic error: '%s' is a shared value, so only shared.read and shared.update can use it. Suggestion: write shared.read(%s) for its value", expression, expression))
	return true
}

// nameToken returns the token of the name that an expression ends with.
func nameToken(n ast.Expression) lexer.Token {
	switch n := n.(type) {
	case *ast.Identifier:
		return n.Token
	case *ast.PropertyExpression:
		return n.Property.Token
	}
	return lexer.Token{}
}

// allowNewShared lets the value of a constant be a shared one.
func (a *Analyzer) allowNewShared(value ast.Expression) {
	if _, isCall := value.(*ast.CallExpression); isCall && len(a.scopes) == 1 {
		a.sharedPlace = value
	}
}

// analyzeNewShared checks shared.new(value).
func (a *Analyzer) analyzeNewShared(n *ast.CallExpression) symbol.Symbol {
	if len(n.Arguments) != 1 {
		a.reportError(n.Token, fmt.Sprintf("arity error: expected 1 arguments for 'new', got %d", len(n.Arguments)))
		return symbol.AnySymbol()
	}
	place := a.sharedPlace
	defer func() { a.sharedPlace = place }()
	var typ symbol.Symbol
	switch len(n.TypeArguments) {
	case 0:
		typ = a.analyze(n.Arguments[0])
	case 1:
		wanted, ok := a.resolveTypeRef(n.Token, n.TypeArguments[0])
		if !ok {
			a.reportError(n.Token, fmt.Sprintf("type error: cannot resolve type name for %s", n.TypeArguments[0]))
			return symbol.AnySymbol()
		}
		given := a.analyzeExpecting(n.Arguments[0], wanted)
		if isEmptyLiteral(n.Arguments[0]) {
			given = a.typeEmptyLiteral(n.Arguments[0], wanted)
		}
		if !wanted.Equals(given) {
			a.reportError(n.Token, fmt.Sprintf("type error: cannot assign %s to %s", given, wanted))
		}
		typ = wanted
	default:
		a.reportError(n.Token, fmt.Sprintf("arity error: expected 1 generic type arguments, got %d", len(n.TypeArguments)))
		return symbol.AnySymbol()
	}
	if found := symbol.NotShareable(typ); found != nil {
		if found.Type() == environment.ANY_OBJ || found.Type() == environment.NULL_OBJ {
			a.reportError(n.Token, fmt.Sprintf("type error: the type of a shared value has to be known, but this is %s. Suggestion: write the type as in shared.new::<[Number]>([])", typ))
		} else {
			a.reportError(n.Token, fmt.Sprintf("type error: a shared value can only be data, and %s isn't", found))
		}
		return symbol.AnySymbol()
	}
	return &symbol.SharedSymbol{Value: typ}
}

// analyzeSharedArgument checks the first argument of shared.read and
// shared.update, and returns the type of its value.
func (a *Analyzer) analyzeSharedArgument(function string, n *ast.CallExpression) (symbol.Symbol, bool) {
	place := a.sharedPlace
	a.sharedPlace = n.Arguments[0]
	given := a.analyze(n.Arguments[0])
	a.sharedPlace = place
	if shared, ok := given.(*symbol.SharedSymbol); ok {
		return shared.Value, true
	}
	if given.Type() != environment.ANY_OBJ {
		a.reportError(n.Token, fmt.Sprintf("type error: first argument to '%s' must be a shared value, got %s", function, given))
	} else if !a.HasErrors() {
		a.reportError(n.Token, fmt.Sprintf("type error: first argument to '%s' must be a constant with a shared value", function))
	}
	return symbol.AnySymbol(), false
}

// analyzeReadShared checks shared.read(shared).
func (a *Analyzer) analyzeReadShared(n *ast.CallExpression) symbol.Symbol {
	if len(n.Arguments) != 1 {
		a.reportError(n.Token, fmt.Sprintf("arity error: expected 1 arguments for 'read', got %d", len(n.Arguments)))
		return symbol.AnySymbol()
	}
	value, _ := a.analyzeSharedArgument("read", n)
	return value
}

// analyzeUpdateShared checks shared.update(shared, change). That the function
// only computes is checked in il/shared.go, which knows the effects.
func (a *Analyzer) analyzeUpdateShared(n *ast.CallExpression) symbol.Symbol {
	if len(n.Arguments) != 2 {
		a.reportError(n.Token, fmt.Sprintf("arity error: expected 2 arguments for 'update', got %d", len(n.Arguments)))
		return symbol.AnySymbol()
	}
	value, ok := a.analyzeSharedArgument("update", n)
	if !ok {
		a.analyze(n.Arguments[1])
		return symbol.AnySymbol()
	}
	wanted := symbol.SharedChange(value)
	given := a.analyzeExpecting(n.Arguments[1], wanted)
	if function, ok := given.(*symbol.FunctionSymbol); !ok || len(function.TypeParameters) == 0 && !wanted.Equals(given) {
		a.reportError(n.Token, fmt.Sprintf("type error: second argument to 'update' must be %s, got %s", wanted, given))
	}
	return value
}
