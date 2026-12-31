package il

import (
	"caja-cli/internal/pipeline/analyzer/symbol"
)

// A reflection.Value holds a value for code that doesn't know its type, such as
// a library that keeps many of them. Shape.hold makes one, and
// FunctionShape.callHeld calls a function with them. The value never went
// through JSON, so that is much faster than FunctionShape.call.

const (
	heldType  = Named(symbol.ReflectionModule + ".Value")
	heldField = "held"
)

// holdFunction returns the function behind Shape.hold.
func (g *generator) holdFunction(typ symbol.Symbol) *Function {
	name := "reflection.hold " + typeKey(typ)
	if function, ok := g.helpers[name]; ok {
		return function
	}
	function := &Function{Name: unique(g.names, "reflection.hold."+readerName(typ)), Result: g.builtinStruct(readingType)}
	g.helpers[name] = function
	g.module.Functions = append(g.module.Functions, function)
	g.enter(function, nil)
	g.current.hidden = true
	value := g.parameter("value", Any)
	if found := symbol.NotShareable(typ); found != nil {
		// Others may keep it in shared memory.
		g.returnProblem(g.text("only data can be held, and " + found.String() + " isn't"))
	} else {
		g.returnReading(g.hold(value, typ))
	}
	g.leave()
	return function
}

// hold makes a reflection.Value of a value.
func (g *generator) hold(value string, typ symbol.Symbol) string {
	held := g.newRegister("", g.builtinStruct(heldType))
	g.emit("struct", Register(held), Operand(heldType)+" "+Pairs([]string{"id", g.text(g.typeID(typ)), heldField, value}))
	return held
}

// callHeldFunction makes the function behind FunctionShape.callHeld.
func (g *generator) callHeldFunction(shaped shapedFunction) string {
	held := Array{g.builtinStruct(heldType)}
	closure, _ := g.callWith(shaped, ".callHeld", Map{String, held}, g.temporary,
		func(given string) string { return g.ensure(given, Any) },
		func(object string, i int) string {
			parameter := shaped.parameters[i]
			items := g.ensure(g.field(object, "[%"+g.text(parameter.name)+"]"), held)
			if list, ok := parameter.typ.(*symbol.ArraySymbol); ok {
				return g.heldItems(items, parameter.name, list.ElementSymbol())
			}
			first, one := g.newRegister("", Number), g.newRegister("", Number)
			g.emit("const", Register(first), "0")
			g.emit("const", Register(one), "1")
			isOne, ok := g.newRegister("", Boolean), g.newLabel("ok")
			g.emit("eq", Register(isOne), Register(g.native("array.len", items)), Register(one))
			g.emit("brtrue", Register(isOne), Target(string(ok)))
			g.returnProblem(g.text(parameter.name + ": expected one value"))
			g.place(ok)
			return g.field(g.heldItems(items, parameter.name, parameter.typ), "[%"+first+"]")
		})
	return closure
}

// heldItems takes the values out, if each has this type.
func (g *generator) heldItems(items, name string, typ symbol.Symbol) string {
	values := g.newRegister("values", Array{Any})
	g.emit("array", Register(values), List(nil))
	wanted := g.text(g.typeID(typ))
	g.count(items, func(_, item string) {
		fits, ok := g.newRegister("", Boolean), g.newLabel("ok")
		id := g.field(item, ".id")
		g.emit("eq", Register(fits), Register(id), Register(wanted))
		g.emit("brtrue", Register(fits), Target(string(ok)))
		g.returnProblem(g.concat(g.text(name+": expected "+g.typeID(typ)+", got "), id))
		g.place(ok)
		g.store(values, g.native("array.push", values, g.field(item, "."+heldField)))
	})
	return g.ensure(values, Array{g.typeFor(typ)})
}
