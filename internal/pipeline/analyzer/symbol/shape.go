package symbol

import "caja-cli/internal/pipeline/environment"

// ReflectionModule has the types of what :: gives. They are ordinary structs,
// which only the compiler makes.
const ReflectionModule = "reflection"

var (
	fieldSymbol = NewStructDefSymbol("Field", nil, map[string]StructFieldSymbol{
		"name": {Type: textSymbol},
		"kind": {Type: textSymbol},
	}, ReflectionModule)

	shapeSymbol = NewStructDefSymbol("Shape", []string{"T"}, map[string]StructFieldSymbol{
		"name":   {Type: textSymbol},
		"fields": {Type: NewArraySymbol(fieldSymbol)},
		"schema": {Type: textSymbol},
	}, ReflectionModule)

	functionShapeSymbol = NewStructDefSymbol("FunctionShape", []string{"R"}, map[string]StructFieldSymbol{
		"name":       {Type: textSymbol},
		"parameters": {Type: NewArraySymbol(fieldSymbol)},
		"result":     {Type: textSymbol},
		"schema":     {Type: textSymbol},
	}, ReflectionModule)

	textSymbol = NewBasicSymbol(environment.STRING_OBJ)
)

// Shape is the type of ::T.
func Shape(of Symbol) *StructInstanceSymbol { return instanceOf(shapeSymbol, of) }

// FunctionShape is the type of ::f, for a function that returns result.
func FunctionShape(result Symbol) *StructInstanceSymbol {
	return instanceOf(functionShapeSymbol, result)
}

func instanceOf(generic *StructDefSymbol, argument Symbol) *StructInstanceSymbol {
	def := *generic
	def.TypeParameters = nil
	def.InstantiatedTypes = []Symbol{argument}
	def.Generic = generic
	return NewStructInstanceSymbol(&def)
}
