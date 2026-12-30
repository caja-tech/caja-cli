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
			return m.usesOf(function)
		}
	}
	return nil
}

// usesOf finds the effects of calling one function. If it reads a global that
// can hold functions, those are any that the program's own statements name.
func (m *Module) usesOf(start *Function) []Use {
	functions := map[string]*Function{}
	for _, function := range m.Functions {
		functions["@"+function.Name] = function
	}
	holders := map[Operand]bool{}
	for _, global := range m.Globals {
		holders[Global(global.Name)] = m.canHoldFunction(global.Type, map[Named]bool{})
	}
	found := map[Use]bool{}
	type visit struct {
		function *Function
		// from is the line that needs it, for a function without lines.
		from Location
	}
	visited := map[visit]bool{}
	var follow func(function *Function, from Location)
	follow = func(function *Function, from Location) {
		if function.hasLines() {
			from = Location{}
		}
		if visited[visit{function, from}] {
			return
		}
		visited[visit{function, from}] = true
		for _, line := range function.Body {
			switch line := line.(type) {
			case Location:
				from = line
			case Instruction:
				if line.Name == "gload" && holders[line.Operands[1]] {
					for _, stored := range functions["@"+m.Entry].references() {
						if held, ok := functions[stored]; ok {
							follow(held, from)
						}
					}
				}
				for _, operand := range line.Operands {
					target := operand.target()
					if called, ok := functions[target]; ok {
						follow(called, from)
					}
					if line.Name != "sys" {
						continue
					}
					for _, effect := range Effects(target) {
						found[Use{effect, from}] = true
					}
				}
			}
		}
	}
	follow(start, Location{})

	uses := make([]Use, 0, len(found))
	for use := range found {
		uses = append(uses, use)
	}
	slices.SortFunc(uses, func(a, b Use) int {
		return cmp.Or(cmp.Compare(a.Effect, b.Effect), cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line))
	})
	return uses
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
	return !slices.ContainsFunc(uses, func(use Use) bool {
		return use.Effect != "log" && use.Effect != "fs.write"
	})
}
