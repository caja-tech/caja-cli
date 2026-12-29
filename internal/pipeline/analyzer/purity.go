package analyzer

import (
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"caja-cli/internal/pipeline/lexer"
	"fmt"
)

// A function gives the same result for the same arguments, so it can only use
// what is around it if that never changes. A change may come after the function
// that it affects, which is why both are collected first and compared at the end.

// variable is where a variable is declared. All the parameters of a function
// have the token of the function, so the name is needed too.
type variable struct {
	declaration lexer.Token
	name        string
}

// capture is the use of a variable in a function inside of its scope.
type capture struct {
	variable
	use lexer.Token
}

// change is what gives a variable, or something in it, another value.
type change struct {
	token lexer.Token
	verb  string
}

// moved is the verb of a change by `move`, the only one that a function can
// make to a variable around it.
const moved = "moved"

// noteCapture records that the name n, which stands for entry, is used here.
func (a *Analyzer) noteCapture(n *ast.Identifier, entry ScopeEntry) {
	if entry.FunctionDepth >= a.functionDepth || entry.IsConstant {
		return
	}
	if entry.FunctionDepth == 0 && entry.Sym.Type() != environment.FUNCTION_OBJ {
		return // analyzeIdentifier reports every such variable
	}
	if _, isActive := entry.Sym.(*symbol.ActiveSymbol); isActive {
		a.reportError(n.Token, fmt.Sprintf("semantic error: pure functions cannot capture the active variable '%s'. Suggestion: pass it as a parameter", n.Value))
		return
	}
	a.captures = append(a.captures, capture{variable{entry.DefinitionToken, n.Value}, n.Token})
}

// noteChange records that the variable that path starts at changes.
func (a *Analyzer) noteChange(path ast.Expression, token lexer.Token, verb string) {
	switch n := path.(type) {
	case *ast.PropertyExpression:
		a.noteChange(n.Object, token, verb)
	case *ast.IndexExpression:
		a.noteChange(n.Left, token, verb)
	case *ast.Identifier:
		entry, ok := a.findVarSymbolInScope(n.Value)
		if !ok || verb != moved && entry.FunctionDepth < a.functionDepth {
			return // enforcePurity reports the second
		}
		changed := variable{entry.DefinitionToken, n.Value}
		if _, isKnown := a.changes[changed]; !isKnown {
			a.changes[changed] = change{token, verb}
		}
	}
}

// reportChangingCaptures reports the functions that use a variable around them
// that changes.
func (a *Analyzer) reportChangingCaptures() {
	reported := map[capture]bool{}
	for _, captured := range a.captures {
		change, isChanged := a.changes[captured.variable]
		if !isChanged || reported[captured] {
			continue
		}
		reported[captured] = true
		a.reportError(captured.use, fmt.Sprintf(
			"semantic error: pure functions cannot capture '%s', because it is %s on line %d. Suggestion: pass it as a parameter, or copy it into a const first",
			captured.name, change.verb, change.token.Line))
	}
}
