package il

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
)

// builtinTable lists every built-in with its type. The runtime reads the same
// file.
//
//go:embed builtins.txt
var builtinTable string

// signature is the type of a built-in. Its named types are type variables,
// except for the structs of the http module, whose names have a dot.
type signature struct {
	Parameters []Type
	Result     Type
	// Effects are what a system call needs. A pure built-in has none.
	Effects []string
}

// signatures holds the lines of the table by the name of the built-in.
var signatures = sync.OnceValue(func() map[string][]signature {
	found := map[string][]signature{}
	for line := range strings.Lines(builtinTable) {
		line, _, _ = strings.Cut(line, ";")
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		p := &signatureParser{line: line, rest: line}
		name := p.word()
		var s signature
		p.expect("(")
		for !p.eat(")") {
			s.Parameters = append(s.Parameters, p.typ())
			p.eat(",")
		}
		p.expect("->")
		s.Result = p.typ()
		if p.eat("needs ") {
			s.Effects = append(s.Effects, p.word())
			for p.eat(",") {
				s.Effects = append(s.Effects, p.word())
			}
		}
		if p.rest != "" {
			p.fail()
		}
		found[name] = append(found[name], s)
	}
	return found
})

// signatureParser reads a line of the table. The table is a part of this
// program, so a mistake in it is a bug.
type signatureParser struct{ line, rest string }

func (p *signatureParser) fail() {
	panic(fmt.Sprintf("builtins.txt: can't read %q at %q", p.line, p.rest))
}

func (p *signatureParser) eat(text string) bool {
	rest, ok := strings.CutPrefix(strings.TrimSpace(p.rest), text)
	if ok {
		p.rest = strings.TrimSpace(rest)
	}
	return ok
}

func (p *signatureParser) expect(text string) {
	if !p.eat(text) {
		p.fail()
	}
}

func (p *signatureParser) word() string {
	end := strings.IndexFunc(p.rest, func(r rune) bool {
		return r != '.' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
	})
	if end < 0 {
		end = len(p.rest)
	}
	word := p.rest[:end]
	if word == "" {
		p.fail()
	}
	p.rest = strings.TrimSpace(p.rest[end:])
	return word
}

func (p *signatureParser) typ() Type {
	var typ Type
	if p.eat("[") {
		typ = Array{p.typ()}
		p.expect("]")
	} else if p.eat("(") {
		typ = p.typ()
		p.expect(")")
	} else if p.eat("map[") {
		key := p.typ()
		p.expect("]")
		return Map{key, p.typ()}
	} else {
		switch word := p.word(); Basic(word) {
		case Number, String, Boolean, Date, Instant, Duration, Any, Nothing, Router, Client, Limiter, Tools, Pass:
			typ = Basic(word)
		case "fn":
			p.expect("(")
			var parameters []Type
			for !p.eat(")") {
				parameters = append(parameters, p.typ())
				p.eat(",")
			}
			p.expect("->")
			return NewCallable(parameters, p.typ())
		case "Shared":
			p.expect("<")
			typ = Shared{p.typ()}
			p.expect(">")
		default:
			typ = Named(word)
		}
	}
	if p.eat("?") {
		return OrNil(typ)
	}
	return typ
}

// variables says what the type variables of a signature stand for.
type typeVariables map[Named]Type

func isStruct(name Named) bool { return strings.Contains(string(name), ".") }

// substitute replaces the type variables in a type. It fails if one isn't
// known yet.
func (v typeVariables) substitute(typ Type) (Type, bool) {
	switch t := typ.(type) {
	case Named:
		if isStruct(t) {
			return t, true
		}
		found, ok := v[t]
		return found, ok
	case Array:
		item, ok := v.substitute(t.Item)
		return Array{item}, ok
	case Shared:
		value, ok := v.substitute(t.Value)
		return Shared{value}, ok
	case Map:
		key, hasKey := v.substitute(t.Key)
		value, hasValue := v.substitute(t.Value)
		return Map{key, value}, hasKey && hasValue
	}
	return typ, true
}

// infer finds out what variables stand for from the type of an argument. Where
// that says nothing, they stand for any value.
func (v typeVariables) infer(wanted, given Type) {
	switch w := wanted.(type) {
	case Named:
		if _, known := v[w]; !known && !isStruct(w) {
			v[w] = given
		}
	case Array:
		item := Type(Any)
		if array, ok := NotNil(given).(Array); ok {
			item = array.Item
		}
		v.infer(w.Item, item)
	case Shared:
		v.infer(w.Value, given.(Shared).Value)
	case Map:
		key, value := Type(Any), Type(Any)
		if m, ok := NotNil(given).(Map); ok {
			key, value = m.Key, m.Value
		}
		v.infer(w.Key, key)
		v.infer(w.Value, value)
	}
}

// mathConstants have all the digits a Number keeps.
var mathConstants = map[string]Operand{
	"E":      "2.718281828459045235360287471352662",
	"LN2":    "0.6931471805599453094172321214581766",
	"LN10":   "2.302585092994045684017991454684364",
	"LOG2E":  "1.442695040888963407359924681001892",
	"LOG10E": "0.4342944819032518276511289189166051",
	"PI":     "3.141592653589793238462643383279503",
	"SQRT2":  "1.414213562373095048801688724209698",
}

// responseStatus holds the helpers that only choose a status.
var responseStatus = map[string]Operand{
	"http.ok": "200", "http.badRequest": "400", "http.notFound": "404", "http.serverError": "500",
}

// builtin compiles a call of a built-in.
func (g *generator) builtin(module, function string, given []ast.Expression, target func(Type) string) string {
	name := module + "." + function
	switch {
	case name == "js.raw":
		// The analyzer has checked that it is a literal with valid JavaScript.
		return g.evaluate(given[0], target(String))
	case name == "program.testFiles":
		register := target(OrNil(Number))
		g.emitWith(name, "const", Register(register), g.testFiles)
		return register
	case name == "cast.to":
		return g.cast(given[0], given[1], target)
	case isResponse(name):
		return g.response(name, g.responseArguments(name, given), target)
	case module == symbol.OptionsModule:
		g.noteOption(function, given[0])
	case name == "string.format":
		if format, ok := given[0].(*ast.StringLiteral); ok && !isValidFormat(format.Value) {
			g.fail("invalid format '%s': it needs exactly one of %%s, %%v, %%d, %%f and %%t", format.Value)
		}
	}
	helper, isHelper := g.helper(name)
	candidates, ok := signatures()[name]
	if !ok && !isHelper {
		g.unsupported(name)
	}
	container, _ := g.symbolOf(first(given))
	arguments := make([]string, len(given))
	for i, argument := range given {
		if missing, ok := argument.(*ast.DefaultArgument); ok {
			argument = g.analyzer.FunctionOf(missing.Function).Parameters[i].Default
		}
		arguments[i] = g.evaluateAs(argument, g.builtinParameter(module, function, i, container), "")
		if arguments[i] == "" {
			g.unsupported("using the result of a function that returns nothing")
		}
	}
	if isHelper {
		for i, parameter := range helper.Parameters {
			arguments[i] = g.ensure(arguments[i], parameter.Type)
		}
		return g.emitCall("call", Call("@"+helper.Name, arguments), helper.Result, target)
	}
	if m, ok := withoutNil(container).(*symbol.MapSymbol); ok && name == "map.keys" {
		if key, ok := g.typeFor(m.Key).(Named); ok {
			g.fail("map.keys can't return the keys of this map: it only keeps the text that each %s gives as its key", key)
		}
	}
	return g.callBuiltin(name, candidates[0], arguments, target)
}

func first(given []ast.Expression) ast.Expression {
	if len(given) == 0 {
		return nil
	}
	return given[0]
}

// builtinParameter returns what the analyzer knows about a parameter, if that
// helps to evaluate the argument: an empty literal gets its type from it.
func (g *generator) builtinParameter(module, function string, index int, container symbol.Symbol) symbol.Symbol {
	functions, _, _ := symbol.GetStandardModule(module)
	found, ok := functions[function].(*symbol.FunctionSymbol)
	if !ok || index == 0 && len(found.TypeParameters) > 0 {
		return nil
	}
	switch parameter := found.ParamTypes()[index].(type) {
	case *symbol.GenericSymbol:
		if module == "array" {
			return partOf(container, nil)
		}
	case *symbol.ArraySymbol:
		if len(found.TypeParameters) > 0 {
			return container
		}
		return parameter
	case *symbol.MapSymbol:
		if len(found.TypeParameters) == 0 {
			return parameter
		}
	}
	return nil
}

// callBuiltin calls a built-in with arguments of the types its signature
// wants, or that at least can turn out to have them.
func (g *generator) callBuiltin(name string, s signature, arguments []string, target func(Type) string) string {
	variables := typeVariables{}
	for i, parameter := range s.Parameters {
		variables.infer(parameter, g.typeIn(arguments[i]))
		wanted, _ := variables.substitute(parameter)
		if _, isMap := s.Parameters[0].(Map); isMap && i == 1 {
			arguments[i] = g.key(arguments[i], wanted)
		} else {
			arguments[i] = g.ensure(arguments[i], wanted)
		}
	}
	instruction := "native"
	if len(s.Effects) > 0 {
		instruction = "sys"
		for _, effect := range s.Effects {
			g.needs[effect] = true
		}
		if slices.Contains(s.Effects, "http") {
			// The runtime makes and reads both, so it wants to know them.
			g.builtinStruct("http.Request")
			g.builtinStruct("http.Response")
		}
	}
	result, _ := variables.substitute(s.Result)
	return g.emitCall(instruction, Call(name, arguments), result, target)
}

// builtinValue gives a constant, or a function that calls a built-in.
func (g *generator) builtinValue(module, name string, target func(Type) string) string {
	if digits, ok := mathConstants[name]; ok && module == "math" {
		register := target(Number)
		g.emitWith("math."+name, "const", Register(register), digits)
		return register
	}
	fullName := module + "." + name
	if helper, ok := g.helper(fullName); ok {
		return g.closure(helper, nil, target)
	}
	functions, _, _ := symbol.GetStandardModule(module)
	_, hasType := functions[name].(*symbol.FunctionSymbol)
	candidates := signatures()[fullName]
	if !hasType || len(candidates) != 1 {
		// The analyzer doesn't know the type of the others.
		g.unsupported(fullName + " as a value")
	}
	function, ok := g.wrappers[fullName]
	if !ok {
		// It has no location, so the calls that an error lists skip it.
		variables := typeVariables{}
		s := candidates[0]
		for _, parameter := range s.Parameters {
			variables.infer(parameter, Any)
		}
		result, _ := variables.substitute(s.Result)
		function = &Function{Name: unique(g.names, fullName), Result: result}
		g.wrappers[fullName] = function
		g.module.Functions = append(g.module.Functions, function)
		g.enter(function, nil)
		g.current.hidden = true
		arguments := make([]string, len(s.Parameters))
		for i, parameter := range s.Parameters {
			typ, _ := variables.substitute(parameter)
			arguments[i] = g.parameter(fmt.Sprintf("a%d", i+1), typ)
		}
		if result := g.callBuiltin(fullName, s, arguments, g.temporary); result != "" {
			g.emit("ret", Register(result))
		}
		g.leave()
	}
	return g.closure(function, nil, target)
}

// cast compiles cast.to: a conversion if there is one to the fallback's type,
// otherwise a test whether the value has it.
func (g *generator) cast(value, fallback ast.Expression, target func(Type) string) string {
	source := g.castSource(value)
	other := g.value(fallback)
	wanted := g.typeIn(other)
	if wanted == Any || wanted != NotNil(wanted) {
		g.unsupported("cast.to with a fallback that can be nil or of any type")
	}
	for _, s := range signatures()["cast.to"] {
		if s.Result == wanted {
			return g.callBuiltin("cast.to", s, []string{source, other}, target)
		}
	}
	register := g.newRegister("", wanted)
	given := g.typeIn(source)
	if g.assignable(given, wanted) {
		g.emit("copy", Register(register), Register(source))
		return register
	}
	if !g.canBe(given, wanted) {
		g.emit("copy", Register(register), Register(other))
		return register
	}
	matches, useFallback, end := g.newRegister("", Boolean), g.newLabel("fallback"), g.newLabel("end")
	g.emit("is", Register(matches), Register(source), Operand(wanted.String()))
	g.emit("brfalse", Register(matches), Target(string(useFallback)))
	g.emit("check", Register(register), Register(source), Operand(wanted.String()))
	g.emit("jmp", Target(string(end)))
	g.place(useFallback)
	g.emit("copy", Register(register), Register(other))
	g.place(end)
	return register
}

// castSource evaluates what cast.to converts. The program has said what to use
// instead, so there a missing key is no error.
func (g *generator) castSource(value ast.Expression) string {
	if _, done := g.replaced[value]; !done && g.isPath(value) {
		if _, isMember := g.httpMember(value); !isMember {
			return g.readPath(value, tolerant, g.temporary)
		}
	}
	return g.value(value)
}

// canBe tells whether a value of type given can turn out to have type wanted.
// The verifier rejects a test that always fails.
func (g *generator) canBe(given, wanted Type) bool {
	given, wanted = NotNil(given), NotNil(wanted)
	if given == Any || g.assignable(given, wanted) {
		return true
	}
	switch from := given.(type) {
	case Array:
		to, ok := wanted.(Array)
		return ok && g.canBe(from.Item, to.Item)
	case Map:
		to, ok := wanted.(Map)
		return ok && g.canBe(from.Key, to.Key) && g.canBe(from.Value, to.Value)
	case Named:
		to, ok := wanted.(Named)
		return ok && slices.ContainsFunc(g.members(from), func(member Named) bool {
			return slices.Contains(g.members(to), member)
		})
	}
	return false
}

// members returns the structs a named type stands for.
func (g *generator) members(name Named) []Named {
	if variants, ok := g.unions[name]; ok {
		return variants
	}
	return []Named{name}
}

// isResponse tells whether a built-in makes an http.Response.
func isResponse(name string) bool {
	return name == "http.text" || name == "http.json" || responseStatus[name] != ""
}

// responseArguments evaluates what such a built-in gets.
func (g *generator) responseArguments(name string, given []ast.Expression) []string {
	arguments := make([]string, len(given))
	for i, argument := range given {
		switch {
		case i < len(given)-1:
			arguments[i] = g.operand(argument, Number)
		case name == "http.json":
			arguments[i] = g.value(argument)
		default:
			arguments[i] = g.operand(argument, String)
		}
	}
	return arguments
}

// responseFunction makes a function that does what such a built-in does, for a
// program that uses it as a value.
func (g *generator) responseFunction(name string) *Function {
	function := g.addHelper(name, g.builtinStruct("http.Response"))
	var arguments []string
	if responseStatus[name] == "" {
		arguments = append(arguments, g.parameter("status", Number))
	}
	body := Type(String)
	if name == "http.json" {
		body = Any
	}
	arguments = append(arguments, g.parameter("body", body))
	g.emit("ret", Register(g.response(name, arguments, g.temporary)))
	g.leave()
	return function
}

// response makes an http.Response.
func (g *generator) response(name string, arguments []string, target func(Type) string) string {
	status, body := arguments[0], arguments[len(arguments)-1]
	if code, ok := responseStatus[name]; ok {
		status = g.newRegister("", Number)
		g.emit("const", Register(status), code)
	}
	typ := g.builtinStruct("http.Response")
	var headers []string
	if name == "http.json" {
		body = g.callBuiltin("http.toJSON", signatures()["http.toJSON"][0], []string{body}, g.temporary)
		name, value := g.newRegister("", String), g.newRegister("", String)
		g.emit("const", Register(name), Text("Content-Type"))
		g.emit("const", Register(value), Text("application/json"))
		headers = []string{"%" + name, value}
	}
	headerMap := g.newRegister("", Map{String, String})
	g.emit("map", Register(headerMap), Pairs(headers))
	register := target(typ)
	fields := []string{"status", status, "headers", headerMap, "body", body}
	g.emit("struct", Register(register), Operand(typ.String())+" "+Pairs(fields))
	return register
}

// builtinFields holds the fields of the structs that built-in modules declare,
// in the order they are shown.
var builtinFields = map[Named][]string{
	"http.Request":             {"method", "path", "pathParams", "query", "queryAll", "headers", "headersAll", "body", "ip"},
	"http.Response":            {"status", "headers", "body"},
	"reflection.Shape":         {"name", "id", "parts", "fields", "schema", "read", "hold", "inside"},
	"reflection.FunctionShape": {"name", "parameters", "result", "resultId", "effects", "schema", "call", "callHeld"},
	"reflection.Field":         {"name", "kind", "id"},
	"reflection.Reading":       {"value", "problem"},
	"reflection.Part":          {"path", "id", "json", "value"},
	"reflection.Constant":      {"name", "kind", "value"},
	"reflection.JSON":          {"text"},
	"reflection.Value":         {"id"},
	"mcp.Tool":                 {"name", "description", "schema", "isReadOnly", "call"},
	"mcp.Answer":               {"text", "data", "isError"},
}

// builtinStruct returns a struct of a built-in module, and declares it the
// first time.
func (g *generator) builtinStruct(typ Named) Named {
	if g.builtinStructs[typ] {
		return typ
	}
	g.builtinStructs[typ] = true
	g.structs[typ] = map[string]Type{}
	module, name, _ := strings.Cut(string(typ), ".")
	_, types, _ := symbol.GetStandardModule(module)
	fields := types[name].(*symbol.StructDefSymbol).Fields
	if len(fields) != len(builtinFields[typ]) {
		panic("builtinFields doesn't list the fields of " + string(typ) + ": " + fmt.Sprint(slices.Sorted(maps.Keys(fields))))
	}
	declaration := TypeDeclaration{Name: typ}
	for _, field := range builtinFields[typ] {
		g.structs[typ][field] = g.typeFor(fields[field].Type)
		declaration.Fields = append(declaration.Fields, Variable{Name: field, Type: g.structs[typ][field]})
	}
	if hidden := hiddenField(typ); hidden != nil {
		g.structs[typ][hidden.Name] = hidden.Type
		declaration.Hidden = hidden
	}
	g.module.Types = append(g.module.Types, declaration)
	return typ
}

// isValidFormat tells whether string.format accepts a format. The runtime has
// the same rules, for a format that isn't known here.
func isValidFormat(format string) bool {
	count := 0
	for {
		_, rest, found := strings.Cut(format, "%")
		if !found {
			return count == 1
		}
		if format, found = strings.CutPrefix(rest, "%"); found {
			continue
		}
		rest = strings.TrimPrefix(rest, "-")
		size := func() (digits string, ok bool) {
			end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
			if end < 0 {
				return "", false
			}
			digits, rest = rest[:end], rest[end:]
			n, err := strconv.Atoi(digits)
			return digits, digits == "" || err == nil && n <= 1000
		}
		rest, hasPlus := strings.CutPrefix(rest, "+")
		hasZeros := strings.HasPrefix(rest, "0")
		if _, ok := size(); !ok {
			return false
		}
		rest, hasDecimals := strings.CutPrefix(rest, ".")
		if hasDecimals {
			if digits, ok := size(); !ok || digits == "" {
				return false
			}
		}
		if rest == "" {
			return false
		}
		switch rest[0] {
		case 'f':
		case 'd':
			if hasDecimals {
				return false
			}
		case 's', 'v', 't':
			if hasDecimals || hasPlus || hasZeros {
				return false
			}
		default:
			return false
		}
		count++
		format = rest[1:]
	}
}
