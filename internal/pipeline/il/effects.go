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
	functions := map[string]*Function{}
	for _, function := range m.Functions {
		functions["@"+function.Name] = function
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
	follow(functions["@"+m.Entry], Location{})

	uses := make([]Use, 0, len(found))
	for use := range found {
		uses = append(uses, use)
	}
	slices.SortFunc(uses, func(a, b Use) int {
		return cmp.Or(cmp.Compare(a.Effect, b.Effect), cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line))
	})
	return uses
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
