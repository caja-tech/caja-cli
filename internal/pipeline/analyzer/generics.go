package analyzer

import (
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"caja-cli/internal/pipeline/lexer"
	"fmt"
	"maps"
)

// inferTypes recursively walks the expected type and the actual type to resolve
// any GenericSymbols. It populates the inferred map.
func inferTypes(expected symbol.Symbol, actual symbol.Symbol, inferred map[string]symbol.Symbol) error {
	// If expected is a GenericSymbol, try to bind or verify it
	if gen, ok := expected.(*symbol.GenericSymbol); ok {
		if existing, exists := inferred[gen.Name]; exists {
			// If we already inferred this type, the new actual type must match it.
			// e.g. fn(T, T) called with (Number, String) would fail here.
			if _, isConstrained := existing.(*symbol.ConstraintSymbol); isConstrained && actual.Type() != environment.ANY_OBJ && actual.Equals(existing) {
				// A Positive and a Number are both Numbers.
				inferred[gen.Name] = actual
				return nil
			}
			if !existing.Equals(actual) {
				return fmt.Errorf("conflicting types for %s: %s and %s", gen.Name, existing.String(), actual.String())
			}
			return nil
		}
		// Bind new type
		inferred[gen.Name] = actual
		return nil
	}

	// If expected is an ArraySymbol
	if expArr, ok := expected.(*symbol.ArraySymbol); ok {
		if actArr, ok := actual.(*symbol.ArraySymbol); ok {
			return inferTypes(expArr.ElementSymbol(), actArr.ElementSymbol(), inferred)
		}
	}

	// If expected is a MapSymbol
	if expMap, ok := expected.(*symbol.MapSymbol); ok {
		if actMap, ok := actual.(*symbol.MapSymbol); ok {
			if err := inferTypes(expMap.Key, actMap.Key, inferred); err != nil {
				return err
			}
			return inferTypes(expMap.Value, actMap.Value, inferred)
		}
	}

	// If expected is a FunctionSymbol
	if expFn, ok := expected.(*symbol.FunctionSymbol); ok {
		if actFn, ok := actual.(*symbol.FunctionSymbol); ok {
			actFn = actFn.Opened()
			if expFn.Arity() != actFn.Arity() {
				return fmt.Errorf("arity mismatch")
			}
			for i, pType := range expFn.ParamTypes() {
				if gen, ok := pType.(*symbol.GenericSymbol); ok {
					if existing, ok := inferred[gen.Name]; ok && actFn.ParamTypes()[i].Equals(existing) {
						continue // it takes more than it has to
					}
				}
				if err := inferTypes(pType, actFn.ParamTypes()[i], inferred); err != nil {
					return err
				}
			}
			return inferTypes(expFn.ReturnType(), actFn.ReturnType(), inferred)
		}
	}

	// If expected is an instance of a generic struct
	if expStruct := symbol.StructDefinition(expected); expStruct != nil {
		actStruct := symbol.StructDefinition(actual)
		if actStruct != nil && actStruct.Name == expStruct.Name && len(actStruct.InstantiatedTypes) == len(expStruct.InstantiatedTypes) {
			for i, typeArg := range expStruct.InstantiatedTypes {
				if err := inferTypes(typeArg, actStruct.InstantiatedTypes[i], inferred); err != nil {
					return err
				}
			}
		}
	}

	// Basic types, Nullable, etc... just pass as they are if no generics inside.
	// A plain value can stand for a nullable one, but nil says nothing.
	if expNull, ok := expected.(*symbol.NullableSymbol); ok {
		if actNull, ok := actual.(*symbol.NullableSymbol); ok {
			return inferTypes(expNull.Underlying, actNull.Underlying, inferred)
		}
		if _, isNil := actual.(*symbol.NullSymbol); !isNil {
			return inferTypes(expNull.Underlying, actual, inferred)
		}
	}

	return nil
}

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
