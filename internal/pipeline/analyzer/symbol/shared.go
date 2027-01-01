package symbol

import (
	"fmt"

	"caja-cli/internal/pipeline/environment"
)

// SharedModule has the functions for memory that all threads of a program
// share.
const SharedModule = "shared"

// SharedSymbol is the type of what shared.new gives. Only a constant of the
// program can have it, and only the functions of the module can use it.
type SharedSymbol struct{ Value Symbol }

func (s *SharedSymbol) Type() environment.ObjectType { return environment.SHARED_OBJ }

func (s *SharedSymbol) Equals(other Symbol) bool {
	shared, ok := other.(*SharedSymbol)
	return ok && s.Value.Equals(shared.Value) && shared.Value.Equals(s.Value)
}

func (s *SharedSymbol) String() string { return fmt.Sprintf("Shared<%s>", s.Value) }

func sharedModule() (map[string]Symbol, map[string]Symbol, bool) {
	return map[string]Symbol{
		"new":    NewBuiltinSymbol(SharedModule, 1, "new(value: T) -> Shared<T>", "value: T"),
		"read":   NewBuiltinSymbol(SharedModule, 1, "read(shared: Shared<T>) -> T", "shared: Shared<T>"),
		"update": NewBuiltinSymbol(SharedModule, 2, "update(shared: Shared<T>, change: fn(T) -> T) -> T", "shared: Shared<T>", "change: fn(T) -> T"),
	}, nil, true
}

// NotShareable finds what a shared value can't be or have inside: anything that
// isn't plain data. It returns nil if there is nothing.
func NotShareable(typ Symbol) Symbol { return notShareable(typ, map[*StructDefSymbol]bool{}) }

func notShareable(typ Symbol, seen map[*StructDefSymbol]bool) Symbol {
	switch t := typ.(type) {
	case *NullableSymbol:
		return notShareable(t.Underlying, seen)
	case *ConstraintSymbol:
		return notShareable(t.BaseType, seen)
	case *ArraySymbol:
		return notShareable(t.ElementSymbol(), seen)
	case *MapSymbol:
		return notShareable(t.Value, seen)
	case *EnumSymbol:
		return nil
	case *UnionSymbol:
		for _, variant := range t.Variants {
			if found := notShareable(variant, seen); found != nil {
				return found
			}
		}
		return nil
	case *StructInstanceSymbol, *StructDefSymbol:
		def := StructDefinition(typ)
		if def.Name == "Nothing" {
			return typ
		}
		if seen[def] {
			return nil
		}
		seen[def] = true
		for _, field := range def.Fields {
			if found := notShareable(field.Type, seen); found != nil {
				return found
			}
		}
		return nil
	case *BasicSymbol:
		switch t.Type() {
		case environment.NUMBER_OBJ, environment.STRING_OBJ, environment.BOOLEAN_OBJ, environment.DATE_OBJ,
			environment.INSTANT_OBJ, environment.DURATION_OBJ, environment.SCRIPT_OBJ:
			return nil
		}
	}
	return typ
}

// SharedChange is the type of a function that computes a new shared value.
func SharedChange(value Symbol) *FunctionSymbol {
	return NewFunctionSymbol("", "", []string{"value"}, nil, 1, []Symbol{value}, value)
}
