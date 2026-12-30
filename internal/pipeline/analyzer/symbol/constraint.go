package symbol

import (
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"fmt"
)

// ConstraintSymbol is a type whose values are those of BaseType that Predicate
// accepts. They can go wherever one of BaseType can, so its Type is that of
// BaseType, and the Equals of each base type accepts it. The other way needs
// the predicate to run.
type ConstraintSymbol struct {
	Name      string
	BaseType  Symbol
	Predicate ast.Expression
	// FilePath is the module that declares it, as in StructDefSymbol.
	FilePath string
}

func NewConstraintSymbol(name string, baseType Symbol, predicate ast.Expression) *ConstraintSymbol {
	return &ConstraintSymbol{
		Name:      name,
		BaseType:  baseType,
		Predicate: predicate,
	}
}

func (s *ConstraintSymbol) Equals(other Symbol) bool {
	if other == AnySymbol() {
		return true
	}
	if otherConstraint, ok := other.(*ConstraintSymbol); ok {
		return s.Name == otherConstraint.Name
	}
	return false
}

func (s *ConstraintSymbol) Type() environment.ObjectType {
	return s.BaseType.Type()
}

func (s *ConstraintSymbol) String() string {
	return fmt.Sprintf("%s", s.Name)
}
