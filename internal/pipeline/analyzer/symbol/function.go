package symbol

import (
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"fmt"
	"slices"
	"strings"
)
// FunctionSymbol represents a function type in the semantic analysis,
// tracking its expected number of arguments (arity), parameter types, and return type.
type FunctionSymbol struct {
	symbolType     environment.ObjectType
	Name           string
	ParamNames     []string
	TypeParameters []string
	arity          int
	paramTypes     []Symbol
	returnType     Symbol
	ModuleName     string
	IsMemo         bool
}

// NewFunctionSymbol creates and returns a new FunctionSymbol with the specified generic type parameters, arity, parameter types, and return type.
func NewFunctionSymbol(moduleName string, name string, paramNames []string, typeParams []string, arity int, paramTypes []Symbol, returnType Symbol) *FunctionSymbol {
	return &FunctionSymbol{
		symbolType:     environment.FUNCTION_OBJ,
		Name:           name,
		ParamNames:     paramNames,
		TypeParameters: typeParams,
		arity:          arity,
		paramTypes:     paramTypes,
		returnType:     returnType,
		ModuleName:     moduleName,
	}
}

// Equals compares this FunctionSymbol with another Symbol to determine if they represent the same function signature.
// It returns true if both are FunctionSymbols with matching arities, or if the other symbol is ANY_OBJ.
// The other function has to take every argument that this one takes, and may only return what this one returns.
func (fs *FunctionSymbol) Equals(other Symbol) bool {
	if other.Type() == environment.ANY_OBJ || fs.Type() == environment.ANY_OBJ {
		return true
	}

	otherSymbol, ok := other.(*FunctionSymbol)
	if !ok {
		return false
	}

	if otherSymbol.symbolType == environment.ANY_OBJ {
		return true
	}

	if len(fs.TypeParameters) > 0 || len(otherSymbol.TypeParameters) > 0 {
		fs := fs.Opened()
		return fs.Equals(otherSymbol.For(fs))
	}

	if fs.symbolType != otherSymbol.symbolType {
		return false
	}

	if fs.arity != otherSymbol.arity {
		return false
	}

	for i, pt := range fs.paramTypes {
		other := otherSymbol.paramTypes[i]
		if isOpen(pt) || isOpen(other) {
			// What the type parameters stand for isn't known yet.
			if !pt.Equals(other) {
				return false
			}
		} else if !accepts(other, pt) {
			return false
		}
	}

	if fs.returnType != nil && otherSymbol.returnType != nil {
		return accepts(fs.returnType, otherSymbol.returnType)
	}

	return fs.returnType == otherSymbol.returnType
}

// isOpen tells whether a type has a type parameter in it.
func isOpen(sym Symbol) bool {
	return hasParameter(sym, func(*GenericSymbol) bool { return true })
}

// Mentions tells whether a type has the type parameter with this name in it.
func Mentions(sym Symbol, name string) bool {
	return hasParameter(sym, func(parameter *GenericSymbol) bool { return parameter.Name == name })
}

func hasParameter(sym Symbol, isWanted func(*GenericSymbol) bool) bool {
	has := func(part Symbol) bool { return part != nil && hasParameter(part, isWanted) }
	switch s := sym.(type) {
	case *GenericSymbol:
		return isWanted(s)
	case *NullableSymbol:
		return has(s.Underlying)
	case *ArraySymbol:
		return has(s.elementSymbol)
	case *MapSymbol:
		return has(s.Key) || has(s.Value)
	case *FunctionSymbol:
		return has(s.returnType) || slices.ContainsFunc(s.paramTypes, has)
	case *StructDefSymbol:
		return slices.ContainsFunc(s.InstantiatedTypes, has)
	case *StructInstanceSymbol:
		return has(s.Def)
	case *AsyncSymbol:
		return has(s.Underlying)
	}
	return false
}

// accepts tells whether a function that takes or returns a wanted can stand
// for one with a given there. A Number becomes a Positive? by running the
// predicate, which nothing does between a function and its caller.
func accepts(wanted, given Symbol) bool {
	if to, ok := wanted.(*NullableSymbol); ok {
		from := given
		if nullable, ok := given.(*NullableSymbol); ok {
			from = nullable.Underlying
		}
		if constraint, ok := to.Underlying.(*ConstraintSymbol); ok && from.Type() != environment.NULL_OBJ && from.Type() != environment.ANY_OBJ {
			return constraint.Equals(from)
		}
	}
	return wanted.Equals(given)
}

// Type returns the underlying environment.ObjectType of this symbol, which is always FUNCTION_OBJ.
func (fs *FunctionSymbol) Type() environment.ObjectType {
	return fs.symbolType
}

// Arity returns the expected number of arguments for the function.
func (fs *FunctionSymbol) Arity() int {
	return fs.arity
}

// ParamTypes returns the list of symbols representing the function's parameter types.
func (fs *FunctionSymbol) ParamTypes() []Symbol {
	return fs.paramTypes
}

// ReturnType returns the symbol representing the function's return type.
func (fs *FunctionSymbol) ReturnType() Symbol {
	return fs.returnType
}

// String returns the string representation of the function type.
func (fs *FunctionSymbol) String() string { return fs.Signature(nil) }

// Signature is String with the default values of the parameters. The function
// is declared with literal, which is nil if that isn't known.
func (fs *FunctionSymbol) Signature(literal *ast.FunctionLiteral) string {
	params := make([]string, len(fs.paramTypes))
	for i, p := range fs.paramTypes {
		params[i] = p.String()
		if i < len(fs.ParamNames) && fs.ParamNames[i] != "" {
			params[i] = fs.ParamNames[i] + ": " + params[i]
		}
		if literal.HasDefault(i) {
			params[i] += " = " + literal.Parameters[i].Default.String()
		}
	}
	ret := "Nothing"
	if fs.returnType != nil && fs.returnType.Type() != environment.NULL_OBJ {
		ret = fs.returnType.String()
	}
	
	name := fs.Name
	if name == "" {
		name = "fn"
	}
	
	return fmt.Sprintf("%s(%s) -> %s", name, strings.Join(params, ", "), ret)
}
