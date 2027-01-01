package symbol

// Substitute returns target with the types in inferred instead of its type
// parameters. The ones that have none there become Any.
func Substitute(target Symbol, inferred map[string]Symbol) Symbol {
	if len(inferred) == 0 {
		return target
	}
	return substitute(target, inferred, make(map[Symbol]Symbol))
}

// Opened returns a generic function as one for any types, for a use of it that
// doesn't say yet what its type parameters stand for.
func (fs *FunctionSymbol) Opened() *FunctionSymbol {
	if len(fs.TypeParameters) == 0 {
		return fs
	}
	types := make(map[string]Symbol, len(fs.TypeParameters))
	for _, name := range fs.TypeParameters {
		types[name] = AnySymbol()
	}
	return Substitute(fs, types).(*FunctionSymbol)
}

func substitute(target Symbol, inferred map[string]Symbol, visited map[Symbol]Symbol) Symbol {
	if target == nil {
		return nil
	}

	if cached, ok := visited[target]; ok {
		return cached
	}

	if gen, ok := target.(*GenericSymbol); ok {
		if concrete, exists := inferred[gen.Name]; exists {
			return concrete
		}
		// If not found, leave it as Any or as is
		return AnySymbol()
	}

	if arr, ok := target.(*ArraySymbol); ok {
		return NewArraySymbol(substitute(arr.ElementSymbol(), inferred, visited))
	}

	if m, ok := target.(*MapSymbol); ok {
		return NewMapSymbol(substitute(m.Key, inferred, visited), substitute(m.Value, inferred, visited))
	}

	if fn, ok := target.(*FunctionSymbol); ok {
		var newParams []Symbol
		for _, p := range fn.ParamTypes() {
			newParams = append(newParams, substitute(p, inferred, visited))
		}
		return NewFunctionSymbol("", fn.Name, fn.ParamNames, nil, fn.Arity(), newParams, substitute(fn.ReturnType(), inferred, visited))
	}

	if nullType, ok := target.(*NullableSymbol); ok {
		return &NullableSymbol{Underlying: substitute(nullType.Underlying, inferred, visited)}
	}

	if instance, ok := target.(*StructInstanceSymbol); ok {
		return NewStructInstanceSymbol(substitute(instance.Def, inferred, visited).(*StructDefSymbol))
	}

	if structDef, ok := target.(*StructDefSymbol); ok {
		if len(structDef.TypeParameters) == 0 && len(structDef.InstantiatedTypes) == 0 {
			return structDef
		}

		newStruct := &StructDefSymbol{
			Name:           structDef.Name,
			TypeParameters: nil, // fully instantiated
			Fields:         make(map[string]StructFieldSymbol),
			FilePath:       structDef.FilePath,
			Generic:        structDef.Generic,
		}
		visited[target] = newStruct
		for _, typeArg := range structDef.InstantiatedTypes {
			newStruct.InstantiatedTypes = append(newStruct.InstantiatedTypes, substitute(typeArg, inferred, visited))
		}
		if len(structDef.TypeParameters) > 0 {
			newStruct.Generic = structDef
			isItself := true
			for _, tp := range structDef.TypeParameters {
				if typeArg, exists := inferred[tp]; exists {
					newStruct.InstantiatedTypes = append(newStruct.InstantiatedTypes, typeArg)
					generic, isGeneric := typeArg.(*GenericSymbol)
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
			newStruct.Fields[name] = StructFieldSymbol{
				Type:       substitute(field.Type, inferred, visited),
				IsConstant: field.IsConstant,
			}
		}
		return newStruct
	}

	return target
}
