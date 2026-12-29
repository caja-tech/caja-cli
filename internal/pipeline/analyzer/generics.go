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
			if expFn.Arity() != actFn.Arity() {
				return fmt.Errorf("arity mismatch")
			}
			for i, pType := range expFn.ParamTypes() {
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

// substituteTypes replaces all GenericSymbols in the target with their bound concrete types.
func substituteTypes(target symbol.Symbol, inferred map[string]symbol.Symbol) symbol.Symbol {
	if len(inferred) == 0 {
		return target
	}
	return substituteTypesWithVisited(target, inferred, make(map[symbol.Symbol]symbol.Symbol))
}

// GenericCall holds the types that a call gives to a generic function.
type GenericCall struct {
	Function      *symbol.FunctionSymbol // as it is declared
	TypeArguments []symbol.Symbol
	ParamTypes    []symbol.Symbol // with the type arguments in them
}

// GetGenericCall returns the types of a call to a generic function, or of the
// name of one with its type arguments.
func (a *Analyzer) GetGenericCall(expr ast.Expression) (GenericCall, bool) {
	types, ok := a.genericCalls[expr]
	return types, ok
}

func newGenericCall(function *symbol.FunctionSymbol, inferred map[string]symbol.Symbol) GenericCall {
	call := GenericCall{Function: function}
	for _, param := range function.TypeParameters {
		call.TypeArguments = append(call.TypeArguments, instantiate(symbol.NewGenericSymbol(param), function, inferred))
	}
	for _, param := range function.ParamTypes() {
		call.ParamTypes = append(call.ParamTypes, instantiate(param, function, inferred))
	}
	return call
}

// InferGenericCall returns the types that make a generic function one of the
// type wanted, or false if that type doesn't tell them all.
func InferGenericCall(function, wanted *symbol.FunctionSymbol) (GenericCall, bool) {
	inferred := make(map[string]symbol.Symbol)
	if err := inferTypes(function, wanted, inferred); err != nil || len(inferred) < len(function.TypeParameters) {
		return GenericCall{}, false
	}
	return newGenericCall(function, inferred), true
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
	a.genericCalls[n] = newGenericCall(function, types)
	return substituteTypes(function, types)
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
	return substituteTypes(part, all)
}

func substituteTypesWithVisited(target symbol.Symbol, inferred map[string]symbol.Symbol, visited map[symbol.Symbol]symbol.Symbol) symbol.Symbol {
	if target == nil {
		return nil
	}

	if cached, ok := visited[target]; ok {
		return cached
	}

	if gen, ok := target.(*symbol.GenericSymbol); ok {
		if concrete, exists := inferred[gen.Name]; exists {
			return concrete
		}
		// If not found, leave it as Any or as is
		return symbol.AnySymbol()
	}

	if arr, ok := target.(*symbol.ArraySymbol); ok {
		return symbol.NewArraySymbol(substituteTypesWithVisited(arr.ElementSymbol(), inferred, visited))
	}

	if m, ok := target.(*symbol.MapSymbol); ok {
		return symbol.NewMapSymbol(substituteTypesWithVisited(m.Key, inferred, visited), substituteTypesWithVisited(m.Value, inferred, visited))
	}

	if fn, ok := target.(*symbol.FunctionSymbol); ok {
		var newParams []symbol.Symbol
		for _, p := range fn.ParamTypes() {
			newParams = append(newParams, substituteTypesWithVisited(p, inferred, visited))
		}
		return symbol.NewFunctionSymbol("", fn.Name, fn.ParamNames, nil, fn.Arity(), newParams, substituteTypesWithVisited(fn.ReturnType(), inferred, visited))
	}

	if nullType, ok := target.(*symbol.NullableSymbol); ok {
		return &symbol.NullableSymbol{Underlying: substituteTypesWithVisited(nullType.Underlying, inferred, visited)}
	}

	if instance, ok := target.(*symbol.StructInstanceSymbol); ok {
		return symbol.NewStructInstanceSymbol(substituteTypesWithVisited(instance.Def, inferred, visited).(*symbol.StructDefSymbol))
	}

	if structDef, ok := target.(*symbol.StructDefSymbol); ok {
		if len(structDef.TypeParameters) == 0 && len(structDef.InstantiatedTypes) == 0 {
			return structDef
		}

		newStruct := &symbol.StructDefSymbol{
			Name:           structDef.Name,
			TypeParameters: nil, // fully instantiated
			Fields:         make(map[string]symbol.StructFieldSymbol),
			FilePath:       structDef.FilePath,
			Generic:        structDef.Generic,
		}
		visited[target] = newStruct
		for _, typeArg := range structDef.InstantiatedTypes {
			newStruct.InstantiatedTypes = append(newStruct.InstantiatedTypes, substituteTypesWithVisited(typeArg, inferred, visited))
		}
		if len(structDef.TypeParameters) > 0 {
			newStruct.Generic = structDef
			isItself := true
			for _, tp := range structDef.TypeParameters {
				if typeArg, exists := inferred[tp]; exists {
					newStruct.InstantiatedTypes = append(newStruct.InstantiatedTypes, typeArg)
					generic, isGeneric := typeArg.(*symbol.GenericSymbol)
					isItself = isItself && isGeneric && generic.Name == tp
				}
			}
			if isItself {
				// As in a field of the struct's own type, which is resolved
				// before the definition has all its fields.
				newStruct.Fields = structDef.Fields
				return newStruct
			}
		}

		for name, field := range structDef.Fields {
			newStruct.Fields[name] = symbol.StructFieldSymbol{
				Type:       substituteTypesWithVisited(field.Type, inferred, visited),
				IsConstant: field.IsConstant,
			}
		}
		return newStruct
	}

	return target
}
