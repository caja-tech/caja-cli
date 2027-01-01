package symbol

import (
	"fmt"
	"maps"

	"caja-cli/internal/pipeline/environment"
)

// Infer finds out what the type parameters in expected stand for, if a value of
// the type actual goes there, and adds that to inferred.
func Infer(expected Symbol, actual Symbol, inferred map[string]Symbol) error {
	// If expected is a GenericSymbol, try to bind or verify it
	if gen, ok := expected.(*GenericSymbol); ok {
		if Mentions(actual, unresolved.Name) {
			return nil
		}
		if existing, exists := inferred[gen.Name]; exists {
			// If we already inferred this type, the new actual type must match it.
			// e.g. fn(T, T) called with (Number, String) would fail here.
			if _, isConstrained := existing.(*ConstraintSymbol); isConstrained && actual.Type() != environment.ANY_OBJ && actual.Equals(existing) {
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
	if expArr, ok := expected.(*ArraySymbol); ok {
		if actArr, ok := actual.(*ArraySymbol); ok {
			return Infer(expArr.ElementSymbol(), actArr.ElementSymbol(), inferred)
		}
	}

	// If expected is a MapSymbol
	if expMap, ok := expected.(*MapSymbol); ok {
		if actMap, ok := actual.(*MapSymbol); ok {
			if err := Infer(expMap.Key, actMap.Key, inferred); err != nil {
				return err
			}
			return Infer(expMap.Value, actMap.Value, inferred)
		}
	}

	// If expected is a FunctionSymbol
	if expFn, ok := expected.(*FunctionSymbol); ok {
		if actFn, ok := actual.(*FunctionSymbol); ok {
			if len(actFn.TypeParameters) > 0 {
				known := maps.Clone(inferred)
				fillIn(known, expFn, unresolved)
				wanted := expFn
				if len(known) > 0 {
					wanted = Substitute(expFn, known).(*FunctionSymbol)
				}
				actFn = actFn.resolve(wanted, unresolved)
			}
			if expFn.Arity() != actFn.Arity() {
				return fmt.Errorf("arity mismatch")
			}
			for i, pType := range expFn.ParamTypes() {
				if gen, ok := pType.(*GenericSymbol); ok {
					if existing, ok := inferred[gen.Name]; ok && actFn.ParamTypes()[i].Equals(existing) {
						continue // it takes more than it has to
					}
				}
				if err := Infer(pType, actFn.ParamTypes()[i], inferred); err != nil {
					return err
				}
			}
			return Infer(expFn.ReturnType(), actFn.ReturnType(), inferred)
		}
	}

	// If expected is an instance of a generic struct
	if expStruct := StructDefinition(expected); expStruct != nil {
		actStruct := StructDefinition(actual)
		if actStruct != nil && actStruct.Name == expStruct.Name && len(actStruct.InstantiatedTypes) == len(expStruct.InstantiatedTypes) {
			for i, typeArg := range expStruct.InstantiatedTypes {
				if err := Infer(typeArg, actStruct.InstantiatedTypes[i], inferred); err != nil {
					return err
				}
			}
		}
	}

	// Basic types, Nullable, etc... just pass as they are if no generics inside.
	// A plain value can stand for a nullable one, but nil says nothing.
	if expNull, ok := expected.(*NullableSymbol); ok {
		if actNull, ok := actual.(*NullableSymbol); ok {
			return Infer(expNull.Underlying, actNull.Underlying, inferred)
		}
		if _, isNil := actual.(*NullSymbol); !isNil {
			return Infer(expNull.Underlying, actual, inferred)
		}
	}

	return nil
}

// unresolved stands for a type parameter that nothing says anything about yet.
var unresolved = NewGenericSymbol("")

// For returns a generic function as what it is where a function like wanted is
// needed: its type parameters stand for what wanted takes, or else returns.
// Those that wanted says nothing about become Any. Other functions stay as
// they are.
func (fs *FunctionSymbol) For(wanted *FunctionSymbol) *FunctionSymbol {
	return fs.resolve(wanted, AnySymbol())
}

// resolve does what For does, with rest for what wanted says nothing about.
func (fs *FunctionSymbol) resolve(wanted *FunctionSymbol, rest Symbol) *FunctionSymbol {
	if len(fs.TypeParameters) == 0 {
		return fs
	}
	types := make(map[string]Symbol, len(fs.TypeParameters))
	// If the two don't fit together, comparing their types tells.
	for i, own := range fs.paramTypes {
		if i < len(wanted.paramTypes) {
			_ = Infer(own, wanted.paramTypes[i], types)
		}
	}
	if len(types) < len(fs.TypeParameters) && fs.returnType != nil && wanted.returnType != nil {
		_ = Infer(fs.returnType, wanted.returnType, types)
	}
	fillIn(types, fs, rest)
	return Substitute(fs, types).(*FunctionSymbol)
}

// fillIn gives the type parameters in sym that types doesn't have the type rest.
func fillIn(types map[string]Symbol, sym Symbol, rest Symbol) {
	hasParameter(sym, func(parameter *GenericSymbol) bool {
		if _, isKnown := types[parameter.Name]; !isKnown {
			types[parameter.Name] = rest
		}
		return false
	})
}

// InferAny makes the type parameters in expected that nothing says anything
// about Any, for a value that is only known while running.
func InferAny(expected Symbol, inferred map[string]Symbol) {
	fillIn(inferred, expected, AnySymbol())
}
