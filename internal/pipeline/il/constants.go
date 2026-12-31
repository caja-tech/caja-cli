package il

import (
	"slices"
	"strings"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
)

const constantType = Named(symbol.ReflectionModule + ".Constant")

// projectConstant is a constant of a file in the project.
type projectConstant struct {
	annotatedItem
	value binding
}

// constantsOf finds the constants with a struct type, file by file. Packages
// have constants for themselves, and only those of the project count. A private
// one doesn't, nor does another name for one.
func (g *generator) constantsOf(wanted symbol.Symbol) []projectConstant {
	var found []projectConstant
	for _, file := range g.files {
		if slices.Contains(strings.Split(file.file, "/"), "node_modules") {
			continue
		}
		for _, statement := range file.program.Statements {
			constant, ok := statement.(*ast.ConstStatement)
			if !ok || constant.IsPrivate || isName(constant.Value) {
				continue
			}
			typ, _ := file.analyzer.GetSymbol(constant.Value)
			if typ == nil || typeKey(typ) != typeKey(wanted) {
				continue
			}
			item, _ := annotatedStatement(file, statement)
			value := file.scope[constant.Name.Value]
			value.global = g.globals[value.register]
			found = append(found, projectConstant{item, value})
		}
	}
	return found
}

// isName tells whether an expression only names something. A constant with that
// value is another name for a constant, and not another one.
func isName(n ast.Expression) bool {
	switch n := n.(type) {
	case *ast.Identifier:
		return true
	case *ast.PropertyExpression:
		return isName(n.Object)
	}
	return false
}

// findConstants compiles reflection.constants::<Type>().
func (g *generator) findConstants(n *ast.CallExpression, target func(Type) string) string {
	found, _ := g.symbolOf(n)
	of := symbol.StructDefinition(found.(*symbol.ArraySymbol).ElementSymbol()).InstantiatedTypes[0]
	function := g.constantFinder(of)
	return g.emitCall("call", Call("@"+function.Name, nil), function.Result, target)
}

// constantFinder returns the function that gives the constants of a type. It
// is written once all of them are known. If one of them has no value yet when
// the program calls it, it traps and names that one.
func (g *generator) constantFinder(typ symbol.Symbol) *Function {
	key := "reflection.constants " + typeKey(typ)
	if function, ok := g.helpers[key]; ok {
		return function
	}
	result := Array{g.builtinStruct(constantType)}
	function := &Function{Name: unique(g.names, "reflection.constants."+readerName(typ)), Result: result}
	g.helpers[key] = function
	g.module.Functions = append(g.module.Functions, function)
	g.unwritten = append(g.unwritten, func() {
		g.enter(function, nil)
		g.current.hidden = true
		var values []string
		for _, constant := range g.constantsOf(typ) {
			values = append(values, g.shapeStruct(constantType, g.temporary, []string{
				"name", g.text(constant.name),
				"kind", g.text(typ.String()),
				"value", g.ensure(g.local(constant.value).register, Any),
				annotationsField, g.annotations(constant.annotatedItem),
			}))
		}
		register := g.newRegister("", result)
		g.emit("array", Register(register), List(values))
		g.emit("ret", Register(register))
		g.leave()
	})
	return function
}
