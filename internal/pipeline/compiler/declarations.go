package compiler

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"caja-cli/internal/pipeline/ast"
)

// topLevelDeclarations are the names that the top level of a program declares.
//
// They are local to Go's main, except for the ones a generic function uses: Go
// only allows generic functions outside of main, where they can't see what is
// in it. Which names those are is only known once everything is transpiled, so
// a mark stands for each declaration until then.
type topLevelDeclarations []topLevelDeclaration

type topLevelDeclaration struct {
	name   string
	goType string // of a declaration with :=
	code   string
}

// add returns what to write in place of code, the Go code of stmt.
func (d *topLevelDeclarations) add(stmt ast.Statement, code string, ctx *transpileContext) string {
	declaration := topLevelDeclaration{code: code, goType: "any"}
	switch s := stmt.(type) {
	case *ast.LetStatement:
		declaration.name = prefixIdentifier(ctx, s.Name.Value)
	case *ast.ConstStatement:
		declaration.name = prefixIdentifier(ctx, s.Name.Value)
		if sym, ok := ctx.analyzer.GetSymbol(s); ok {
			declaration.goType = ctx.mapSymbolToGoType(sym)
		}
	case *ast.TypeConstraintStatement:
		declaration.name = "validate_" + s.Name.Value
	default:
		return code
	}
	*d = append(*d, declaration)
	return declarationMark(len(*d) - 1)
}

func declarationMark(index int) string {
	return fmt.Sprintf("\x00%d\x00", index)
}

var goWord = regexp.MustCompile(`[\pL_][\pL\pN_]*`)

// place puts the declarations in body, the code of main, and the names of the
// ones that outside uses in outside.
func (d topLevelDeclarations) place(body string, outside *bytes.Buffer) string {
	used := map[string]bool{}
	for _, word := range goWord.FindAllString(outside.String(), -1) {
		used[word] = true
	}
	marks := make([]string, 0, 2*len(d))
	for i, declaration := range d {
		code := declaration.code
		if used[declaration.name] {
			var variable string
			variable, code = declaration.split()
			outside.WriteString(variable + "\n")
		}
		marks = append(marks, declarationMark(i), code)
	}
	return strings.NewReplacer(marks...).Replace(body)
}

// split separates the declaration of a variable from giving it a value.
func (d topLevelDeclaration) split() (variable, assignment string) {
	if value, ok := strings.CutPrefix(d.code, d.name+" := "); ok {
		return "var " + d.name + " " + d.goType, d.name + " = " + value
	}
	rest, ok := strings.CutPrefix(d.code, "var "+d.name+" ")
	if !ok {
		return "", d.code
	}
	line, after, _ := strings.Cut(rest, "\n")
	if goType, _, ok := strings.Cut(line, " = "); ok {
		return "var " + d.name + " " + goType, d.name + strings.TrimPrefix(rest, goType)
	}
	return "var " + d.name + " " + line, after
}
