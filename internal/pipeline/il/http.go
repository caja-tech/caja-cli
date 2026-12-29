package il

import (
	"slices"
	"strings"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
)

// member is a function that belongs to a router or a client, such as
// router.get. The analyzer sees a field, but in IL neither has any.
type member struct {
	object ast.Expression
	typ    Basic
	// builtin does what the function does, and method is the HTTP method that
	// it takes as its second argument, if any.
	builtin, method string
	signature       *symbol.FunctionSymbol
}

// httpMethods can be used for a route and for a request.
var httpMethods = []string{"get", "post", "put", "delete", "patch"}

// httpMember tells whether an expression reads such a function.
func (g *generator) httpMember(n ast.Expression) (member, bool) {
	property, ok := n.(*ast.PropertyExpression)
	if !ok || !g.isPath(n) {
		return member{}, false
	}
	if _, isDot := g.analyzer.GetUFCSModulePath(property); isDot {
		return member{}, false
	}
	found, _ := g.symbolOf(property.Object)
	owner := withoutNil(found)
	if instance, ok := owner.(*symbol.StructInstanceSymbol); ok {
		owner = instance.Def
	}
	definition, ok := owner.(*symbol.StructDefSymbol)
	if !ok {
		return member{}, false
	}
	typ := g.typeFor(definition)
	if typ != Router && typ != Client {
		return member{}, false
	}
	name := property.Property.Value
	signature, ok := definition.Fields[name].Type.(*symbol.FunctionSymbol)
	if !ok || property.Safe {
		g.unsupported("'" + n.String() + "'")
	}
	m := member{object: property.Object, typ: typ.(Basic), signature: signature}
	switch {
	case slices.Contains(httpMethods, name) && typ == Router:
		m.builtin, m.method = "http.route", strings.ToUpper(name)
	case slices.Contains(httpMethods, name):
		m.builtin, m.method = "http.send", strings.ToUpper(name)
	case name == "static":
		m.builtin = "http.folder"
	case name == "use":
		m.builtin = "http.use"
	default:
		g.unsupported("'" + n.String() + "'")
	}
	return m, true
}

// callMember calls such a function with the arguments the program gives.
func (g *generator) callMember(m member, given []ast.Expression, target func(Type) string) string {
	object := g.operand(m.object, m.typ)
	typ := g.typeFor(m.signature).(Callable)
	return g.emitMember(m, object, g.arguments(given, m.signature, typ), target)
}

func (g *generator) emitMember(m member, object string, given []string, target func(Type) string) string {
	arguments := []string{object}
	if m.method != "" {
		method := g.newRegister("", String)
		g.emit("const", Register(method), Text(m.method))
		arguments = append(arguments, method)
	}
	arguments = append(arguments, given...)
	if s := signatures()[m.builtin][0]; len(arguments) < len(s.Parameters) {
		// A request without a body.
		body := g.newRegister("", String)
		g.emit("const", Register(body), Text(""))
		arguments = append(arguments, body)
	}
	return g.callBuiltin(m.builtin, signatures()[m.builtin][0], arguments, target)
}

// memberValue makes a function that keeps the router or the client.
func (g *generator) memberValue(m member, target func(Type) string) string {
	object := g.operand(m.object, m.typ)
	typ := g.typeFor(m.signature).(Callable)
	function := &Function{Name: g.functionName(m.builtin), Result: typ.Result}
	g.module.Functions = append(g.module.Functions, function)
	g.enter(function, nil)
	g.current.hidden = true
	held := g.current.capture("object", m.typ, Register(object))
	given := make([]string, len(typ.Parameters()))
	for i, parameter := range typ.Parameters() {
		given[i] = g.parameter("a"+string(rune('1'+i)), parameter)
	}
	if result := g.emitMember(m, held, given, g.temporary); result != "" {
		g.emit("ret", Register(result))
	}
	captured := g.current.captured
	g.leave()
	return g.closure(function, captured, target)
}

// listenFunction makes the function for http.listen. It puts the router's
// middleware around the handler of each route, so that the first one added is
// the outermost, and serves the result.
func (g *generator) listenFunction() *Function {
	if g.listen != nil {
		return g.listen
	}
	function := &Function{Name: unique(g.names, "http.listen"), Result: Nothing}
	g.listen = function
	g.module.Functions = append(g.module.Functions, function)
	g.enter(function, nil)
	g.current.hidden = true
	call := func(name string, arguments ...string) string {
		return g.callBuiltin(name, signatures()[name][0], arguments, g.temporary)
	}
	number := func(name string, value Operand) string {
		register := g.newRegister(name, Number)
		g.emit("const", Register(register), value)
		return register
	}
	// repeat counts a register up from 0 while it is below the end.
	repeat := func(name, end string, body func(index string)) {
		index, one, more := number(name, "0"), number("", "1"), g.newRegister("", Boolean)
		start, done := g.newLabel("next"), g.newLabel("done")
		g.current.jumps[start] = true
		g.place(start)
		g.emit("lt", Register(more), Register(index), Register(end))
		g.emit("brfalse", Register(more), Target(string(done)))
		body(index)
		g.emit("add", Register(index), Register(index), Register(one))
		g.emit("jmp", Target(string(start)))
		g.place(done)
	}

	router, port := g.parameter("router", Router), g.parameter("port", Number)
	handlers, layers := call("http.handlers", router), call("http.middleware", router)
	handlerType := g.typeIn(handlers).(Array).Item
	layerType := g.typeIn(layers).(Array).Item
	handler, layer := g.newRegister("handler", handlerType), g.newRegister("layer", layerType)
	last := g.newRegister("last", Number)
	count, layerCount := call("array.len", handlers), call("array.len", layers)
	repeat("i", count, func(i string) {
		g.emit("get", Register(handler), Path(handlers, []string{"[%" + i + "]"}))
		repeat("j", layerCount, func(j string) {
			// From the last one to the first.
			position, one := g.newRegister("", Number), number("", "1")
			g.emit("sub", Register(last), Register(layerCount), Register(one))
			g.emit("sub", Register(position), Register(last), Register(j))
			g.emit("get", Register(layer), Path(layers, []string{"[%" + position + "]"}))
			g.emit("callv", Register(handler), Call("%"+layer, []string{handler}))
		})
		g.emit("set", Path(handlers, []string{"[%" + i + "]"}), Register(handler))
	})
	call("http.serve", router, port, handlers)
	g.leave()
	return function
}
