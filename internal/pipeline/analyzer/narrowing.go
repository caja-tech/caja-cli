package analyzer

import (
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"fmt"
	"maps"
)

// A check for nil tells something about the code after it: in
// `if (coupon != nil) { ... }`, coupon is a Coupon and not a Coupon?. This
// file follows what is known at each point. It is only about variables, not
// about fields, and an assignment ends it. A function can only use a variable
// around it that never changes, so what is known where it is written stays
// true when it runs.

// present has the variables that can't be nil at this point, though their type
// says so. The value tells whether the variable can never change.
type present map[variable]bool

// learn adds the variables that aren't nil if the condition has this result.
func (a *Analyzer) learn(condition ast.Expression, result bool) {
	switch n := condition.(type) {
	case *ast.PrefixExpression:
		if n.Operator == "!" {
			a.learn(n.Right, !result)
		}
	case *ast.InfixExpression:
		switch {
		case n.Operator == "and" && result, n.Operator == "or" && !result:
			a.learn(n.Left, result)
			a.learn(n.Right, result)
		case n.Operator == "!=" && result, n.Operator == "==" && !result:
			if name := comparedWithNil(n); name != nil {
				a.setPresent(name.Value, true)
			}
		}
	}
}

// comparedWithNil returns the variable in `x == nil`, or nil if the comparison
// is another one.
func comparedWithNil(n *ast.InfixExpression) *ast.Identifier {
	left, right := n.Left, n.Right
	if _, isNil := left.(*ast.NilLiteral); isNil {
		left, right = right, left
	}
	name, isName := left.(*ast.Identifier)
	if _, isNil := right.(*ast.NilLiteral); !isNil || !isName {
		return nil
	}
	return name
}

// setPresent notes whether a variable that can be nil is known not to be.
func (a *Analyzer) setPresent(name string, isPresent bool) {
	entry, ok := a.findVarSymbolInScope(name)
	if !ok {
		return
	}
	key := variable{entry.DefinitionToken, name}
	if _, isNullable := entry.Sym.(*symbol.NullableSymbol); isNullable && isPresent {
		a.present[key] = entry.IsConstant
	} else {
		delete(a.present, key)
	}
}

// noteAssigned ends what was known about a variable. The new value may tell
// that it isn't nil either, unless the variable has a constraint: a value that
// doesn't meet it becomes nil.
func (a *Analyzer) noteAssigned(name string, variable, value symbol.Symbol) {
	a.assignments++
	isPresent := true
	switch value.Type() {
	case environment.ANY_OBJ, environment.GENERIC_OBJ, environment.NULL_OBJ:
		isPresent = false // a type parameter can stand for Number?, too
	}
	if _, isNullable := value.(*symbol.NullableSymbol); isNullable {
		isPresent = false
	}
	if nullable, ok := variable.(*symbol.NullableSymbol); ok {
		if _, isConstrained := nullable.Underlying.(*symbol.ConstraintSymbol); isConstrained {
			isPresent = false
		}
	}
	a.setPresent(name, isPresent)
}

// known returns the type of a variable at this point.
func (a *Analyzer) known(n *ast.Identifier, entry ScopeEntry) symbol.Symbol {
	nullable, isNullable := entry.Sym.(*symbol.NullableSymbol)
	if !isNullable {
		return entry.Sym
	}
	if _, isPresent := a.present[variable{entry.DefinitionToken, n.Value}]; !isPresent {
		return entry.Sym
	}
	a.checkedForNil[n] = true
	return nullable.Underlying
}

// IsCheckedForNil tells whether the type of n leaves out the nil that the
// variable's own type allows, because the program made sure of it.
func (a *Analyzer) IsCheckedForNil(n ast.Expression) bool {
	name, ok := n.(*ast.Identifier)
	return ok && a.checkedForNil[name]
}

// isCheckedAgain tells whether n compares a variable with nil that is known
// not to be nil.
func (a *Analyzer) isCheckedAgain(n *ast.InfixExpression) bool {
	name := comparedWithNil(n)
	return name != nil && a.checkedForNil[name]
}

// analyzeCondition analyzes a condition, and then what depends on its result.
// It returns the condition's type. A condition that assigns something itself
// tells nothing.
func (a *Analyzer) analyzeCondition(condition ast.Expression) (sym symbol.Symbol, learn func(result bool)) {
	before := a.assignments
	sym = a.analyze(condition)
	isKnown := a.assignments == before
	return sym, func(result bool) {
		if isKnown {
			a.learn(condition, result)
		}
	}
}

// analyzeRightSide analyzes b in `a and b`, which only runs if a is true, or
// in `a or b`, which only runs if a is false.
func (a *Analyzer) analyzeRightSide(right ast.Expression, runsIf bool, learn func(result bool)) symbol.Symbol {
	skipped := maps.Clone(a.present)
	learn(runsIf)
	sym := a.analyze(right)
	a.present = inBoth(skipped, a.present)
	return sym
}

func inBoth(one, other present) present {
	both := present{}
	for name, isConstant := range one {
		if _, ok := other[name]; ok {
			both[name] = isConstant
		}
	}
	return both
}

// onlyConstants leaves out the variables that can change, for an expression
// that also runs again later.
func (p present) onlyConstants() present {
	constants := maps.Clone(p)
	maps.DeleteFunc(constants, func(_ variable, isConstant bool) bool { return !isConstant })
	return constants
}

// checkForNil suggests how to use something in a value that can be nil.
func checkForNil(value ast.Expression) string {
	if _, isName := value.(*ast.Identifier); isName {
		return fmt.Sprintf("check it first, as in 'if (%s != nil)'", value)
	}
	return "copy it into a variable and check that first"
}
