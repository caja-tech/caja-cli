package analyzer

import (
	"fmt"
	"maps"
	"slices"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"caja-cli/internal/pipeline/lexer"
)

// Shaped is the type or function that a :: stands for.
type Shaped struct {
	Name string
	// Type is the type, or that of the function.
	Type symbol.Symbol
	// Function is the literal of the function, or nil for a type.
	Function *ast.FunctionLiteral
	// Module is the file that declares it, or empty for this one.
	Module string
	// Declaration is the name in the declaration of a function. There can be
	// others with the same name inside of functions.
	Declaration lexer.Token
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
	shaped := Shaped{Name: n.Name.Value, Type: function, Function: entry.Function, Declaration: entry.DefinitionToken}
	if entry.IsImport {
		shaped.Module = entry.FilePath
	}
	a.shapes[n] = shaped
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
	shaped := Shaped{Name: n.Name.Value, Type: typ, Module: a.typeOrigins[n.Name.Value]}
	if n.Module != nil {
		shaped.Module = a.nodeSymbols[n.Module].(*symbol.ModuleSymbol).FilePath
	}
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

// checkReadable refuses (::Name).read for a type that JSON can't have. A shape
// that comes from elsewhere says so when it reads something.
func (a *Analyzer) checkReadable(n *ast.PropertyExpression) {
	shape, ok := n.Object.(*ast.ShapeExpression)
	if !ok {
		return
	}
	shaped, ok := a.shapes[shape]
	if !ok {
		return
	}
	if shaped.Function == nil {
		if where, what := findUnreadable(shaped.Type, "", map[*symbol.StructDefSymbol]bool{}); n.Property.Value == "read" && what != "" {
			a.reportError(n.Property.Token, fmt.Sprintf("type error: '%s' can't be read from JSON, because %s", shaped.Name, unreadableText(where, what)))
		}
		return
	}
	for i, typ := range shaped.Type.(*symbol.FunctionSymbol).ParamTypes() {
		if where, what := findUnreadable(typ, shaped.Function.Parameters[i].Name, map[*symbol.StructDefSymbol]bool{}); n.Property.Value == "call" && what != "" {
			a.reportError(n.Property.Token, fmt.Sprintf("type error: '%s' can't be called with JSON, because %s", shaped.Name, unreadableText(where, what)))
			return
		}
	}
}

func unreadableText(where, what string) string {
	if where == "" {
		return "it is " + what
	}
	return "'" + where + "' is " + what
}

// findUnreadable finds a part of a type that JSON can't have, and says where
// it is. It does so in a fixed order, so that the message is always the same.
func findUnreadable(typ symbol.Symbol, at string, seen map[*symbol.StructDefSymbol]bool) (where, what string) {
	if what := symbol.Unreadable(typ); what != "" {
		return at, what
	}
	switch typ := typ.(type) {
	case *symbol.NullableSymbol:
		return findUnreadable(typ.Underlying, at, seen)
	case *symbol.ConstraintSymbol:
		return findUnreadable(typ.BaseType, at, seen)
	case *symbol.ArraySymbol:
		return findUnreadable(typ.ElementSymbol(), at+"[]", seen)
	case *symbol.MapSymbol:
		return findUnreadable(typ.Value, at+"[]", seen)
	case *symbol.UnionSymbol:
		for _, name := range slices.Sorted(maps.Keys(typ.Variants)) {
			if where, what := findUnreadable(typ.Variants[name], at, seen); what != "" {
				return where, what
			}
		}
	case *symbol.StructDefSymbol, *symbol.StructInstanceSymbol:
		def := symbol.StructDefinition(typ)
		if seen[def] {
			return "", ""
		}
		seen[def] = true
		if at != "" {
			at += "."
		}
		for _, name := range slices.Sorted(maps.Keys(def.Fields)) {
			if where, what := findUnreadable(def.Fields[name].Type, at+name, seen); what != "" {
				return where, what
			}
		}
	}
	return "", ""
}
