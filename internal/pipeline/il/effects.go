package il

import (
	"cmp"
	"slices"
	"strings"
)

// Use is a source line that has an effect: it does or learns something outside
// of the program.
type Use struct {
	Effect string
	Location
}

// Uses finds the effects that a program can have, sorted by effect and place.
// A function that nothing refers to can't run, so it isn't counted. What a
// function of the compiler does belongs to the line that needs it.
func (m *Module) Uses() []Use {
	for _, function := range m.Functions {
		if function.Name == m.Entry {
			return m.usesOf(function, nil)
		}
	}
	return nil
}

// usesOf finds the effects of calling one function, without those of some
// built-ins. If it reads a global that can hold functions, those are any that
// the program's own statements name.
func (m *Module) usesOf(start *Function, without []string) []Use {
	found := map[Use]bool{}
	m.follow(start, true, func(line Instruction, from Location) {
		if line.Name != "sys" {
			return
		}
		for _, operand := range line.Operands {
			if target := operand.target(); !slices.Contains(without, target) {
				for _, effect := range Effects(target) {
					found[Use{effect, from}] = true
				}
			}
		}
	})
	uses := make([]Use, 0, len(found))
	for use := range found {
		uses = append(uses, use)
	}
	slices.SortFunc(uses, func(a, b Use) int {
		return cmp.Or(cmp.Compare(a.Effect, b.Effect), cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line))
	})
	return uses
}

// follow visits the instructions that calling a function can run, each with the
// line that needs it. With globals, that includes the functions that a global
// could hold. Without, there are only those that it surely names.
func (m *Module) follow(start *Function, globals bool, visit func(Instruction, Location)) {
	functions := map[string]*Function{}
	for _, function := range m.Functions {
		functions["@"+function.Name] = function
	}
	holders := map[Operand]bool{}
	for _, global := range m.Globals {
		holders[Global(global.Name)] = globals && m.canHoldFunction(global.Type, map[Named]bool{})
	}
	type step struct {
		function *Function
		// from is the line that needs it, for a function without lines.
		from Location
	}
	visited := map[step]bool{}
	var follow func(function *Function, from Location)
	follow = func(function *Function, from Location) {
		if function.hasLines() {
			from = Location{}
		}
		if visited[step{function, from}] {
			return
		}
		visited[step{function, from}] = true
		for _, line := range function.Body {
			switch line := line.(type) {
			case Location:
				from = line
			case Instruction:
				visit(line, from)
				if line.Name == "gload" && holders[line.Operands[1]] {
					for _, stored := range functions["@"+m.Entry].references() {
						if held, ok := functions[stored]; ok {
							follow(held, from)
						}
					}
				}
				for _, operand := range line.Operands {
					if called, ok := functions[operand.target()]; ok {
						follow(called, from)
					}
				}
			}
		}
	}
	follow(start, Location{})
}

// references returns what the instructions of a function name.
func (f *Function) references() []string {
	var names []string
	for _, line := range f.Body {
		if instruction, ok := line.(Instruction); ok {
			for _, operand := range instruction.Operands {
				names = append(names, operand.target())
			}
		}
	}
	return names
}

// canHoldFunction tells whether a value of a type can have a function inside.
func (m *Module) canHoldFunction(typ Type, seen map[Named]bool) bool {
	switch typ := typ.(type) {
	case Callable:
		return true
	case Nullable:
		return m.canHoldFunction(typ.Value, seen)
	case Array:
		return m.canHoldFunction(typ.Item, seen)
	case Map:
		return m.canHoldFunction(typ.Value, seen)
	case Named:
		if seen[typ] {
			return false
		}
		seen[typ] = true
		for _, declaration := range m.Types {
			if declaration.Name != typ {
				continue
			}
			return slices.ContainsFunc(declaration.Fields, func(field Variable) bool {
				return m.canHoldFunction(field.Type, seen)
			}) || slices.ContainsFunc(declaration.Variants, func(variant Named) bool {
				return m.canHoldFunction(variant, seen)
			})
		}
	}
	return typ == Any
}

// Effects returns what a built-in needs.
func Effects(builtin string) []string {
	if found := signatures()[builtin]; found != nil {
		return found[0].Effects
	}
	return nil
}

// hasLines tells whether a function is in the source.
func (f *Function) hasLines() bool {
	return slices.ContainsFunc(f.Body, func(line Line) bool {
		_, ok := line.(Location)
		return ok
	})
}

// target returns what a call or a closure refers to: "@f" for "@f(%a)" and for
// "@f [%a]".
func (o Operand) target() string {
	if strings.HasPrefix(string(o), `"`) {
		return ""
	}
	name, _, _ := strings.Cut(string(o), "(")
	name, _, _ = strings.Cut(name, " ")
	return name
}

// IsRepeatable tells whether a program with these effects has the same result
// each time, because it learns nothing from outside.
func IsRepeatable(uses []Use) bool {
	return !slices.ContainsFunc(uses, func(use Use) bool { return LearnsFromOutside(use.Effect) })
}

// ProgramEffect is the one of ending the program with a failure.
const ProgramEffect = "program"

// LearnsFromOutside tells whether a program can get something from an effect
// that it doesn't have itself.
func LearnsFromOutside(effect string) bool {
	return effect != "log" && effect != "fs.write" && effect != ProgramEffect && effect != sharedEffect
}

// effectsOf is a function that returns the effects of another one, as texts.
type effectsOf struct{ function, teller *Function }

// effectsOf gives the effects of a function. They are known only at the end, so
// this calls a function that is written then.
func (g *generator) effectsOf(function *Function) string {
	teller := &Function{Name: unique(g.names, strings.TrimSuffix(function.Name, ".call")+".effects"), Result: Array{String}}
	g.effects = append(g.effects, effectsOf{function, teller})
	return g.emitCall("call", Call("@"+teller.Name, nil), teller.Result, g.temporary)
}

// fillEffects writes the functions that tell effects. Most functions have none,
// and then an empty array takes the place of the call.
func (g *generator) fillEffects() {
	empty := map[Operand]bool{}
	for _, item := range g.effects {
		var names []string
		for _, use := range g.module.usesOf(item.function, nil) {
			if !slices.Contains(names, use.Effect) {
				names = append(names, use.Effect)
			}
		}
		if len(names) == 0 {
			empty[Call("@"+item.teller.Name, nil)] = true
			continue
		}
		g.enter(item.teller, nil)
		g.current.hidden = true
		g.emit("ret", Register(g.texts(names)))
		g.leave()
		g.module.Functions = append(g.module.Functions, item.teller)
	}
	for _, function := range g.module.Functions {
		for i, line := range function.Body {
			if call, ok := line.(Instruction); ok && call.Name == "call" && empty[call.Operands[1]] {
				function.Body[i] = Instruction{Name: "array", Operands: []Operand{call.Operands[0], List(nil)}}
			}
		}
	}
}
