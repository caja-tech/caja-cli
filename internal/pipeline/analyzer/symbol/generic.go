package symbol

import "caja-cli/internal/pipeline/environment"

// GenericSymbol represents a placeholder type for generic type parameters (e.g. T, R).
type GenericSymbol struct {
	Name string
}

// NewGenericSymbol creates a new generic type symbol.
func NewGenericSymbol(name string) *GenericSymbol {
	return &GenericSymbol{Name: name}
}

// Type returns a type of its own. A type parameter can stand for anything, so
// nothing is known about its values. That is the opposite of ANY_OBJ, which
// fits everywhere.
func (gs *GenericSymbol) Type() environment.ObjectType {
	return environment.GENERIC_OBJ
}

// String returns the generic parameter's name.
func (gs *GenericSymbol) String() string {
	return gs.Name
}

// Equals compares this generic symbol with another. During regular type checking
// (without inference context), a generic symbol only equals itself or ANY_OBJ.
func (gs *GenericSymbol) Equals(other Symbol) bool {
	if other.Type() == environment.ANY_OBJ {
		return true
	}

	otherGen, ok := other.(*GenericSymbol)
	if !ok {
		return false
	}
	return gs.Name == otherGen.Name
}
