package il

import (
	"slices"

	"caja-cli/internal/pipeline/analyzer/symbol"
)

// Shape.inside finds every value of a declared type inside of another value.
// Each type gets a function for what is in it, so a type can have itself
// inside:
//
//	(value, path, found) -> found, with what is in the value

const partType = Named(symbol.ReflectionModule + ".Part")

// insideFunction returns the function behind Shape.inside.
func (g *generator) insideFunction(typ symbol.Symbol) *Function {
	name := "reflection.inside " + typeKey(typ)
	if function, ok := g.helpers[name]; ok {
		return function
	}
	finder := g.partFinder(typ)
	function := &Function{Name: unique(g.names, "reflection.inside."+readerName(typ)), Result: finder.Result}
	g.helpers[name] = function
	g.module.Functions = append(g.module.Functions, function)
	g.enter(function, nil)
	g.current.hidden = true
	value := g.ensure(g.parameter("value", Any), g.typeFor(typ))
	none := g.newRegister("", finder.Result)
	g.emit("array", Register(none), List(nil))
	g.emit("ret", Register(g.emitCall("call", Call("@"+finder.Name, []string{value, g.text(""), none}), finder.Result, g.temporary)))
	g.leave()
	return function
}

// partFinder returns the function that finds what is in a value of a type.
func (g *generator) partFinder(typ symbol.Symbol) *Function {
	key := "parts " + typeKey(typ)
	if function, ok := g.helpers[key]; ok {
		return function
	}
	result := Array{g.builtinStruct(partType)}
	function := &Function{Name: unique(g.names, "reflection.parts."+readerName(typ)), Result: result}
	g.helpers[key] = function
	g.module.Functions = append(g.module.Functions, function)
	g.unwritten = append(g.unwritten, func() {
		g.enter(function, nil)
		g.current.hidden = true
		f := partSearch{g: g, value: g.parameter("value", g.typeFor(typ)), path: g.parameter("path", String), found: g.parameter("found", result)}
		f.inside(typ)
		g.emit("ret", Register(f.found))
		g.leave()
	})
	return function
}

// partSearch writes the code that looks at one value.
type partSearch struct {
	g *generator
	// The registers of the value, of where it is, and of what was found.
	value, path, found string
}

// inside looks at what is in a value of a declared type.
func (f partSearch) inside(typ symbol.Symbol) {
	g := f.g
	switch typ := typ.(type) {
	case *symbol.ConstraintSymbol:
		f.add(typ.BaseType)
	case *symbol.UnionSymbol:
		for _, variant := range g.variants(typ) {
			wanted := g.typeFor(variant)
			matches, next := g.newRegister("", Boolean), g.newLabel("next")
			g.emit("is", Register(matches), Register(f.value), Operand(wanted.String()))
			g.emit("brfalse", Register(matches), Target(string(next)))
			f.at(g.ensure(f.value, wanted)).add(variant)
			g.place(next)
		}
	case *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
		def := symbol.StructDefinition(typ)
		if symbol.IsJSON(def) {
			return
		}
		for _, field := range g.structFields(def) {
			if hasDeclared(field.typ) {
				f.at(g.field(f.value, "."+field.name), g.text("."+field.name)).add(field.typ)
			}
		}
	}
}

// add adds a value if its type is declared, and what is in it.
func (f partSearch) add(typ symbol.Symbol) {
	if !hasDeclared(typ) {
		return
	}
	g := f.g
	// A field of a generic struct has any type.
	f.value = g.ensure(f.value, g.typeFor(typ))
	switch typ := typ.(type) {
	case *symbol.NullableSymbol:
		isNil := g.newLabel("nil")
		g.emit("brnil", Register(f.value), Target(string(isNil)))
		f.at(g.ensure(f.value, NotNil(g.typeIn(f.value)))).add(typ.Underlying)
		g.place(isNil)
	case *symbol.ArraySymbol:
		g.count(f.value, func(index, item string) {
			position := g.newRegister("", String)
			g.emit("text", Register(position), Register(index))
			f.at(item, g.text("["), position, g.text("]")).add(typ.ElementSymbol())
		})
	case *symbol.MapSymbol:
		g.count(g.native("map.keys", f.value), func(_, key string) {
			name := g.newRegister("", String)
			g.emit("text", Register(name), Register(key))
			at := f.at(g.field(f.value, "[%"+key+"]"), g.text(`["`), name, g.text(`"]`))
			at.add(typ.Value)
			// A map with structs as keys only has the text that each gives.
			if symbol.StructDefinition(typ.Key) == nil {
				at.value = key
				at.add(typ.Key)
			}
		})
	default:
		part := g.shapeStruct(partType, g.temporary, []string{
			"path", f.path, "id", g.text(g.typeID(typ)), "json", g.native("http.toJSON", f.value), "value", g.hold(f.value, typ),
		})
		g.store(f.found, g.native("array.push", f.found, part))
		if g.hasInside(typ) {
			finder := g.partFinder(typ)
			g.store(f.found, g.emitCall("call", Call("@"+finder.Name, []string{f.value, f.path, f.found}), finder.Result, g.temporary))
		}
	}
}

// at goes on with another value, which is these steps away.
func (f partSearch) at(value string, steps ...string) partSearch {
	f.value = value
	if len(steps) > 0 {
		f.path = f.g.concat(append([]string{f.path}, steps...)...)
	}
	return f
}

// hasInside tells whether a value of a declared type can have others in it.
func (g *generator) hasInside(typ symbol.Symbol) bool {
	switch typ := typ.(type) {
	case *symbol.ConstraintSymbol:
		return hasDeclared(typ.BaseType)
	case *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
		return slices.ContainsFunc(g.structFields(symbol.StructDefinition(typ)), func(field shapeField) bool { return hasDeclared(field.typ) })
	}
	_, isUnion := typ.(*symbol.UnionSymbol)
	return isUnion
}

// hasDeclared tells whether a type is declared, or a container of one that is.
func hasDeclared(typ symbol.Symbol) bool {
	if symbol.Unreadable(typ) != "" {
		return false
	}
	switch typ := typ.(type) {
	case *symbol.NullableSymbol:
		return hasDeclared(typ.Underlying)
	case *symbol.ArraySymbol:
		return hasDeclared(typ.ElementSymbol())
	case *symbol.MapSymbol:
		return hasDeclared(typ.Key) || hasDeclared(typ.Value)
	case *symbol.EnumSymbol, *symbol.ConstraintSymbol, *symbol.UnionSymbol, *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
		return true
	}
	return false
}
