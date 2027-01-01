package il

import (
	"regexp"
	"slices"
	"sort"

	"caja-cli/internal/pipeline/ast"
)

// A program that can take a file as an option says so in its IL. Then the
// runtime can refuse all other options before anything runs.

var optionName = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// option is a name that the source gives to options.file.
type option struct {
	name string
	at   Location
}

// noteOption remembers the name that a function of the options module gets. It
// has to be known here.
func (g *generator) noteOption(function string, name ast.Expression) {
	literal, ok := name.(*ast.StringLiteral)
	if !ok {
		g.fail("the name of an option has to be a text without variables, as in options.%s(\"data\")", function)
	}
	if !optionName.MatchString(literal.Value) {
		g.fail("invalid name of an option '%s': it has small letters, digits and single hyphens, as in \"start-with\"", literal.Value)
	}
	if function == "file" {
		g.options = append(g.options, option{literal.Value, Location{File: slices.Index(g.module.Files, g.file), Line: g.current.line}})
	}
}

// findOptions finds the options that the program can read. A function that
// nothing calls has none.
func (g *generator) findOptions() {
	entry := slices.IndexFunc(g.module.Functions, func(f *Function) bool { return f.Name == g.module.Entry })
	g.module.follow(g.module.Functions[entry], true, func(line Instruction, from Location) {
		if line.Name != "sys" || line.Operands[1].target() != "options.file" {
			return
		}
		for _, found := range g.options {
			if found.at == from && !slices.Contains(g.module.Options, found.name) {
				g.module.Options = append(g.module.Options, found.name)
			}
		}
	})
	sort.Strings(g.module.Options)
}
