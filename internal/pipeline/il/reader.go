package il

import (
	"strings"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
)

// A shape reads JSON with functions made here, one for each type that the JSON
// can have inside. Each takes a value that json.parse gave, and returns a
// reflection.Reading. There, the problem starts with where it is, seen from
// that value: "[2].price: expected a Number, got a String".

const readingType = Named("reflection.Reading")

// readFunction returns the function behind Shape.read.
func (g *generator) readFunction(typ symbol.Symbol) *Function {
	name := "reflection.read " + typeKey(typ)
	if function, ok := g.helpers[name]; ok {
		return function
	}
	reader := g.reader(typ)
	function := &Function{Name: unique(g.names, "reflection.read."+readerName(typ)), Result: g.builtinStruct(readingType)}
	g.helpers[name] = function
	g.module.Functions = append(g.module.Functions, function)
	g.enter(function, nil)
	g.current.hidden = true
	json := g.parseJSON(g.parameter("text", String))
	read := g.emitCall("call", Call("@"+reader.Name, []string{json}), readingType, g.temporary)
	g.returnReading(g.readValue(read, func(problem string) string {
		return g.native("json.tidy", problem)
	}))
	g.leave()
	return function
}

// callFunction makes the function behind FunctionShape.call: it reads the
// arguments and calls the function. Here, that may have captures.
func (g *generator) callFunction(shaped shapedFunction, target func(Type) string) (closure string, function *Function) {
	readers := make([]*Function, len(shaped.parameters))
	for i, parameter := range shaped.parameters {
		readers[i] = g.reader(parameter.typ)
	}
	return g.callWith(shaped, ".call", String, target,
		func(text string) string { return g.parseJSON(text) },
		func(object string, i int) string {
			return g.readField(object, shaped.parameters[i].name, "", readers[i])
		})
}

// callWith makes a function that finds the arguments for another one in what it
// takes, and calls it. open makes an object of that, and argument takes one
// from there.
func (g *generator) callWith(shaped shapedFunction, suffix string, takes Type, target func(Type) string, open func(given string) string, argument func(object string, index int) string) (closure string, function *Function) {
	parameters := shaped.parameters
	function = &Function{Name: g.functionName(shaped.name + suffix), Result: g.builtinStruct(readingType)}
	g.module.Functions = append(g.module.Functions, function)
	g.enter(function, nil)
	g.current.hidden = true
	object := g.readObject(open(g.parameter("given", takes)), shaped.name, parameters, "")
	arguments := make([]string, len(parameters))
	for i, parameter := range parameters {
		read := func() string { return g.ensure(argument(object, i), g.typeFor(parameter.typ)) }
		if !parameter.isOptional {
			arguments[i] = read()
			continue
		}
		arguments[i] = g.newRegister(parameter.name, g.typeFor(parameter.typ))
		missing, end := g.newLabel("missing"), g.newLabel("end")
		has := g.native("map.containsKey", object, g.text(parameter.name))
		g.emit("brfalse", Register(has), Target(string(missing)))
		g.store(arguments[i], read())
		g.emit("jmp", Target(string(end)))
		g.place(missing)
		g.store(arguments[i], shaped.defaultValue(parameter.name, arguments[:i]))
		g.place(end)
	}
	result := shaped.call(arguments)
	if result == "" {
		result = g.nothing(Any)
	}
	g.returnReading(result)
	captured := g.current.captured
	g.leave()
	return g.closure(function, captured, target), function
}

// shapedFunction is a function that a shape can call.
type shapedFunction struct {
	name       string
	parameters []shapeField
	// call calls it, and gives "" if it returns nothing.
	call         func(arguments []string) string
	defaultValue func(parameter string, before []string) string
}

// shapedFunction finds the function that a shape names.
func (g *generator) shapedFunction(n *ast.ShapeExpression, parameters []shapeField) shapedFunction {
	module := ""
	if n.Module != nil {
		found, _ := g.symbolOf(n.Module)
		module = found.(*symbol.ModuleSymbol).FilePath
	}
	// Inside of the new function, so that it captures what it needs.
	call := func(name string, given []string) string {
		var function *Function
		if module == "" {
			function = g.direct(name)
		} else {
			function = g.exported(module, name).function
		}
		instruction, callee, typ := "call", "@", Callable{}
		if function != nil {
			callee, typ = callee+function.Name, function.Type()
		} else {
			var register string
			if module == "" {
				register = g.variable(name, g.temporary)
			} else {
				register = g.member(module, name, g.temporary)
			}
			instruction, callee, typ = "callv", "%"+register, g.typeIn(register).(Callable)
		}
		arguments := make([]string, len(given))
		for i, register := range given {
			arguments[i] = g.ensure(register, typ.Parameters()[i])
		}
		return g.emitCall(instruction, Call(callee, arguments), typ.Result, g.temporary)
	}
	return shapedFunction{
		name:       n.Name.Value,
		parameters: parameters,
		call:       func(arguments []string) string { return call(n.Name.Value, arguments) },
		defaultValue: func(parameter string, before []string) string {
			return call(ast.DefaultName(n.Name.Value, parameter), before)
		},
	}
}

// reader returns the function that reads a type. Its body comes at the end of
// the program, because a type can have itself inside, and a constraint can be
// defined after the shape.
func (g *generator) reader(typ symbol.Symbol) *Function {
	key := "reader " + typeKey(typ)
	if function, ok := g.helpers[key]; ok {
		return function
	}
	function := &Function{Name: unique(g.names, "reflection.reader."+readerName(typ)), Result: g.builtinStruct(readingType)}
	g.helpers[key] = function
	g.module.Functions = append(g.module.Functions, function)
	g.unwritten = append(g.unwritten, func() {
		g.enter(function, nil)
		g.current.hidden = true
		g.returnReading(g.readAs(g.parameter("json", Any), typ))
		g.leave()
	})
	return function
}

// writeUnwritten writes the readers, which can ask for others.
func (g *generator) writeUnwritten() {
	for len(g.unwritten) > 0 {
		write := g.unwritten[0]
		g.unwritten = g.unwritten[1:]
		write()
	}
}

// readAs turns a JSON value into one of a type. If that isn't possible, the
// current function returns the problem.
func (g *generator) readAs(json string, typ symbol.Symbol) string {
	if what := symbol.Unreadable(typ); what != "" {
		g.returnProblem(g.text(": " + what + " can't be read from JSON"))
		return g.nothing(Any)
	}
	switch typ := typ.(type) {
	case *symbol.NullableSymbol:
		return g.readNullable(json, typ.Underlying)
	case *symbol.ArraySymbol:
		return g.readArray(json, typ.ElementSymbol())
	case *symbol.MapSymbol:
		return g.readMap(json, typ)
	case *symbol.EnumSymbol:
		values := g.texts(g.enumValues(typ))
		problem := g.native("json.choice", json, g.text(typ.Name), values)
		g.refuse(problem)
		return g.ensure(json, String)
	case *symbol.ConstraintSymbol:
		return g.readConstrained(json, typ)
	case *symbol.UnionSymbol:
		return g.readUnion(json, typ)
	case *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
		return g.readStruct(json, symbol.StructDefinition(typ))
	case *symbol.BasicSymbol:
		return g.readBasic(json, typ)
	}
	return json // of any type
}

func (g *generator) readBasic(json string, typ *symbol.BasicSymbol) string {
	// converted is for a type that JSON doesn't have.
	converted := func(from Type, what, builtin, example string) string {
		given := g.expect(json, from, what)
		value := g.native(builtin, given)
		valid := g.newLabel("valid")
		invalid := g.newLabel("invalid")
		g.emit("brnil", Register(value), Target(string(invalid)))
		g.emit("jmp", Target(string(valid)))
		g.place(invalid)
		g.returnProblem(g.concat(g.text(": "), g.native("json.show", json), g.text(" isn't "+what+". Write it like "+example)))
		g.place(valid)
		return g.ensure(value, NotNil(g.typeIn(value)))
	}
	switch typ.Type() {
	case environment.NUMBER_OBJ:
		return g.expect(json, Number, "a Number")
	case environment.STRING_OBJ:
		return g.expect(json, String, "a String")
	case environment.BOOLEAN_OBJ:
		return g.expect(json, Boolean, "a Boolean")
	case environment.DATE_OBJ:
		return converted(String, "a Date", "json.toDate", `"2026-12-28"`)
	case environment.INSTANT_OBJ:
		return converted(String, "an Instant", "json.toInstant", `"2026-12-28T13:40:00Z"`)
	case environment.DURATION_OBJ:
		return converted(Number, "a Duration", "json.toDuration", "1500000000, in whole nanoseconds")
	}
	return json
}

func (g *generator) readNullable(json string, typ symbol.Symbol) string {
	value := g.newRegister("value", OrNil(g.typeFor(typ)))
	ifNil, end := g.newLabel("nil"), g.newLabel("end")
	g.emit("brnil", Register(json), Target(string(ifNil)))
	g.store(value, g.readPart(json, typ))
	g.orNil(value, ifNil, end)
	return value
}

// readPart reads a part of a value with the function for its type. The steps
// lead to it: strings to join in front of a problem.
func (g *generator) readPart(json string, typ symbol.Symbol, steps ...string) string {
	read := g.emitCall("call", Call("@"+g.reader(typ).Name, []string{json}), readingType, g.temporary)
	value := g.readValue(read, func(problem string) string {
		return g.concat(append(steps, problem)...)
	})
	return g.ensure(value, g.typeFor(typ))
}

func (g *generator) readArray(json string, item symbol.Symbol) string {
	items := g.expect(json, Array{Any}, "an array")
	values := g.newRegister("values", Array{g.typeFor(item)})
	g.emit("array", Register(values), List(nil))
	g.count(items, func(index, given string) {
		position := g.newRegister("", String)
		g.emit("text", Register(position), Register(index))
		value := g.readPart(given, item, g.text("["), position, g.text("]"))
		g.store(values, g.native("array.push", values, value))
	})
	return values
}

func (g *generator) readMap(json string, typ *symbol.MapSymbol) string {
	object := g.expect(json, Map{String, Any}, "an object")
	wanted := g.typeFor(typ).(Map)
	values := g.newRegister("values", wanted)
	g.emit("map", Register(values), Pairs(nil))
	g.count(g.native("map.keys", object), func(_, name string) {
		quote := g.text(`"]`)
		step := []string{g.text(`["`), name, quote}
		value := g.readPart(g.field(object, "[%"+name+"]"), typ.Value, step...)
		key := name
		if wanted.Key == Number {
			key = g.native("json.toNumber", name)
			invalid, valid := g.newLabel("invalid"), g.newLabel("valid")
			g.emit("brnil", Register(key), Target(string(invalid)))
			g.emit("jmp", Target(string(valid)))
			g.place(invalid)
			g.returnProblem(g.concat(append(step, g.text(": this key isn't a Number as Caja writes it, such as 12.5"))...))
			g.place(valid)
			key = g.ensure(key, Number)
		}
		// A map with structs as keys only has the text that each gives.
		if symbol.StructDefinition(typ.Key) == nil {
			key = g.readPart(key, typ.Key, step...)
		}
		g.emit("set", Path(values, []string{"[%" + g.ensure(key, wanted.Key) + "]"}), Register(value))
	})
	return values
}

// count runs code for each item of an array.
func (g *generator) count(items string, each func(index, item string)) {
	index, one := g.newRegister("index", Number), g.newRegister("", Number)
	g.emit("const", Register(index), "0")
	g.emit("const", Register(one), "1")
	length := g.native("array.len", items)
	more := g.newRegister("", Boolean)
	next, done := g.newLabel("next"), g.newLabel("done")
	g.current.jumps[next] = true
	g.place(next)
	g.emit("lt", Register(more), Register(index), Register(length))
	g.emit("brfalse", Register(more), Target(string(done)))
	each(index, g.field(items, "[%"+index+"]"))
	g.emit("add", Register(index), Register(index), Register(one))
	g.emit("jmp", Target(string(next)))
	g.place(done)
}

func (g *generator) readConstrained(json string, typ *symbol.ConstraintSymbol) string {
	predicate := g.predicateOf(typ)
	value := g.readPart(json, typ.BaseType)
	accepted, valid := g.newRegister("", Boolean), g.newLabel("valid")
	g.emit("call", Register(accepted), Call("@"+predicate.Name, []string{g.ensure(value, predicate.Parameters[0].Type)}))
	g.emit("brtrue", Register(accepted), Target(string(valid)))
	g.returnProblem(g.concat(g.text(": "), g.native("json.show", json), g.text(" isn't a valid "+typ.Name)))
	g.place(valid)
	return value
}

// readUnion reads the one struct that fits.
func (g *generator) readUnion(json string, typ *symbol.UnionSymbol) string {
	g.expect(json, Map{String, Any}, "an object for "+typ.Name)
	value, fits, reasons := g.newRegister("value", Any), g.newRegister("fits", OrNil(String)), g.newRegister("reasons", String)
	g.emit("const", Register(value), "nil")
	g.emit("const", Register(fits), "nil")
	g.emit("const", Register(reasons), Text(": it isn't a "+typ.Name))
	for i, variant := range g.variants(typ) {
		name := symbol.StructDefinition(variant).String()
		read := g.emitCall("call", Call("@"+g.reader(variant).Name, []string{json}), readingType, g.temporary)
		problem := g.field(read, ".problem")
		fit, first, next := g.newLabel("fits"), g.newLabel("first"), g.newLabel("next")
		g.emit("brnil", Register(problem), Target(string(fit)))
		separator := "; as a "
		if i == 0 {
			separator = ": as a "
		}
		tidy := g.native("json.tidy", g.ensure(problem, String))
		g.emit("concat", Register(reasons), Register(reasons), Register(g.text(separator+name+", ")), Register(tidy))
		g.emit("jmp", Target(string(next)))
		g.place(fit)
		g.emit("brnil", Register(fits), Target(string(first)))
		g.returnProblem(g.concat(g.text(": it can be more than one "+typ.Name+": "), g.ensure(fits, String), g.text(" and "+name)))
		g.place(first)
		g.emit("const", Register(fits), Text(name))
		g.emit("copy", Register(value), Register(g.field(read, ".value")))
		g.place(next)
	}
	none, one := g.newLabel("none"), g.newLabel("one")
	g.emit("brnil", Register(fits), Target(string(none)))
	g.emit("jmp", Target(string(one)))
	g.place(none)
	g.returnProblem(reasons)
	g.place(one)
	return value
}

func (g *generator) readStruct(json string, def *symbol.StructDefSymbol) string {
	if symbol.IsJSON(def) {
		return g.shapeStruct("reflection.JSON", g.temporary, []string{"text", g.native("http.toJSON", json)})
	}
	fields := g.structFields(def)
	object := g.readObject(json, def.String(), fields, ": ")
	typ := g.typeFor(def).(Named)
	var values []string
	for _, field := range fields {
		value := g.readField(object, field.name, ".", g.reader(field.typ))
		values = append(values, field.name, g.ensure(value, g.structs[typ][field.name]))
	}
	values = g.emptyHidden(typ, values)
	register := g.newRegister("", typ)
	g.emit("struct", Register(register), Operand(typ)+" "+Pairs(values))
	return register
}

// readObject returns an object with the wanted fields, and no others.
func (g *generator) readObject(json, owner string, fields []shapeField, prefix string) string {
	var required, optional []string
	for _, field := range fields {
		if field.isOptional {
			optional = append(optional, field.name)
		} else {
			required = append(required, field.name)
		}
	}
	problem := g.native("json.fields", json, g.text(owner), g.texts(required), g.texts(optional))
	g.refuseAt(problem, prefix)
	return g.ensure(json, Map{String, Any})
}

// readField reads a field, whose name comes after dot in a problem.
func (g *generator) readField(object, name, dot string, reader *Function) string {
	given := g.field(object, "[%"+g.text(name)+"]")
	read := g.emitCall("call", Call("@"+reader.Name, []string{given}), readingType, g.temporary)
	return g.readValue(read, func(problem string) string {
		return g.concat(g.text(dot+name), problem)
	})
}

// --- small steps ---

func (g *generator) native(name string, arguments ...string) string {
	return g.callBuiltin(name, signatures()[name][0], arguments, g.temporary)
}

func (g *generator) concat(parts ...string) string {
	if len(parts) == 1 {
		return parts[0]
	}
	register := g.newRegister("", String)
	operands := []Operand{Register(register)}
	for _, part := range parts {
		operands = append(operands, Register(part))
	}
	g.emit("concat", operands...)
	return register
}

func (g *generator) texts(values []string) string {
	registers := make([]string, len(values))
	for i, value := range values {
		registers[i] = g.text(value)
	}
	register := g.newRegister("", Array{String})
	g.emit("array", Register(register), List(registers))
	return register
}

func (g *generator) nothing(typ Type) string {
	register := g.newRegister("", OrNil(typ))
	g.emit("const", Register(register), "nil")
	return register
}

// field reads one step from a register.
func (g *generator) field(root, step string) string {
	var typ Type
	switch t := g.typeIn(root).(type) {
	case Array:
		typ = t.Item
	case Map:
		typ = t.Value
	case Named:
		typ = g.structs[t][strings.TrimPrefix(step, ".")]
	}
	register := g.newRegister("", typ)
	g.emit("get", Register(register), Path(root, []string{step}))
	return register
}

// parseJSON returns the value in a text, whatever its type.
func (g *generator) parseJSON(text string) string {
	g.refuse(g.native("json.problem", text), "")
	return g.native("json.parse", text)
}

// expect returns a JSON value with its type, if it has the wanted one.
func (g *generator) expect(json string, wanted Type, what string) string {
	matches, ok := g.newRegister("", Boolean), g.newLabel("ok")
	g.emit("is", Register(matches), Register(json), Operand(wanted.String()))
	g.emit("brtrue", Register(matches), Target(string(ok)))
	g.returnProblem(g.concat(g.text(": "), g.native("json.expected", g.text(what), json)))
	g.place(ok)
	return g.ensure(json, wanted)
}

// refuse returns a problem, unless it is nil.
func (g *generator) refuse(problem string, prefix ...string) {
	if len(prefix) == 0 {
		prefix = []string{": "}
	}
	g.refuseAt(problem, prefix[0])
}

func (g *generator) refuseAt(problem, prefix string) {
	none := g.newLabel("ok")
	g.emit("brnil", Register(problem), Target(string(none)))
	text := g.ensure(problem, String)
	if prefix != "" {
		text = g.concat(g.text(prefix), text)
	}
	g.returnProblem(text)
	g.place(none)
}

// readValue returns the value of a reading. If that has a problem, the current
// function returns it with what at adds to it.
func (g *generator) readValue(read string, at func(problem string) string) string {
	problem, ok := g.field(read, ".problem"), g.newLabel("ok")
	g.emit("brnil", Register(problem), Target(string(ok)))
	g.returnProblem(at(g.ensure(problem, String)))
	g.place(ok)
	return g.field(read, ".value")
}

func (g *generator) returnReading(value string) {
	g.returnBoth(value, g.nothing(String))
}

func (g *generator) returnProblem(problem string) {
	g.returnBoth(g.nothing(Any), problem)
}

func (g *generator) returnBoth(value, problem string) {
	register := g.newRegister("", readingType)
	g.emit("struct", Register(register), Operand(readingType)+" "+Pairs([]string{"value", value, "problem", problem}))
	g.emit("ret", Register(register))
}

// readerName describes a type for the name of its reader.
func readerName(typ symbol.Symbol) string {
	switch typ := typ.(type) {
	case *symbol.NullableSymbol:
		return "maybe." + readerName(typ.Underlying)
	case *symbol.ArraySymbol:
		return "array." + readerName(typ.ElementSymbol())
	case *symbol.MapSymbol:
		return "map." + readerName(typ.Value)
	case *symbol.FunctionSymbol:
		return "function"
	}
	return strings.Trim(moduleName(typ.String()+"."), "_")
}

// typeKey identifies a type, also if another module has one with its name.
func typeKey(typ symbol.Symbol) string {
	return typeName(typ, func(path, name string) string { return path + ":" + name })
}

// typeID is a typeKey that a program can see, such as "[shop.Order]".
func (g *generator) typeID(typ symbol.Symbol) string {
	return typeName(typ, func(path, name string) string {
		if file := g.units[path]; file != nil {
			path = file.moduleName
		}
		return strings.TrimPrefix(path+"."+name, ".")
	})
}

// typeName writes a type, with the names that declared gives.
func typeName(typ symbol.Symbol, declared func(path, name string) string) string {
	typeKey := func(typ symbol.Symbol) string { return typeName(typ, declared) }
	switch typ := typ.(type) {
	case *symbol.NullableSymbol:
		return "(" + typeKey(typ.Underlying) + ")?"
	case *symbol.ArraySymbol:
		return "[" + typeKey(typ.ElementSymbol()) + "]"
	case *symbol.MapSymbol:
		return "map[" + typeKey(typ.Key) + "]" + typeKey(typ.Value)
	case *symbol.EnumSymbol:
		return declared(typ.FilePath, typ.Name)
	case *symbol.ConstraintSymbol:
		return declared(typ.FilePath, typ.Name)
	case *symbol.UnionSymbol:
		return declared(typ.FilePath, typ.Name)
	case *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
		def := symbol.StructDefinition(typ)
		arguments := make([]string, len(def.InstantiatedTypes))
		for i, argument := range def.InstantiatedTypes {
			arguments[i] = typeKey(argument)
		}
		name := declared(def.FilePath, def.Name)
		if len(arguments) == 0 {
			return name
		}
		return name + "<" + strings.Join(arguments, ", ") + ">"
	}
	return typ.String()
}
