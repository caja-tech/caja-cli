package analyzer

import (
	"fmt"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
)

// Shaped is the type or function that a :: stands for.
type Shaped struct {
	Name string
	// Type is the type, or that of the function.
	Type symbol.Symbol
	// Function is the literal of the function, or nil for a type.
	Function *ast.FunctionLiteral
}

// ShapedBy returns what a :: stands for.
func (a *Analyzer) ShapedBy(n *ast.ShapeExpression) (Shaped, bool) {
	shaped, ok := a.shapes[n]
	return shaped, ok
}

// analyzeShapeExpression finds the type or function after ::, and returns the
// type of its shape.
func (a *Analyzer) analyzeShapeExpression(n *ast.ShapeExpression) symbol.Symbol {
	fail := func(format string, arguments ...any) symbol.Symbol {
		a.reportError(n.Name.Token, "semantic error: "+fmt.Sprintf(format, arguments...))
		return symbol.AnySymbol()
	}
	name := n.Name.Value
	if n.Module != nil {
		name = n.Module.Value + "." + name
		entry, ok := a.findVarSymbolInScope(n.Module.Value)
		module, isModule := entry.Sym.(*symbol.ModuleSymbol)
		switch {
		case !ok:
			return fail("'%s' isn't an imported module", n.Module.Value)
		case !isModule && entry.Sym == symbol.AnySymbol():
			return symbol.AnySymbol() // already reported
		case !isModule:
			return fail("'%s' isn't a module. Suggestion: read a part of a shape with parentheses, as in (::%s).%s", n.Module.Value, n.Module.Value, n.Name.Value)
		case module.IsPrivate(n.Name.Value):
			return fail("'%s' is private in its module", name)
		}
		a.analyze(n.Module)
	}

	for _, argument := range n.TypeArguments {
		for _, part := range typeIdentifierFragments(argument) {
			if typ, _ := a.lookupType(part); isGeneric(typ) {
				return fail("'%s' is a type parameter, so this shape isn't known here", part)
			}
		}
	}

	a.checkAmbiguousTypeUse(n.Name.Token, name)
	if typ, ok := a.findTypeSymbolInTypesRaw(name); ok {
		return a.shapeOfType(n, name, typ, fail)
	}
	entry, ok := a.shapeEntry(n)
	if !ok {
		return fail("'%s' isn't a declared type or function", name)
	}
	function, isFunction := entry.Sym.(*symbol.FunctionSymbol)
	switch entry.Sym.(type) {
	case *symbol.ModuleSymbol:
		return fail("'%s' is a module, which has no shape. Suggestion: name something in it, as in ::%s.name", name, name)
	case *symbol.BuiltinSymbol:
		return fail("'%s' is built in, and only functions written in Caja have a shape", name)
	}
	switch {
	case isFunction && function.ModuleName != "":
		return fail("'%s' is built in, and only functions written in Caja have a shape", name)
	case entry.IsParameter:
		return fail("'%s' is a parameter, and only a declared type or function has a shape. Suggestion: take the shape itself as a parameter", name)
	case isFunction && entry.Function == nil:
		return fail("'%s' is a variable that holds a function, which has no shape. Suggestion: use the name that the function was declared with", name)
	case !isFunction && entry.Sym == symbol.AnySymbol():
		return symbol.AnySymbol() // already reported
	case !isFunction:
		return fail("'%s' is a variable, and only a declared type or function has a shape", name)
	}
	a.noteShapeOf(n, entry)
	if len(n.TypeArguments) != len(function.TypeParameters) {
		return a.wrongTypeArguments(n, name, function.TypeParameters)
	}
	if len(function.TypeParameters) > 0 {
		types := a.resolveTypeArguments(n.Token, function, n.TypeArguments)
		function = substituteTypes(function, types).(*symbol.FunctionSymbol)
	}
	a.shapes[n] = Shaped{Name: n.Name.Value, Type: function, Function: entry.Function}
	return symbol.FunctionShape(function.ReturnType())
}

func (a *Analyzer) shapeOfType(n *ast.ShapeExpression, name string, typ symbol.Symbol, fail func(string, ...any) symbol.Symbol) symbol.Symbol {
	if isGeneric(typ) {
		return fail("'%s' is a type parameter, so its shape isn't known here. Suggestion: take the shape as a parameter, of type reflection.Shape<%s>", name, name)
	}
	if typ.Type() == environment.ObjectType("Nothing") {
		return fail("'Nothing' has no shape, because it has no values")
	}
	a.noteShapeOfType(n, typ)
	generic, _ := typ.(*symbol.StructDefSymbol)
	var parameters []string
	if generic != nil {
		parameters = generic.TypeParameters
	}
	if alias, ok := typ.(*symbol.FunctionSymbol); ok {
		parameters = alias.TypeParameters
	}
	if len(n.TypeArguments) != len(parameters) {
		return a.wrongTypeArguments(n, name, parameters)
	}
	shaped := Shaped{Name: n.Name.Value, Type: typ}
	if len(parameters) > 0 {
		types := make(map[string]symbol.Symbol, len(parameters))
		for i, argument := range n.TypeArguments {
			var ok bool
			if types[parameters[i]], ok = a.resolveTypeRef(n.Token, argument); !ok {
				return fail("'%s' isn't a declared type", argument)
			}
		}
		shaped.Type = substituteTypes(typ, types)
		if generic != nil {
			shaped.Name = shaped.Type.String()
		}
	}
	a.shapes[n] = shaped
	return symbol.Shape(shaped.Type)
}

func isGeneric(typ symbol.Symbol) bool {
	_, ok := typ.(*symbol.GenericSymbol)
	return ok
}

// shapeEntry returns what a :: names if that is a value, such as a function.
func (a *Analyzer) shapeEntry(n *ast.ShapeExpression) (ScopeEntry, bool) {
	if n.Module == nil {
		return a.findVarSymbolInScope(n.Name.Value)
	}
	module := a.nodeSymbols[n.Module].(*symbol.ModuleSymbol)
	sym, ok := module.GetSymbol(n.Name.Value)
	return ScopeEntry{
		Sym:             sym,
		Function:        module.Functions[n.Name.Value],
		DefinitionToken: module.Definitions[n.Name.Value],
		FilePath:        module.FilePath,
		IsImport:        true,
	}, ok
}

func (a *Analyzer) wrongTypeArguments(n *ast.ShapeExpression, name string, parameters []string) symbol.Symbol {
	problem := fmt.Sprintf("type error: '%s' takes no type arguments, got %d", name, len(n.TypeArguments))
	if len(parameters) > 0 {
		problem = fmt.Sprintf("type error: '%s' needs %d type argument(s), got %d. Suggestion: write them as in ::%s::<Number>", name, len(parameters), len(n.TypeArguments), name)
	}
	a.reportError(n.Name.Token, problem)
	return symbol.AnySymbol()
}

// noteShapeOf lets the editor go from ::name to the function.
func (a *Analyzer) noteShapeOf(n *ast.ShapeExpression, entry ScopeEntry) {
	a.nodeSymbols[n.Name] = entry.Sym
	a.nodeDefinitions[n.Name] = entry.DefinitionToken
	a.noteFunction(n.Name, entry.Function)
	if entry.IsImport {
		a.nodeDefinitionFiles[n.Name] = entry.FilePath
	}
}

// noteShapeOfType lets the editor go from ::Name to the type.
func (a *Analyzer) noteShapeOfType(n *ast.ShapeExpression, typ symbol.Symbol) {
	a.nodeSymbols[n.Name] = typ
	site, ok := a.typeDeclarations[n.Name.Value]
	if n.Module != nil {
		module := a.nodeSymbols[n.Module].(*symbol.ModuleSymbol)
		declaring, isWritten := a.globalEnv.ModuleAnalyzers[module.FilePath].(*Analyzer)
		if !isWritten {
			return
		}
		site, ok = declaring.typeDeclarations[n.Name.Value]
	}
	if !ok {
		// An enum is a constant too.
		if entry, isEnum := a.shapeEntry(n); isEnum {
			a.noteShapeOf(n, entry)
		}
		return
	}
	a.nodeDefinitions[n.Name] = site.Token
	if site.FilePath != "" {
		a.nodeDefinitionFiles[n.Name] = site.FilePath
	}
}
