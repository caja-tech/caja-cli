package analyzer

import (
	"fmt"
	"strings"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
)

// analyzeAnnotations checks the annotations of a statement and of the fields
// in it. Whether their functions are pure is known only in IL.
func (a *Analyzer) analyzeAnnotations(statement ast.Statement) {
	switch s := statement.(type) {
	case *ast.LetStatement:
		if _, isFunction := s.Value.(*ast.FunctionLiteral); !isFunction && len(s.Annotations) > 0 {
			a.reportError(s.Annotations[0].Token, fmt.Sprintf("semantic error: a variable can't have annotations, because its value can change. Suggestion: declare '%s' with 'const'", s.Name.Value))
			return
		}
		a.checkAnnotations(s.Annotations)
	case *ast.ConstStatement:
		a.checkAnnotations(s.Annotations)
	case *ast.TypeAliasStatement:
		a.checkAnnotations(s.Annotations)
		if s.StructDefinition != nil {
			for _, field := range s.StructDefinition.Fields {
				a.checkAnnotations(field.Annotations)
			}
		}
	case *ast.TypeConstraintStatement:
		a.checkAnnotations(s.Annotations)
	case *ast.UnionStatement:
		a.checkAnnotations(s.Annotations)
	case *ast.EnumStatement:
		a.checkAnnotations(s.Annotations)
	}
}

// checkAnnotations checks the annotations of one item.
func (a *Analyzer) checkAnnotations(annotations []*ast.Annotation) {
	if len(annotations) > 0 && len(a.scopes) > 1 {
		a.reportError(annotations[0].Token, "semantic error: annotations are only allowed at the top level of a module")
		return
	}
	var seen []symbol.Symbol
	for _, annotation := range annotations {
		result, ok := a.checkAnnotation(annotation)
		if !ok {
			continue
		}
		for _, other := range seen {
			if other.Equals(result) {
				a.reportError(annotation.Token, fmt.Sprintf("semantic error: there is already an annotation of type %s here, and each type can only be there once", result))
				break
			}
		}
		seen = append(seen, result)
	}
}

// checkAnnotation returns the type of the value that an annotation gives.
func (a *Analyzer) checkAnnotation(annotation *ast.Annotation) (symbol.Symbol, bool) {
	call := annotation.Call
	name := strings.Trim(call.Function.String(), "()")
	fail := func(node ast.Node, format string, arguments ...any) (symbol.Symbol, bool) {
		a.reportError(ast.StartToken(node), "semantic error: "+fmt.Sprintf(format, arguments...))
		return nil, false
	}
	errors := len(a.diagnosticErrors)
	result := a.analyze(call)
	if len(a.diagnosticErrors) > errors {
		return nil, false
	}

	isMember := true
	if property, ok := call.Function.(*ast.PropertyExpression); ok {
		_, isMember = a.nodeSymbols[property.Object].(*symbol.ModuleSymbol)
	}
	if a.FunctionOf(call.Function) == nil || !isMember {
		return fail(call.Function, "'%s' can't be an annotation, because it isn't a function that is declared with its name", name)
	}
	def := symbol.StructDefinition(result)
	if _, isNullable := result.(*symbol.NullableSymbol); def == nil || isNullable || def.Name == "Nothing" {
		text := "nothing"
		if result != nil && (def == nil || def.Name != "Nothing") {
			text = result.String()
		}
		return fail(call.Function, "'%s' can't be an annotation, because it returns %s. An annotation must return a struct, whose type is used to find it", name, text)
	}
	if len(def.InstantiatedTypes) > 0 || len(def.TypeParameters) > 0 {
		return fail(call.Function, "'%s' can't be an annotation, because %s has type parameters", name, result)
	}
	arguments := call.Arguments
	for _, named := range call.NamedArguments {
		arguments = append(arguments[:len(arguments):len(arguments)], named.Value)
	}
	for _, argument := range arguments {
		if !a.isFixed(argument) {
			return fail(argument, "the arguments of an annotation must be fixed: text, numbers, booleans, dates, values of an enum, or arrays of these")
		}
	}
	return result, true
}

// isFixed tells whether the source itself shows the value of an expression.
func (a *Analyzer) isFixed(n ast.Expression) bool {
	switch n := n.(type) {
	case *ast.StringLiteral, *ast.NumberLiteral, *ast.BooleanLiteral, *ast.DateLiteral, *ast.NilLiteral:
		return true
	case *ast.PrefixExpression:
		_, isNumber := n.Right.(*ast.NumberLiteral)
		return isNumber && n.Operator == "-"
	case *ast.ArrayLiteral:
		for _, element := range n.Elements {
			if !a.isFixed(element) {
				return false
			}
		}
		return true
	case *ast.PropertyExpression:
		_, isEnum := a.nodeSymbols[n.Object].(*symbol.EnumSymbol)
		return isEnum
	}
	return false
}

// analyzeFindAnnotation checks reflection.annotation::<Type>(shape), which
// gives the annotation of that type, or nil.
func (a *Analyzer) analyzeFindAnnotation(n *ast.CallExpression) symbol.Symbol {
	fail := func(kind, format string, arguments ...any) symbol.Symbol {
		a.reportError(n.Token, kind+" error: "+fmt.Sprintf(format, arguments...))
		return symbol.AnySymbol()
	}
	const example = "Suggestion: write it as in reflection.annotation::<Description>(shape)"
	if len(n.TypeArguments) != 1 {
		return fail("type", "'annotation' needs the type of the annotation. %s", example)
	}
	if len(n.Arguments) != 1 {
		return fail("arity", "expected 1 arguments for 'annotation', got %d", len(n.Arguments))
	}
	errors := len(a.diagnosticErrors)
	given := a.analyze(n.Arguments[0])
	if len(a.diagnosticErrors) > errors {
		return symbol.AnySymbol()
	}
	wanted, ok := a.resolveTypeRef(n.Token, n.TypeArguments[0])
	if !ok {
		return fail("type", "cannot resolve type name for %s", n.TypeArguments[0])
	}
	def := symbol.StructDefinition(wanted)
	if isGeneric(wanted) {
		return fail("type", "'%s' is a type parameter, so the type of the annotation isn't known here", n.TypeArguments[0])
	}
	if _, isNullable := wanted.(*symbol.NullableSymbol); def == nil || isNullable || len(def.InstantiatedTypes) > 0 || len(def.TypeParameters) > 0 {
		return fail("type", "an annotation is always a struct without type parameters, so there is none of type %s", wanted)
	}
	if a.reportNullable(n.Token, "'annotation'", given) {
		return symbol.AnySymbol()
	}
	if !symbol.HasAnnotations(given) {
		what := given.String()
		if given.Type() == environment.ANY_OBJ {
			what = "a value of an unknown type"
		}
		return fail("type", "'annotation' expects a shape, a field of one or a constant, got %s", what)
	}
	return &symbol.NullableSymbol{Underlying: symbol.NewStructInstanceSymbol(def)}
}

// analyzeFindConstants checks reflection.constants::<Type>(), which gives the
// constants of that type in the project.
func (a *Analyzer) analyzeFindConstants(n *ast.CallExpression) symbol.Symbol {
	fail := func(kind, format string, arguments ...any) symbol.Symbol {
		a.reportError(n.Token, kind+" error: "+fmt.Sprintf(format, arguments...))
		return symbol.AnySymbol()
	}
	if len(n.TypeArguments) != 1 {
		return fail("type", "'constants' needs the type of the constants. Suggestion: write it as in reflection.constants::<Route>()")
	}
	if len(n.Arguments) != 0 {
		return fail("arity", "expected 0 arguments for 'constants', got %d", len(n.Arguments))
	}
	wanted, ok := a.resolveTypeRef(n.Token, n.TypeArguments[0])
	if !ok {
		return fail("type", "cannot resolve type name for %s", n.TypeArguments[0])
	}
	if isGeneric(wanted) {
		return fail("type", "'%s' is a type parameter, so the type of the constants isn't known here", n.TypeArguments[0])
	}
	def := symbol.StructDefinition(wanted)
	if _, isNullable := wanted.(*symbol.NullableSymbol); def == nil || isNullable || len(def.InstantiatedTypes) > 0 || len(def.TypeParameters) > 0 {
		return fail("type", "'constants' only finds structs without type parameters, and not %s", wanted)
	}
	return symbol.NewArraySymbol(symbol.Constant(symbol.NewStructInstanceSymbol(def)))
}
