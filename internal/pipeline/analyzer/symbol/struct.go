package symbol

import (
	"caja-cli/internal/pipeline/environment"
)

// StructFieldSymbol represents a single field definition within a struct.
type StructFieldSymbol struct {
	Type       Symbol
	IsConstant bool
}

// StructDefSymbol represents a struct type definition (the blueprint).
// It maps field names to their respective field definitions.
type StructDefSymbol struct {
	Name              string
	TypeParameters    []string
	InstantiatedTypes []Symbol
	Fields            map[string]StructFieldSymbol
	FilePath          string
	// Generic is the definition this one gives concrete types to. FilePath is
	// empty then, because the transpiler names such a struct without its module.
	Generic *StructDefSymbol
}

// NewStructDefSymbol creates and returns a new StructDefSymbol.
func NewStructDefSymbol(name string, typeParams []string, fields map[string]StructFieldSymbol, filePath string) *StructDefSymbol {
	return &StructDefSymbol{
		Name:           name,
		TypeParameters: typeParams,
		Fields:         fields,
		FilePath:       filePath,
	}
}

// Type returns the specific struct name as an ObjectType for type-checking.
func (sds *StructDefSymbol) Type() environment.ObjectType {
	// A struct definition isn't an instantiated object type in the evaluator,
	// but we can return its name so that error messages correctly reflect the expected type.
	return environment.ObjectType(sds.Name)
}

// Equals returns true if the other symbol represents the same struct definition.
func (sds *StructDefSymbol) Equals(other Symbol) bool {
	if otherInstance, ok := other.(*StructInstanceSymbol); ok {
		if len(sds.Fields) == 0 && len(otherInstance.Def.Fields) == 0 {
			return true
		}
		return sds.Name == otherInstance.Def.Name
	}

	if otherDef, ok := other.(*StructDefSymbol); ok {
		if len(sds.Fields) == 0 && len(otherDef.Fields) == 0 {
			return true
		}
		return sds.Name == otherDef.Name
	}

	if otherConstraint, ok := other.(*ConstraintSymbol); ok {
		return sds.Equals(otherConstraint.BaseType)
	}

	return false
}

// StructInstanceSymbol represents an instantiated struct object.
// It references the definition so we can validate property accesses and assignments.
type StructInstanceSymbol struct {
	Def *StructDefSymbol
}

// NewStructInstanceSymbol creates and returns a new StructInstanceSymbol.
func NewStructInstanceSymbol(def *StructDefSymbol) *StructInstanceSymbol {
	return &StructInstanceSymbol{
		Def: def,
	}
}

// Type returns the specific struct name as an ObjectType for type-checking.
func (sis *StructInstanceSymbol) Type() environment.ObjectType {
	// In the evaluator, structs might just be a generic STRUCT_OBJ, or we can just use ANY_OBJ for now,
	// since type-checking occurs in the semantic phase.
	// The underlying struct type name is really what matters.
	return environment.ObjectType(sis.Def.Name)
}

// Equals returns true if the other symbol is an instance of the same struct type.
func (sis *StructInstanceSymbol) Equals(other Symbol) bool {
	if other.Type() == environment.ANY_OBJ || sis.Type() == environment.ANY_OBJ {
		return true
	}

	otherInstance, ok := other.(*StructInstanceSymbol)
	if !ok {
		if otherDef, ok := other.(*StructDefSymbol); ok {
			if len(sis.Def.Fields) == 0 && len(otherDef.Fields) == 0 {
				return true
			}
			return sis.Def.Name == otherDef.Name
		}
		if otherConstraint, ok := other.(*ConstraintSymbol); ok {
			return sis.Equals(otherConstraint.BaseType)
		}
		return false
	}

	if len(sis.Def.Fields) == 0 && len(otherInstance.Def.Fields) == 0 {
		return true
	}

	return sis.Def.Name == otherInstance.Def.Name
}

// String returns the string representation of the struct definition type.
func (sds *StructDefSymbol) String() string {
	return string(sds.Type())
}

// String returns the string representation of the struct instance type.
func (sis *StructInstanceSymbol) String() string {
	return string(sis.Type())
}
