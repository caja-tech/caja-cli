package il

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
)

// shape makes the value of ::Name. Everything in it is known here.
func (g *generator) shape(n *ast.ShapeExpression, target func(Type) string) string {
	shaped, ok := g.analyzer.ShapedBy(n)
	if !ok {
		g.unsupported("the shape " + n.String())
	}
	if shaped.Function != nil {
		function := shaped.Type.(*symbol.FunctionSymbol)
		parameters := make([]shapeField, len(shaped.Function.Parameters))
		for i, parameter := range shaped.Function.Parameters {
			parameters[i] = shapeField{name: parameter.Name, typ: function.ParamTypes()[i], isOptional: parameter.Default != nil}
		}
		return g.shapeStruct("reflection.FunctionShape", target, []string{
			"name", g.text(shaped.Name),
			"parameters", g.shapeFields(parameters),
			"result", g.text(function.ReturnType().String()),
			"schema", g.text(g.schemaOf(func(s *schemas) string { return s.object("", parameters) })),
			"call", g.callFunction(g.shapedFunction(n, parameters), g.temporary),
			annotationsField, g.annotations(g.declarationOf(n, shaped)),
		})
	}
	var fields []shapeField
	if def := symbol.StructDefinition(baseType(shaped.Type)); def != nil {
		fields = g.structFields(def)
	}
	return g.shapeStruct("reflection.Shape", target, []string{
		"name", g.text(shaped.Name),
		"fields", g.shapeFields(fields),
		"schema", g.text(g.schemaOf(func(s *schemas) string { return s.of(shaped.Type) })),
		"read", g.closure(g.readFunction(shaped.Type), nil, g.temporary),
		annotationsField, g.annotations(g.declarationOf(n, shaped)),
	})
}

func (g *generator) shapeStruct(name Named, target func(Type) string, fields []string) string {
	register := target(g.builtinStruct(name))
	g.emit("struct", Register(register), Operand(name)+" "+Pairs(fields))
	return register
}

func (g *generator) text(value string) string {
	register := g.newRegister("", String)
	g.emit("const", Register(register), Text(value))
	return register
}

// shapeField is a field of a struct, or a parameter of a function.
type shapeField struct {
	name       string
	typ        symbol.Symbol
	isOptional bool
	// annotated is where its annotations are, for a field in the source.
	annotated annotatedItem
}

// shapeFields makes an array of reflection.Field.
func (g *generator) shapeFields(fields []shapeField) string {
	registers := make([]string, len(fields))
	for i, field := range fields {
		registers[i] = g.shapeStruct("reflection.Field", g.temporary, []string{
			"name", g.text(field.name),
			"kind", g.text(field.typ.String()),
			annotationsField, g.annotations(field.annotated),
		})
	}
	register := g.newRegister("", Array{g.builtinStruct("reflection.Field")})
	g.emit("array", Register(register), List(registers))
	return register
}

// baseType returns the type whose values a constrained type has.
func baseType(typ symbol.Symbol) symbol.Symbol {
	for {
		constraint, ok := typ.(*symbol.ConstraintSymbol)
		if !ok {
			return typ
		}
		typ = constraint.BaseType
	}
}

// statementOf returns the declaration of a type, or nil if it is built in.
// Symbols have their members in maps, and only the source knows the order.
func (g *generator) statementOf(path, name string) ast.Statement {
	file := g.units[path]
	if file == nil {
		return nil
	}
	for _, statement := range file.program.Statements {
		var declared *ast.Identifier
		switch s := statement.(type) {
		case *ast.TypeAliasStatement:
			declared = s.Name
		case *ast.UnionStatement:
			declared = s.Name
		case *ast.EnumStatement:
			declared = s.Name
		}
		if declared != nil && declared.Value == name {
			return statement
		}
	}
	return nil
}

func (g *generator) structFields(def *symbol.StructDefSymbol) []shapeField {
	if s, ok := g.statementOf(def.FilePath, def.Name).(*ast.TypeAliasStatement); ok && s.StructDefinition != nil {
		fields := make([]shapeField, len(s.StructDefinition.Fields))
		for i, field := range s.StructDefinition.Fields {
			name := field.Name.Value
			fields[i] = shapeField{
				name:      name,
				typ:       def.Fields[name].Type,
				annotated: annotatedItem{g.units[def.FilePath], def.Name + "." + name, field.Annotations},
			}
		}
		return fields
	}
	var names []string
	if module := def.FilePath; module == symbol.ReflectionModule {
		names = builtinFields[Named(module+"."+def.Name)]
	} else {
		names = builtinFields[Named("http."+def.Name)]
	}
	fields := make([]shapeField, len(names))
	for i, name := range names {
		fields[i] = shapeField{name: name, typ: def.Fields[name].Type}
	}
	return fields
}

// schemas writes JSON Schemas (2020-12). They describe the JSON that
// http.toJSON writes for a value.
type schemas struct {
	*generator
	// names has the recursive types, which are written once and referred to.
	names map[string]string
	taken map[string]int
	// waiting has those that aren't written yet.
	waiting []*symbol.StructDefSymbol
}

// noValue is the schema of what JSON can't have, such as a function.
const noValue = `{"not":{}}`

// schemaOf writes a schema with the definitions it needs.
func (g *generator) schemaOf(write func(*schemas) string) string {
	s := &schemas{generator: g, names: map[string]string{}, taken: map[string]int{}}
	schema := write(s)
	var definitions []string
	for len(s.waiting) > 0 {
		def := s.waiting[0]
		s.waiting = s.waiting[1:]
		name := s.names[typeKey(def)]
		definitions = append(definitions, quote(name)+":"+s.object(def.String(), s.structFields(def)))
	}
	if len(definitions) == 0 {
		return schema
	}
	return strings.TrimSuffix(schema, "}") + `,"$defs":{` + strings.Join(definitions, ",") + "}}"
}

func (s *schemas) of(typ symbol.Symbol) string { return s.titled(typ, "") }

// titled is of with another title than the name of the type, if there is one.
func (s *schemas) titled(typ symbol.Symbol, title string) string {
	switch typ := typ.(type) {
	case *symbol.ConstraintSymbol:
		// JSON Schema can't say what the constraint checks.
		return s.titled(typ.BaseType, cmp.Or(title, typ.Name))
	case *symbol.EnumSymbol:
		return `{"title":` + quote(cmp.Or(title, typ.Name)) + `,"type":"string","enum":` + s.values(typ) + "}"
	case *symbol.UnionSymbol:
		return s.union(typ, cmp.Or(title, typ.Name))
	case *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
		def := symbol.StructDefinition(typ)
		if !isRecursive(def) {
			return s.object(cmp.Or(title, def.String()), s.structFields(def))
		}
	}
	schema := s.untitled(typ)
	if title == "" || schema == "{}" {
		return schema
	}
	return `{"title":` + quote(title) + "," + schema[1:]
}

func (s *schemas) untitled(typ symbol.Symbol) string {
	switch typ := typ.(type) {
	case *symbol.NullableSymbol:
		return `{"anyOf":[` + s.of(typ.Underlying) + `,{"type":"null"}]}`
	case *symbol.ArraySymbol:
		return `{"type":"array","items":` + s.of(typ.ElementSymbol()) + "}"
	case *symbol.MapSymbol:
		return `{"type":"object"` + s.keys(typ.Key) + `,"additionalProperties":` + s.of(typ.Value) + "}"
	case *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
		return s.reference(symbol.StructDefinition(typ))
	case *symbol.BasicSymbol:
		return basicSchema(typ)
	case *symbol.GenericSymbol:
		return "{}"
	}
	return noValue
}

func basicSchema(typ *symbol.BasicSymbol) string {
	switch typ.Type() {
	case environment.NUMBER_OBJ:
		return `{"type":"number"}`
	case environment.STRING_OBJ, environment.SCRIPT_OBJ:
		return `{"type":"string"}`
	case environment.BOOLEAN_OBJ:
		return `{"type":"boolean"}`
	case environment.DATE_OBJ:
		return `{"type":"string","format":"date"}`
	case environment.INSTANT_OBJ:
		return `{"type":"string","format":"date-time"}`
	case environment.DURATION_OBJ:
		return `{"type":"integer","description":"nanoseconds"}`
	case environment.ANY_OBJ:
		return "{}"
	}
	return noValue
}

// keys describes the names in the object of a map.
func (s *schemas) keys(key symbol.Symbol) string {
	if enum, ok := baseType(key).(*symbol.EnumSymbol); ok {
		return `,"propertyNames":{"enum":` + s.values(enum) + "}"
	}
	return ""
}

func (s *schemas) values(enum *symbol.EnumSymbol) string {
	values := s.enumValues(enum)
	for i, value := range values {
		values[i] = quote(value)
	}
	return "[" + strings.Join(values, ",") + "]"
}

// enumValues returns the text of each member, in the order of the source.
func (g *generator) enumValues(enum *symbol.EnumSymbol) []string {
	names := slices.Sorted(maps.Keys(enum.Members))
	if declared, ok := g.statementOf(enum.FilePath, enum.Name).(*ast.EnumStatement); ok {
		names = nil
		for _, member := range declared.Members {
			names = append(names, member.Name.Value)
		}
	}
	var values []string
	for _, name := range names {
		if value := enum.Members[name]; !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	return values
}

func (s *schemas) union(typ *symbol.UnionSymbol, title string) string {
	var variants []string
	for _, variant := range s.variants(typ) {
		variants = append(variants, s.of(variant))
	}
	return `{"title":` + quote(title) + `,"anyOf":[` + strings.Join(variants, ",") + "]}"
}

// variants returns the structs of a union, in the order of the source.
func (g *generator) variants(union *symbol.UnionSymbol) []symbol.Symbol {
	var variants []symbol.Symbol
	declared, _ := g.statementOf(union.FilePath, union.Name).(*ast.UnionStatement)
	for _, name := range declared.Variants {
		// It can have the name of an alias.
		variant, _ := g.units[union.FilePath].analyzer.GetSymbol(name)
		variants = append(variants, variant)
	}
	return variants
}

// reference refers to the definition of a recursive struct.
func (s *schemas) reference(def *symbol.StructDefSymbol) string {
	key := typeKey(def)
	if s.names[key] == "" {
		s.names[key] = unique(s.taken, def.String())
		s.waiting = append(s.waiting, def)
	}
	return `{"$ref":` + quote("#/$defs/"+s.names[key]) + "}"
}

// isRecursive tells whether a struct can have another one of its type inside.
func isRecursive(def *symbol.StructDefSymbol) bool {
	seen := map[string]bool{}
	for _, field := range def.Fields {
		if contains(field.Type, typeKey(def), seen) {
			return true
		}
	}
	return false
}

// contains tells whether a value of a type is or has the wanted struct.
func contains(typ symbol.Symbol, wanted string, seen map[string]bool) bool {
	switch typ := baseType(typ).(type) {
	case *symbol.NullableSymbol:
		return contains(typ.Underlying, wanted, seen)
	case *symbol.ArraySymbol:
		return contains(typ.ElementSymbol(), wanted, seen)
	case *symbol.MapSymbol:
		return contains(typ.Value, wanted, seen)
	case *symbol.UnionSymbol:
		for _, variant := range typ.Variants {
			if contains(variant, wanted, seen) {
				return true
			}
		}
	case *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
		def := symbol.StructDefinition(typ)
		key := typeKey(def)
		if key == wanted || seen[key] {
			return key == wanted
		}
		seen[key] = true
		for _, field := range def.Fields {
			if contains(field.Type, wanted, seen) {
				return true
			}
		}
	}
	return false
}

func (s *schemas) object(title string, fields []shapeField) string {
	var b strings.Builder
	b.WriteString("{")
	if title != "" {
		fmt.Fprintf(&b, `"title":%s,`, quote(title))
	}
	b.WriteString(`"type":"object","properties":{`)
	var required []string
	for i, field := range fields {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(quote(field.name) + ":" + s.of(field.typ))
		if !field.isOptional {
			required = append(required, quote(field.name))
		}
	}
	b.WriteString("}")
	if len(required) > 0 {
		b.WriteString(`,"required":[` + strings.Join(required, ",") + "]")
	}
	b.WriteString(`,"additionalProperties":false}`)
	return b.String()
}

func quote(text string) string {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(text); err != nil {
		panic(err) // a string always has a JSON form
	}
	return strings.TrimSpace(b.String())
}
