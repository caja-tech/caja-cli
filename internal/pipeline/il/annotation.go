package il

import (
	"fmt"
	"slices"

	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
)

// Every shape, reflection.Field and reflection.Constant has a hidden field with the
// annotations of its item: a function that makes them, or nil. So an annotation
// only runs when the program looks for one.

const annotationsField = "annotations"

var annotationsType = OrNil(NewCallable(nil, Array{Any}))

// hiddenField returns the field of a struct that the source can't see, or nil.
func hiddenField(typ Named) *Variable {
	switch typ {
	case "reflection.Shape", "reflection.FunctionShape", "reflection.Field", constantType:
		return &Variable{Name: annotationsField, Type: annotationsType}
	case heldType:
		return &Variable{Name: heldField, Type: Any}
	}
	return nil
}

// emptyHidden adds the hidden field to those of a struct that the source makes.
func (g *generator) emptyHidden(typ Named, fields []string) []string {
	hidden := hiddenField(typ)
	if hidden == nil {
		return fields
	}
	register := g.newRegister("", hidden.Type)
	g.emit("const", Register(register), "nil")
	return append(fields, hidden.Name, register)
}

// annotatedItem is a declaration or a field with its annotations, if any.
type annotatedItem struct {
	file *unit
	// name is unique in the file, such as "BalanceSheet.assets".
	name        string
	annotations []*ast.Annotation
}

// itemAnnotations is the function that makes the annotations of an item.
type itemAnnotations struct {
	annotatedItem
	function *Function
	// used is set if a shape has it.
	used bool
}

// annotations gives the value for the hidden field.
func (g *generator) annotations(item annotatedItem) string {
	if len(item.annotations) == 0 {
		return g.noAnnotations()
	}
	made := g.annotationsFunction(item)
	made.used = true
	return g.closure(made.function, nil, g.temporary)
}

func (g *generator) noAnnotations() string {
	register := g.newRegister("", annotationsType)
	g.emit("const", Register(register), "nil")
	return register
}

// annotationsFunction makes the function for an item, which is written once the
// whole program is known.
func (g *generator) annotationsFunction(item annotatedItem) *itemAnnotations {
	if made, ok := g.annotated[item.annotations[0]]; ok {
		return made
	}
	name := item.file.moduleName + "." + item.name + "." + annotationsField
	made := &itemAnnotations{
		annotatedItem: item,
		function:      &Function{Name: unique(g.names, name), Result: Array{Any}},
	}
	g.annotated[item.annotations[0]] = made
	g.module.Functions = append(g.module.Functions, made.function)
	g.unwritten = append(g.unwritten, func() {
		file, scope := g.unit, g.current.scopes[0]
		g.unit, g.current.scopes[0] = item.file, item.file.scope
		g.enter(made.function, nil)
		values := make([]string, len(item.annotations))
		for i, annotation := range item.annotations {
			g.at(annotation.Token.Line)
			values[i] = g.ensure(g.value(annotation.Call), Any)
		}
		result := g.newRegister("", Array{Any})
		g.emit("array", Register(result), List(values))
		g.emit("ret", Register(result))
		g.leave()
		g.unit, g.current.scopes[0] = file, scope
	})
	return made
}

// declarationOf finds the annotations of what :: names.
func (g *generator) declarationOf(n *ast.ShapeExpression, shaped analyzer.Shaped) annotatedItem {
	file := g.unit
	if shaped.Module != "" {
		file = g.units[shaped.Module]
	}
	if file == nil {
		return annotatedItem{} // a built-in type
	}
	for _, statement := range file.program.Statements {
		item, declared := annotatedStatement(file, statement)
		if declared == nil || declared.Value != n.Name.Value {
			continue
		}
		if shaped.Function == nil || declaresFunction(statement, shaped.Function) {
			return item
		}
	}
	return annotatedItem{}
}

func declaresFunction(statement ast.Statement, function *ast.FunctionLiteral) bool {
	switch s := statement.(type) {
	case *ast.LetStatement:
		return s.Value == ast.Expression(function)
	case *ast.ConstStatement:
		return s.Value == ast.Expression(function)
	}
	return false
}

// annotatedStatement returns the annotations of a declaration, and the name
// that it declares.
func annotatedStatement(file *unit, statement ast.Statement) (annotatedItem, *ast.Identifier) {
	var name *ast.Identifier
	var annotations []*ast.Annotation
	switch s := statement.(type) {
	case *ast.LetStatement:
		name, annotations = s.Name, s.Annotations
	case *ast.ConstStatement:
		name, annotations = s.Name, s.Annotations
	case *ast.TypeAliasStatement:
		name, annotations = s.Name, s.Annotations
	case *ast.TypeConstraintStatement:
		name, annotations = s.Name, s.Annotations
	case *ast.UnionStatement:
		name, annotations = s.Name, s.Annotations
	case *ast.EnumStatement:
		name, annotations = s.Name, s.Annotations
	default:
		return annotatedItem{}, nil
	}
	return annotatedItem{file, name.Value, annotations}, name
}

// annotationsOf makes the functions for all annotations of the program, also
// for those without a shape: they must be pure too.
func (g *generator) annotationsOf(files []*unit) []*itemAnnotations {
	var all []*itemAnnotations
	add := func(item annotatedItem) {
		if len(item.annotations) > 0 {
			all = append(all, g.annotationsFunction(item))
		}
	}
	for _, file := range files {
		for _, statement := range file.program.Statements {
			item, _ := annotatedStatement(file, statement)
			add(item)
			if s, ok := statement.(*ast.TypeAliasStatement); ok && s.StructDefinition != nil {
				for _, field := range s.StructDefinition.Fields {
					add(annotatedItem{file, s.Name.Value + "." + field.Name.Value, field.Annotations})
				}
			}
		}
	}
	return all
}

// checkAnnotations refuses an annotation that does more than calculate, and
// removes the functions that no shape has.
func (g *generator) checkAnnotations(all []*itemAnnotations) {
	unused := map[*Function]bool{}
	for _, item := range all {
		if uses := g.module.usesOf(item.function, nil); len(uses) > 0 {
			use := uses[0]
			panic(&SourceError{
				Message: fmt.Sprintf("the annotations of '%s' must only calculate, but they need '%s' at %s:%d", item.name, use.Effect, g.module.Files[use.File], use.Line),
				File:    item.file.file,
				Line:    item.annotations[0].Token.Line,
			})
		}
		if !item.used {
			unused[item.function] = true
		}
	}
	g.module.Functions = slices.DeleteFunc(g.module.Functions, func(f *Function) bool { return unused[f] })
}

// findAnnotation compiles reflection.annotation::<Type>(shape).
func (g *generator) findAnnotation(n *ast.CallExpression, shape ast.Expression, target func(Type) string) string {
	found, _ := g.symbolOf(n)
	wanted := found.(*symbol.NullableSymbol).Underlying
	annotations := g.field(g.value(shape), "."+annotationsField)
	function := g.annotationFinder(wanted)
	return g.emitCall("call", Call("@"+function.Name, []string{annotations}), function.Result, target)
}

// annotationFinder returns the function that finds the annotation of a type.
func (g *generator) annotationFinder(typ symbol.Symbol) *Function {
	key := "reflection.annotation " + typeKey(typ)
	if function, ok := g.helpers[key]; ok {
		return function
	}
	wanted := g.typeFor(typ)
	function := &Function{Name: unique(g.names, "reflection.annotation."+readerName(typ)), Result: OrNil(wanted)}
	g.helpers[key] = function
	g.module.Functions = append(g.module.Functions, function)
	g.enter(function, nil)
	g.current.hidden = true
	make, none := g.parameter("make", annotationsType), g.newLabel("none")
	g.emit("brnil", Register(make), Target(string(none)))
	makes := g.ensure(make, NotNil(annotationsType))
	all := g.emitCall("callv", Call("%"+makes, nil), Array{Any}, g.temporary)
	g.count(all, func(_, item string) {
		matches, next := g.newRegister("", Boolean), g.newLabel("other")
		g.emit("is", Register(matches), Register(item), Operand(wanted.String()))
		g.emit("brfalse", Register(matches), Target(string(next)))
		g.emit("ret", Register(g.ensure(item, OrNil(wanted))))
		g.place(next)
	})
	g.place(none)
	g.emit("ret", Register(g.nothing(wanted)))
	g.leave()
	return function
}
