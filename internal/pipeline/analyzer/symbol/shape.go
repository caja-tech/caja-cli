package symbol

import "caja-cli/internal/pipeline/environment"

// ReflectionModule has the types of what :: gives. They are ordinary structs,
// which only the compiler makes.
const ReflectionModule = "reflection"

var (
	fieldSymbol = NewStructDefSymbol("Field", nil, map[string]StructFieldSymbol{
		"name": {Type: textSymbol},
		"kind": {Type: textSymbol},
		"id":   {Type: textSymbol},
	}, ReflectionModule)

	// partSymbol is a value inside of another one.
	partSymbol = NewStructDefSymbol("Part", nil, map[string]StructFieldSymbol{
		"path":  {Type: textSymbol},
		"id":    {Type: textSymbol},
		"json":  {Type: textSymbol},
		"value": {Type: valueSymbol},
	}, ReflectionModule)

	shapeSymbol         = NewStructDefSymbol("Shape", []string{"T"}, shapeFields(NewGenericSymbol("T")), ReflectionModule)
	functionShapeSymbol = NewStructDefSymbol("FunctionShape", []string{"R"}, functionShapeFields(NewGenericSymbol("R")), ReflectionModule)
	readingSymbol       = NewStructDefSymbol("Reading", []string{"T"}, readingFields(NewGenericSymbol("T")), ReflectionModule)

	// valueSymbol is a value that a shape holds, for code that doesn't know its
	// type. The value itself is in a hidden field.
	valueSymbol = NewStructDefSymbol("Value", nil, map[string]StructFieldSymbol{"id": {Type: textSymbol}}, ReflectionModule)

	constantSymbol = NewStructDefSymbol("Constant", []string{"T"}, constantFields(NewGenericSymbol("T")), ReflectionModule)
	jsonSymbol     = NewStructDefSymbol("JSON", nil, map[string]StructFieldSymbol{"text": {Type: textSymbol}}, ReflectionModule)

	textSymbol = NewBasicSymbol(environment.STRING_OBJ)
)

func shapeFields(of Symbol) map[string]StructFieldSymbol {
	return map[string]StructFieldSymbol{
		"name":   {Type: textSymbol},
		"id":     {Type: textSymbol},
		"parts":  {Type: NewArraySymbol(textSymbol)},
		"fields": {Type: NewArraySymbol(fieldSymbol)},
		"schema": {Type: textSymbol},
		"read":   {Type: readerOf("read", of)},
		"hold":   {Type: NewFunctionSymbol("", "hold", []string{"value"}, nil, 1, []Symbol{of}, reading(valueSymbol))},
		"inside": {Type: NewFunctionSymbol("", "inside", []string{"value"}, nil, 1, []Symbol{of}, NewArraySymbol(partSymbol))},
	}
}

func functionShapeFields(result Symbol) map[string]StructFieldSymbol {
	return map[string]StructFieldSymbol{
		"name":       {Type: textSymbol},
		"parameters": {Type: NewArraySymbol(fieldSymbol)},
		"result":     {Type: textSymbol},
		"resultId":   {Type: textSymbol},
		"effects":    {Type: NewArraySymbol(textSymbol)},
		"schema":     {Type: textSymbol},
		"call":       {Type: readerOf("call", result)},
		"callHeld":   {Type: takerOf("callHeld", "arguments", NewMapSymbol(textSymbol, NewArraySymbol(valueSymbol)), result)},
	}
}

func readingFields(of Symbol) map[string]StructFieldSymbol {
	value := of
	if _, isNullable := of.(*NullableSymbol); !isNullable {
		value = &NullableSymbol{Underlying: of}
	}
	return map[string]StructFieldSymbol{
		"value":   {Type: value},
		"problem": {Type: &NullableSymbol{Underlying: textSymbol}},
	}
}

func constantFields(of Symbol) map[string]StructFieldSymbol {
	return map[string]StructFieldSymbol{
		"name":  {Type: textSymbol},
		"kind":  {Type: textSymbol},
		"value": {Type: of},
	}
}

// Constant is the type of what reflection.constants gives for each constant.
func Constant(of Symbol) *StructInstanceSymbol {
	return NewStructInstanceSymbol(instanceOf(constantSymbol, of, constantFields(of)))
}

// IsJSON tells whether a struct is reflection.JSON, which holds any JSON.
func IsJSON(def *StructDefSymbol) bool {
	return def.FilePath == ReflectionModule && def.Name == "JSON"
}

// readerOf is the type of a function that takes JSON.
func readerOf(name string, result Symbol) Symbol { return takerOf(name, "json", textSymbol, result) }

func takerOf(name, parameter string, takes, result Symbol) Symbol {
	return NewFunctionSymbol("", name, []string{parameter}, nil, 1, []Symbol{takes}, reading(result))
}

func reading(of Symbol) Symbol {
	if of.Type() == "Nothing" {
		of = AnySymbol()
	}
	return instanceOf(readingSymbol, of, readingFields(of))
}

// Shape is the type of ::T.
func Shape(of Symbol) *StructInstanceSymbol {
	return NewStructInstanceSymbol(instanceOf(shapeSymbol, of, shapeFields(of)))
}

// FunctionShape is the type of ::f, for a function that returns result.
func FunctionShape(result Symbol) *StructInstanceSymbol {
	return NewStructInstanceSymbol(instanceOf(functionShapeSymbol, result, functionShapeFields(result)))
}

func instanceOf(generic *StructDefSymbol, argument Symbol, fields map[string]StructFieldSymbol) *StructDefSymbol {
	return &StructDefSymbol{
		Name:              generic.Name,
		InstantiatedTypes: []Symbol{argument},
		Fields:            fields,
		FilePath:          ReflectionModule,
		Generic:           generic,
	}
}

// Unreadable says what a type is if JSON can't have its values, such as "a
// function". It is empty for the others, whatever they have inside.
func Unreadable(typ Symbol) string {
	switch typ := typ.(type) {
	case *FunctionSymbol, *BuiltinSymbol:
		return "a function"
	case *AsyncSymbol:
		return "a task"
	case *BasicSymbol:
		if typ.Type() == environment.SCRIPT_OBJ {
			// Only the compiler can check its JavaScript.
			return "a Script"
		}
	case *StructDefSymbol, *StructInstanceSymbol:
		def := StructDefinition(typ)
		if def.FilePath == "" && (def.Name == "Router" || def.Name == "Client") {
			return "a " + def.Name
		}
	}
	return ""
}

// HasAnnotations tells whether a value of a type can say which annotations
// something has.
func HasAnnotations(typ Symbol) bool {
	def := StructDefinition(typ)
	return def != nil && def.FilePath == ReflectionModule && def.Name != "Reading" && def.Name != "Part" && def.Name != "Value" && !IsJSON(def)
}
