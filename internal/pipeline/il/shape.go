package il

import (
	"bytes"
	"cmp"
	"encoding/json"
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
		signature := shaped.Type.(*symbol.FunctionSymbol)
		parameters := make([]shapeField, len(shaped.Function.Parameters))
		for i, parameter := range shaped.Function.Parameters {
			parameters[i] = shapeField{name: parameter.Name, typ: signature.ParamTypes()[i], isOptional: parameter.Default != nil}
		}
		named := g.shapedFunction(n, parameters)
		call, function := g.callFunction(named, g.temporary)
		if g.domainParts[n] {
			g.answering = append(g.answering, answering{shaped.Name, function, g.file, g.current.line})
		}
		return g.shapeStruct("reflection.FunctionShape", target, []string{
			"name", g.text(shaped.Name),
			"parameters", g.shapeFields(parameters),
			"result", g.text(shaped.Type.(*symbol.FunctionSymbol).ReturnType().String()),
			"resultId", g.text(g.typeID(shaped.Type.(*symbol.FunctionSymbol).ReturnType())),
			"effects", g.effectsOf(function),
			"schema", g.text(g.schemaOf(func(s *schemas) string { return s.object(parameters) })),
			"call", call,
			"callHeld", g.callHeldFunction(named),
			annotationsField, g.annotations(g.declarationOf(n, shaped)),
		})
	}
	var fields []shapeField
	if def := symbol.StructDefinition(baseType(shaped.Type)); def != nil {
		fields = g.structFields(def)
	}
	return g.shapeStruct("reflection.Shape", target, []string{
		"name", g.text(shaped.Name),
		"id", g.text(g.typeID(shaped.Type)),
		"parts", g.texts(g.partsOf(shaped.Type)),
		"fields", g.shapeFields(fields),
		"schema", g.text(g.schemaOf(func(s *schemas) string { return s.of(shaped.Type) })),
		"hold", g.closure(g.holdFunction(shaped.Type), nil, g.temporary),
		"read", g.closure(g.readFunction(shaped.Type), nil, g.temporary),
		"inside", g.closure(g.insideFunction(shaped.Type), nil, g.temporary),
		annotationsField, g.annotations(g.declarationOf(n, shaped)),
	})
}

// partsOf returns the identity of every declared type that a value of a type can
// have inside, but not that of the type itself.
func (g *generator) partsOf(typ symbol.Symbol) []string {
	var parts []string
	seen := map[string]bool{typeKey(typ): true}
	var add func(typ symbol.Symbol)
	// inside adds what is in a type that is there already.
	inside := func(typ symbol.Symbol) {
		switch typ := typ.(type) {
		case *symbol.ConstraintSymbol:
			add(typ.BaseType)
		case *symbol.UnionSymbol:
			for _, variant := range typ.Variants {
				add(variant)
			}
		case *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
			for _, field := range g.structFields(symbol.StructDefinition(typ)) {
				add(field.typ)
			}
		}
	}
	add = func(typ symbol.Symbol) {
		switch typ := typ.(type) {
		case *symbol.NullableSymbol:
			add(typ.Underlying)
		case *symbol.ArraySymbol:
			add(typ.ElementSymbol())
		case *symbol.MapSymbol:
			add(typ.Key)
			add(typ.Value)
		case *symbol.EnumSymbol, *symbol.ConstraintSymbol, *symbol.UnionSymbol, *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
			if key := typeKey(typ); !seen[key] {
				seen[key] = true
				parts = append(parts, g.typeID(typ))
				inside(typ)
			}
		}
	}
	inside(typ)
	return parts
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
			"id", g.text(g.typeID(field.typ)),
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
		case *ast.TypeConstraintStatement:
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
	if module := def.FilePath; symbol.HasOwnTypes(module) {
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
		definitions = append(definitions, quote(name)+":"+s.structure(def, label{}))
	}
	if len(definitions) == 0 {
		return schema
	}
	return strings.TrimSuffix(schema, "}") + `,"$defs":{` + strings.Join(definitions, ",") + "}}"
}

func (s *schemas) of(typ symbol.Symbol) string { return s.labeled(typ, label{}) }

// label is what a schema says to people.
type label struct{ title, description string }

// or fills in what is missing.
func (l label) or(title, description string) label {
	return label{cmp.Or(l.title, title), cmp.Or(l.description, description)}
}

// on adds a label to a schema.
func (l label) on(schema string) string {
	const inNanoseconds = `,"description":"nanoseconds"`
	if l.description != "" && strings.Contains(schema, inNanoseconds) {
		schema = strings.Replace(schema, inNanoseconds, "", 1)
		l.description += " (in nanoseconds)"
	}
	var parts []string
	if l.title != "" && schema != "{}" {
		parts = append(parts, `"title":`+quote(l.title))
	}
	if l.description != "" {
		parts = append(parts, `"description":`+quote(l.description))
	}
	if rest := schema[1 : len(schema)-1]; rest != "" {
		parts = append(parts, rest)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// labeled is of with another label than that of the type, as far as it has one.
func (s *schemas) labeled(typ symbol.Symbol, l label) string {
	switch typ := typ.(type) {
	case *symbol.ConstraintSymbol:
		// JSON Schema can't say what the constraint checks.
		return s.labeled(typ.BaseType, l.or(typ.Name, s.descriptionOf(typ.FilePath, typ.Name)))
	case *symbol.EnumSymbol:
		l = l.or(typ.Name, s.descriptionOf(typ.FilePath, typ.Name))
		return l.on(`{"type":"string","enum":` + s.values(typ) + "}")
	case *symbol.UnionSymbol:
		return l.or(typ.Name, s.descriptionOf(typ.FilePath, typ.Name)).on(s.union(typ))
	case *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
		def := symbol.StructDefinition(typ)
		if !isRecursive(def) {
			return s.structure(def, l)
		}
	}
	return l.on(s.unlabeled(typ))
}

// structure describes a struct.
func (s *schemas) structure(def *symbol.StructDefSymbol, l label) string {
	if symbol.IsJSON(def) {
		return label{description: l.description}.on("{}")
	}
	return l.or(def.String(), s.descriptionOf(def.FilePath, def.Name)).on(s.object(s.structFields(def)))
}

func (s *schemas) unlabeled(typ symbol.Symbol) string {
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

func (s *schemas) union(typ *symbol.UnionSymbol) string {
	var variants []string
	for _, variant := range s.variants(typ) {
		variants = append(variants, s.of(variant))
	}
	return `{"anyOf":[` + strings.Join(variants, ",") + "]}"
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

func (s *schemas) object(fields []shapeField) string {
	var b strings.Builder
	b.WriteString(`{"type":"object","properties":{`)
	var required []string
	for i, field := range fields {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(quote(field.name) + ":" + s.labeled(field.typ, label{description: s.description(field.annotated)}))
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
