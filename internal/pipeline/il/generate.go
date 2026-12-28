package il

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
)

// entryName is the function that holds the script's top-level statements. No
// other function can have it: their names all contain the module's.
const entryName = "main"

// maxDigits is how many significant digits a Number keeps.
const maxDigits = 34

// UnsupportedError reports a language feature this backend can't compile yet.
type UnsupportedError struct {
	Feature string
	File    string
	Line    int
}

func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("not supported by the IL backend yet: %s (%s:%d)", e.Feature, e.File, e.Line)
}

// SourceError reports a problem in the program that only this backend checks.
type SourceError struct {
	Message string
	File    string
	Line    int
}

func (e *SourceError) Error() string {
	return fmt.Sprintf("%s (%s:%d)", e.Message, e.File, e.Line)
}

// Generate compiles an analyzed program.
func Generate(program *ast.Program, a *analyzer.Analyzer) (module *Module, err error) {
	file := "main.caja"
	if env := a.GlobalEnv(); env != nil && env.FileName != "" {
		file = filepath.Base(env.FileName)
	}
	g := &generator{
		analyzer:   a,
		file:       file,
		moduleName: moduleName(file),
		module:     &Module{Files: []string{file}, Entry: entryName},
		reassigned: map[string]bool{},
		needs:      map[string]bool{},
		names:      map[string]int{},
		globals:    map[string]*global{},
		structs:    map[Named]map[string]Type{},
		unions:     map[Named][]Named{},
		predicates: map[string]*Function{},
		replaced:   map[ast.Expression]string{},
	}
	// Generation is deeply recursive and stops at the first problem, so fail
	// unwinds with a panic. Anything else keeps panicking.
	defer func() {
		switch problem := recover().(type) {
		case nil:
		case *UnsupportedError:
			module, err = nil, problem
		case *SourceError:
			module, err = nil, problem
		default:
			panic(problem)
		}
	}()
	g.program(program)
	return g.module, nil
}

// moduleName turns a file name into an identifier.
func moduleName(file string) string {
	name := strings.Map(func(r rune) rune {
		if r == '_' || '0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' {
			return r
		}
		return '_'
	}, strings.TrimSuffix(file, filepath.Ext(file)))
	if name == "" {
		return "script"
	}
	return name
}

type generator struct {
	analyzer   *analyzer.Analyzer
	module     *Module
	moduleName string
	file       string
	// reassigned holds every name some statement assigns to. A function bound
	// to one of them isn't known at compile time.
	reassigned map[string]bool
	needs      map[string]bool
	// names counts the functions that asked for each name.
	names map[string]int
	// globals holds the top-level constants by register name.
	globals map[string]*global
	// structs holds the type of every field, and unions the structs in each.
	structs map[Named]map[string]Type
	unions  map[Named][]Named
	// predicates holds the function that checks each constrained type.
	predicates map[string]*Function
	// replaced holds expressions whose value is already in a register.
	replaced map[ast.Expression]string
	current  *body
}

// global is a top-level constant. It lives in a register of the entry
// function, and is also stored for other functions if one of them reads it.
type global struct {
	Variable
	used bool
}

// binding is what a name in scope stands for: a function if function is set,
// otherwise a register.
type binding struct {
	register string
	symbol   symbol.Symbol
	function *Function
}

// body is a function being generated.
type body struct {
	function *Function
	// result is what the Caja function returns; nil for the entry function,
	// whose type is only known in IL.
	result symbol.Symbol
	outer  *body
	scopes []map[string]binding
	types  map[string]Type
	// registerNames counts the registers that asked for each name.
	registerNames map[string]int
	temporaries   int
	labels        int
	// line is the source line being compiled, and written the one the last
	// Location says.
	line, written int
	// jumps holds the labels something jumps to.
	jumps map[Label]bool
	// unreachable is set after an instruction that never continues.
	unreachable bool
}

func (g *generator) unsupported(feature string) {
	panic(&UnsupportedError{Feature: feature, File: g.file, Line: g.current.line})
}

func (g *generator) fail(format string, args ...any) {
	panic(&SourceError{Message: fmt.Sprintf(format, args...), File: g.file, Line: g.current.line})
}

func (g *generator) program(program *ast.Program) {
	g.findReassigned(program)
	entry := &Function{Name: entryName, Result: Nothing}
	g.module.Functions = append(g.module.Functions, entry)
	g.enter(entry, nil)
	g.declareTypes(program)

	statements := program.Statements
	var result ast.Expression
	if len(statements) > 0 {
		result = g.finalValue(statements[len(statements)-1])
	}
	entry.Result = g.scriptResult(program, result)
	if result != nil {
		statements = statements[:len(statements)-1]
	}
	g.statements(statements)
	if result != nil {
		g.at(expressionLine(result))
		g.returnValue(result)
	}
	g.leave()

	g.dropUnusedGlobals(entry)
	for need := range g.needs {
		g.module.Needs = append(g.module.Needs, need)
	}
	sort.Strings(g.module.Needs)
}

func (g *generator) findReassigned(node ast.Node) {
	if assign, ok := node.(*ast.AssignStatement); ok {
		g.reassigned[assign.Name.Value] = true
	}
	for _, child := range ast.Children(node) {
		g.findReassigned(child)
	}
}

// finalValue returns the expression a script ends with, if it has a value.
// Like a final return, it is the script's result.
func (g *generator) finalValue(last ast.Statement) ast.Expression {
	statement, ok := last.(*ast.ExpressionStatement)
	if !ok {
		return nil
	}
	if _, ok := statement.Expression.(*ast.IfExpression); ok {
		return nil
	}
	g.at(expressionLine(statement.Expression))
	if g.typeOf(statement.Expression) == Nothing {
		return nil
	}
	return statement.Expression
}

// scriptResult is the entry function's return type. It only covers the paths
// that return a value; the others have no result.
func (g *generator) scriptResult(program *ast.Program, final ast.Expression) Type {
	var result Type = Nothing
	add := func(value ast.Expression) {
		g.at(expressionLine(value))
		switch typ := g.typeOf(value); {
		case typ == Nothing:
		case result == Nothing || g.assignable(result, typ):
			result = typ
		case !g.assignable(typ, result):
			result = Any
		}
	}
	var find func(node ast.Node)
	find = func(node ast.Node) {
		switch n := node.(type) {
		case *ast.FunctionLiteral:
			return
		case *ast.ReturnStatement:
			if n.ReturnValue != nil {
				add(n.ReturnValue)
			}
		}
		for _, child := range ast.Children(node) {
			find(child)
		}
	}
	find(program)
	if final != nil {
		add(final)
	}
	return result
}

func (g *generator) dropUnusedGlobals(entry *Function) {
	kept := entry.Body[:0]
	for _, line := range entry.Body {
		if store, ok := line.(Instruction); ok && store.Name == "gstore" {
			register := strings.TrimPrefix(string(store.Operands[1]), "%")
			if !g.globals[register].used {
				continue
			}
		}
		kept = append(kept, line)
	}
	entry.Body = kept
	for _, global := range g.globals {
		if global.used {
			g.module.Globals = append(g.module.Globals, global.Variable)
		}
	}
	sort.Slice(g.module.Globals, func(i, j int) bool {
		return g.module.Globals[i].Name < g.module.Globals[j].Name
	})
}

// --- functions and scopes ---

func (g *generator) enter(function *Function, result symbol.Symbol) {
	line := 0
	if g.current != nil {
		line = g.current.line
	}
	g.current = &body{
		function:      function,
		result:        result,
		types:         map[string]Type{},
		outer:         g.current,
		scopes:        []map[string]binding{{}},
		registerNames: map[string]int{},
		jumps:         map[Label]bool{},
		line:          line,
	}
}

func (g *generator) leave() {
	if !g.current.unreachable {
		if g.current.outer == nil || g.current.function.Result == Nothing {
			g.returnNothing()
		} else {
			g.emit("trap", Text("the function ended without returning a value"))
		}
	}
	g.current = g.current.outer
}

func (g *generator) at(line int) {
	// Some synthesized nodes have no position; they belong to the last one.
	if line > 0 {
		g.current.line = line
	}
}

func (g *generator) emit(name string, operands ...Operand) {
	g.emitWith("", name, operands...)
}

// emitWith adds a comment to the instruction.
func (g *generator) emitWith(comment, name string, operands ...Operand) {
	b := g.current
	if b.unreachable {
		return
	}
	if b.line != b.written {
		b.function.Body = append(b.function.Body, Location{Line: b.line})
		b.written = b.line
	}
	b.function.Body = append(b.function.Body, Instruction{Name: name, Operands: operands, Comment: comment})
	switch name {
	case "jmp", "brtrue", "brfalse", "brnil":
		b.jumps[Label(operands[len(operands)-1])] = true
	}
	switch name {
	case "jmp", "ret", "trap", "tailcall":
		b.unreachable = true
	}
}

func (g *generator) newLabel(name string) Label {
	g.current.labels++
	return Label(fmt.Sprintf("%s%d", name, g.current.labels))
}

// place puts a label here, unless nothing jumps to it.
func (g *generator) place(label Label) {
	if !g.current.jumps[label] {
		return
	}
	g.current.function.Body = append(g.current.function.Body, label)
	g.current.unreachable = false
}

// newRegister declares a register named after a variable, or a numbered
// temporary if name is empty.
func (g *generator) newRegister(name string, typ Type) string {
	b := g.current
	if name == "" {
		b.temporaries++
		name = fmt.Sprint(b.temporaries)
	} else {
		name = unique(b.registerNames, name)
	}
	b.function.Registers = append(b.function.Registers, Variable{Name: name, Type: typ})
	b.types[name] = typ
	return name
}

func unique(taken map[string]int, name string) string {
	taken[name]++
	if taken[name] > 1 {
		return fmt.Sprintf("%s.%d", name, taken[name])
	}
	return name
}

func (g *generator) bind(name string, value binding) {
	g.current.scopes[len(g.current.scopes)-1][name] = value
}

func (b *body) find(name string) (binding, bool) {
	for i := len(b.scopes) - 1; i >= 0; i-- {
		if found, ok := b.scopes[i][name]; ok {
			return found, true
		}
	}
	return binding{}, false
}

// lookup resolves a name to a function, or to a register of this function.
func (g *generator) lookup(name string) binding {
	if found, ok := g.current.find(name); ok {
		return found
	}
	for outer := g.current.outer; outer != nil; outer = outer.outer {
		found, ok := outer.find(name)
		if !ok {
			continue
		}
		if found.function != nil {
			return found
		}
		if constant, ok := g.globals[found.register]; ok && outer.outer == nil {
			constant.used = true
			register := g.newRegister("", constant.Type)
			g.emit("gload", Register(register), Global(constant.Name))
			return binding{register: register, symbol: found.symbol}
		}
		g.unsupported(fmt.Sprintf("a function that uses the outer variable '%s'", name))
	}
	g.unsupported(fmt.Sprintf("the name '%s'", name))
	return binding{}
}

// --- types ---

func (g *generator) typeOf(node ast.Node) Type {
	found, ok := g.analyzer.GetSymbol(node)
	if !ok {
		g.unsupported(fmt.Sprintf("the expression '%s'", node.String()))
	}
	return g.typeFor(found)
}

func (g *generator) typeFor(s symbol.Symbol) Type {
	switch s := s.(type) {
	case nil:
		return Nothing
	case *symbol.NullSymbol:
		return Any
	case *symbol.NullableSymbol:
		return OrNil(g.typeFor(s.Underlying))
	case *symbol.ArraySymbol:
		return Array{g.typeFor(s.ElementSymbol())}
	case *symbol.MapSymbol:
		key := g.typeFor(s.Key)
		if key != Number && key != String && key != Any {
			g.unsupported("structs as map keys")
		}
		return Map{key, g.typeFor(s.Value)}
	case *symbol.EnumSymbol:
		return g.basicType(s.BackingType, s)
	case *symbol.ConstraintSymbol:
		return g.typeFor(s.BaseType)
	case *symbol.StructInstanceSymbol:
		return g.named(s.Def.Name, s)
	case *symbol.StructDefSymbol:
		if s.Name == "Nothing" {
			return Nothing
		}
		return g.named(s.Name, s)
	case *symbol.UnionSymbol:
		return g.named(s.Name, s)
	case *symbol.BasicSymbol:
		return g.basicType(s.Type(), s)
	case *symbol.FunctionSymbol:
		g.unsupported("functions as values")
	case *symbol.AsyncSymbol:
		g.unsupported("async")
	}
	// Other kinds of symbol can report the type they wrap, so what Type says
	// doesn't help.
	g.unsupported(fmt.Sprintf("values of type %s", s.String()))
	return nil
}

func (g *generator) basicType(typ environment.ObjectType, s symbol.Symbol) Type {
	switch typ {
	case environment.NUMBER_OBJ:
		return Number
	case environment.STRING_OBJ:
		return String
	case environment.BOOLEAN_OBJ:
		return Boolean
	case environment.ANY_OBJ:
		return Any
	case environment.NULL_OBJ:
		return Nothing
	}
	g.unsupported(fmt.Sprintf("values of type %s", s.String()))
	return nil
}

// named returns a struct or a union this program declares.
func (g *generator) named(name string, s symbol.Symbol) Type {
	typ := Named(g.moduleName + "." + name)
	_, isStruct := g.structs[typ]
	_, isUnion := g.unions[typ]
	if !isStruct && !isUnion {
		g.unsupported(fmt.Sprintf("values of type %s", s.String()))
	}
	return typ
}

// declareTypes declares every struct and union, before anything refers to one.
func (g *generator) declareTypes(program *ast.Program) {
	name := func(identifier *ast.Identifier) Named {
		return Named(g.moduleName + "." + identifier.Value)
	}
	for _, statement := range program.Statements {
		switch s := statement.(type) {
		case *ast.TypeAliasStatement:
			if s.StructDefinition != nil {
				g.structs[name(s.Name)] = map[string]Type{}
			}
		case *ast.UnionStatement:
			for _, variant := range s.Variants {
				definition, _ := g.analyzer.GetSymbol(variant)
				g.at(variant.Token.Line)
				structure, ok := definition.(*symbol.StructDefSymbol)
				if !ok {
					g.unsupported(fmt.Sprintf("the variant '%s'", variant.Value))
				}
				// An alias can name a struct too.
				g.unions[name(s.Name)] = append(g.unions[name(s.Name)], Named(g.moduleName+"."+structure.Name))
			}
		}
	}
	for _, statement := range program.Statements {
		switch s := statement.(type) {
		case *ast.TypeAliasStatement:
			if s.StructDefinition == nil {
				continue
			}
			g.at(s.Token.Line)
			if len(s.TypeParameters) > 0 {
				g.unsupported("generic structs")
			}
			found, _ := g.analyzer.GetGlobalType(s.Name.Value)
			definition, ok := found.(*symbol.StructDefSymbol)
			if !ok {
				g.unsupported(fmt.Sprintf("the struct '%s'", s.Name.Value))
			}
			declaration := TypeDeclaration{Name: name(s.Name)}
			for _, field := range s.StructDefinition.Fields {
				g.at(field.Name.Token.Line)
				typ := g.typeFor(definition.Fields[field.Name.Value].Type)
				g.structs[declaration.Name][field.Name.Value] = typ
				declaration.Fields = append(declaration.Fields, Variable{Name: field.Name.Value, Type: typ})
			}
			g.module.Types = append(g.module.Types, declaration)
		case *ast.UnionStatement:
			declaration := TypeDeclaration{Name: name(s.Name), Variants: g.unions[name(s.Name)]}
			g.module.Types = append(g.module.Types, declaration)
		}
	}
}

// assignable tells whether every value of type given also has type wanted. The
// runtime's verifier has the same rule.
func (g *generator) assignable(given, wanted Type) bool {
	if given == wanted || wanted == Any && given != Nothing {
		return true
	}
	if to, ok := wanted.(Nullable); ok {
		return given != Nothing && g.assignable(NotNil(given), to.Value)
	}
	switch from := given.(type) {
	case Array:
		to, ok := wanted.(Array)
		return ok && g.assignable(from.Item, to.Item)
	case Map:
		to, ok := wanted.(Map)
		return ok && g.assignable(from.Key, to.Key) && g.assignable(from.Value, to.Value)
	case Named:
		if to, ok := wanted.(Named); ok {
			return slices.Contains(g.unions[to], from)
		}
	}
	return false
}

// typeIn returns a register's type.
func (g *generator) typeIn(register string) Type { return g.current.types[register] }

// ensure returns a register that holds the same value with the type wanted.
// The program stops if the value turns out to have another.
func (g *generator) ensure(register string, wanted Type) string {
	if g.assignable(g.typeIn(register), wanted) {
		return register
	}
	checked := g.newRegister("", wanted)
	g.emit("check", Register(checked), Register(register), Operand(wanted.String()))
	return checked
}

// store puts a register's value in another.
func (g *generator) store(destination, source string) {
	if g.assignable(g.typeIn(source), g.typeIn(destination)) {
		g.emit("copy", Register(destination), Register(source))
		return
	}
	g.emit("check", Register(destination), Register(source), Operand(g.typeIn(destination).String()))
}

// --- statements ---

func (g *generator) statements(statements []ast.Statement) {
	for _, statement := range statements {
		g.statement(statement)
	}
}

func (g *generator) block(block *ast.BlockStatement) {
	b := g.current
	b.scopes = append(b.scopes, map[string]binding{})
	g.statements(block.Statements)
	b.scopes = b.scopes[:len(b.scopes)-1]
}

func (g *generator) statement(statement ast.Statement) {
	switch s := statement.(type) {
	case *ast.ImportStatement:
		g.at(s.Token.Line)
		if _, _, builtin := symbol.GetStandardModule(s.Path); !builtin {
			g.unsupported(fmt.Sprintf("importing '%s'", s.Path))
		}
	case *ast.LetStatement:
		g.at(s.Token.Line)
		if s.IsActive {
			g.unsupported("active variables")
		}
		g.declare(s.Name, s.Value, false)
	case *ast.ConstStatement:
		g.at(s.Token.Line)
		g.declare(s.Name, s.Value, true)
	case *ast.AssignStatement:
		g.at(s.Token.Line)
		variable := g.lookup(s.Name.Value)
		if variable.function != nil {
			g.unsupported("functions as values")
		}
		g.assign(variable, s.Value)
	case *ast.ReturnStatement:
		g.at(s.Token.Line)
		g.returnValue(s.ReturnValue)
	case *ast.BlockStatement:
		g.block(s)
	case *ast.ExpressionStatement:
		g.at(expressionLine(s.Expression))
		if conditional, ok := s.Expression.(*ast.IfExpression); ok {
			g.conditional(conditional)
			return
		}
		g.evaluate(s.Expression, "")
	case *ast.TypeAliasStatement, *ast.UnionStatement, *ast.EnumStatement:
		// declareTypes has declared the first two, and enums disappear.
	case *ast.TypeConstraintStatement:
		g.at(s.Token.Line)
		g.constraint(s)
	case *ast.IndexAssignmentStatement:
		g.at(s.Token.Line)
		g.write(&ast.IndexExpression{Token: s.Token, Left: s.Left, Index: s.Index}, s.Left, s.Value)
	case *ast.PropertyAssignmentStatement:
		g.at(s.Token.Line)
		target := &ast.PropertyExpression{Token: s.Token, Object: s.Object, Property: s.Property, Safe: s.Safe}
		g.write(target, s.Object, s.Value)
	case *ast.AwaitStatement:
		g.at(s.Token.Line)
		g.unsupported("await")
	default:
		g.unsupported(fmt.Sprintf("the statement '%s'", statement.TokenLiteral()))
	}
}

func (g *generator) declare(identifier *ast.Identifier, value ast.Expression, constant bool) {
	name := identifier.Value
	if literal, ok := value.(*ast.FunctionLiteral); ok {
		if g.reassigned[name] {
			g.unsupported(fmt.Sprintf("the function variable '%s', which is reassigned", name))
		}
		g.bind(name, binding{function: g.function(name, literal, true)})
		return
	}
	declared, ok := g.analyzer.GetSymbol(identifier)
	if !ok {
		g.unsupported(fmt.Sprintf("the variable '%s'", name))
	}
	typ := g.typeFor(declared)
	if typ == Nothing {
		g.unsupported("a variable without a value")
	}
	register := g.newRegister(name, typ)
	g.evaluateAs(value, declared, register)
	g.bind(name, binding{register: register, symbol: declared})
	if constant && g.current.outer == nil && len(g.current.scopes) == 1 {
		constant := &global{Variable: Variable{Name: g.moduleName + "." + register, Type: typ}}
		g.globals[register] = constant
		g.emit("gstore", Global(constant.Name), Register(register))
	}
}

// function generates a function. With bound, its body can call it by name.
func (g *generator) function(name string, literal *ast.FunctionLiteral, bound bool) *Function {
	if literal.IsMemo {
		g.unsupported("memo functions")
	}
	if len(literal.TypeParameters) > 0 {
		g.unsupported("generic functions")
	}
	found, _ := g.analyzer.GetSymbol(literal)
	signature, ok := found.(*symbol.FunctionSymbol)
	if !ok {
		g.unsupported(fmt.Sprintf("the function '%s'", name))
	}
	prefix := g.moduleName
	if g.current.outer != nil {
		prefix = g.current.function.Name
	}
	function := &Function{
		Name:   unique(g.names, prefix+"."+name),
		Result: g.typeFor(signature.ReturnType()),
		source: signature,
	}
	g.module.Functions = append(g.module.Functions, function)
	if bound {
		g.bind(name, binding{function: function})
	}
	g.enter(function, signature.ReturnType())
	for i, parameter := range literal.Parameters {
		typ := g.typeFor(signature.ParamTypes()[i])
		register := unique(g.current.registerNames, parameter.Name)
		function.Parameters = append(function.Parameters, Variable{Name: register, Type: typ})
		g.current.types[register] = typ
		g.bind(parameter.Name, binding{register: register, symbol: signature.ParamTypes()[i]})
	}
	g.statements(literal.Body.Statements)
	g.leave()
	return function
}

// constraint generates the function that checks a constrained type.
func (g *generator) constraint(s *ast.TypeConstraintStatement) {
	switch predicate := s.Predicate.(type) {
	case *ast.FunctionLiteral:
		g.predicates[s.Name.Value] = g.function(s.Name.Value, predicate, false)
		return
	case *ast.Identifier:
		if function, ok := g.known(predicate.Value); ok {
			g.predicates[s.Name.Value] = function
			return
		}
	}
	g.unsupported("a constraint that isn't a function")
}

func (g *generator) assign(variable binding, value ast.Expression) {
	// and/or set their destination before they are done reading, and the
	// value may read the variable.
	if infix, ok := value.(*ast.InfixExpression); ok && isShortCircuit(infix.Operator) {
		g.store(variable.register, g.evaluateAs(value, variable.symbol, ""))
		return
	}
	g.evaluateAs(value, variable.symbol, variable.register)
}

// write compiles an assignment to a field or an element. The target is the
// whole left side, and container what it is a part of.
func (g *generator) write(target, container ast.Expression, value ast.Expression) {
	end := g.newLabel("end")
	root, steps, typ := g.path(target, end)
	wanted, ok := g.analyzer.GetSymbol(container)
	if !ok {
		g.unsupported(fmt.Sprintf("writing to '%s'", target.String()))
	}
	register := g.ensure(g.evaluateAs(value, partOf(wanted, target), ""), typ)
	g.emit("set", Path(root, steps), Register(register))
	g.place(end)
}

// partOf returns what a container holds at the end of a path.
func partOf(container symbol.Symbol, target ast.Expression) symbol.Symbol {
	switch s := container.(type) {
	case *symbol.NullableSymbol:
		return partOf(s.Underlying, target)
	case *symbol.ConstraintSymbol:
		return partOf(s.BaseType, target)
	case *symbol.ArraySymbol:
		return s.ElementSymbol()
	case *symbol.MapSymbol:
		return s.Value
	case *symbol.StructInstanceSymbol:
		return partOf(s.Def, target)
	case *symbol.StructDefSymbol:
		if property, ok := target.(*ast.PropertyExpression); ok {
			return s.Fields[property.Property.Value].Type
		}
	}
	return symbol.AnySymbol()
}

// path compiles everything a read or a write goes through. It returns the
// register the path starts at, its steps, and the type they lead to. A nil
// before a ?. jumps to the label.
func (g *generator) path(target ast.Expression, ifNil Label) (string, []string, Type) {
	var container ast.Expression
	switch n := target.(type) {
	case *ast.IndexExpression:
		container = n.Left
	case *ast.PropertyExpression:
		container = n.Object
	}
	var root string
	var steps []string
	var typ Type
	if _, done := g.replaced[container]; !done && g.isPath(container) {
		root, steps, typ = g.path(container, ifNil)
	} else {
		root = g.value(container)
		typ = g.typeIn(root)
	}
	if n, ok := target.(*ast.PropertyExpression); ok {
		if _, nullable := typ.(Nullable); n.Safe && nullable {
			register := root
			if len(steps) > 0 {
				register = g.newRegister("", typ)
				g.emit("get", Register(register), Path(root, steps))
			}
			g.emit("brnil", Register(register), Target(string(ifNil)))
		}
		owner, _ := NotNil(typ).(Named)
		field, ok := g.structs[owner][n.Property.Value]
		if !ok {
			g.unsupported(fmt.Sprintf("'%s'", target.String()))
		}
		return root, append(steps, "."+n.Property.Value), field
	}
	index := g.value(target.(*ast.IndexExpression).Index)
	var item, key Type
	switch container := NotNil(typ).(type) {
	case Array:
		key, item = Number, container.Item
	case Map:
		key, item = container.Key, container.Value
	default:
		g.unsupported(fmt.Sprintf("an element of a value of type %s", typ))
	}
	return root, append(steps, "[%"+g.ensure(index, key)+"]"), item
}

// isPath tells whether an expression reads a part of another value.
func (g *generator) isPath(n ast.Expression) bool {
	switch n := n.(type) {
	case *ast.IndexExpression:
		return true
	case *ast.PropertyExpression:
		found, _ := g.analyzer.GetSymbol(n.Object)
		switch found.(type) {
		case *symbol.EnumSymbol, *symbol.ModuleSymbol:
			return false
		}
		return true
	}
	return false
}

func (g *generator) returnValue(value ast.Expression) {
	if value == nil {
		g.returnNothing()
		return
	}
	if call, ok := value.(*ast.CallExpression); ok {
		if name, ok := call.Function.(*ast.Identifier); ok {
			// Only calls to itself: replacing the frame loses it from the
			// calls an error lists, which matters less between equal ones.
			if callee, ok := g.known(name.Value); ok && callee == g.current.function {
				g.emit("tailcall", Call("@"+callee.Name, g.arguments(call, callee.source.ParamTypes())))
				return
			}
		}
	}
	register := g.evaluateAs(value, g.current.result, "")
	if register == "" || g.current.function.Result == Nothing {
		g.returnNothing()
		return
	}
	g.emit("ret", Register(g.ensure(register, g.current.function.Result)))
}

// returnNothing ends the function without a value. A script may do that even
// if it returns one on other paths; it then has no result.
func (g *generator) returnNothing() { g.emit("ret") }

// known returns the function a name is bound to, if it is one.
func (g *generator) known(name string) (*Function, bool) {
	for b := g.current; b != nil; b = b.outer {
		if found, ok := b.find(name); ok {
			return found.function, found.function != nil
		}
	}
	return nil, false
}

func (g *generator) conditional(n *ast.IfExpression) {
	condition := g.operand(n.Condition, Boolean)
	end := g.newLabel("end")
	if n.Alternative == nil {
		g.emit("brfalse", Register(condition), Target(string(end)))
		g.block(n.Consequence)
		g.place(end)
		return
	}
	otherwise := g.newLabel("else")
	g.emit("brfalse", Register(condition), Target(string(otherwise)))
	g.block(n.Consequence)
	g.emit("jmp", Target(string(end)))
	g.place(otherwise)
	g.block(n.Alternative)
	g.place(end)
}

// --- expressions ---

// value evaluates an expression that must have a value.
func (g *generator) value(n ast.Expression) string {
	register := g.evaluate(n, "")
	if register == "" {
		g.unsupported("using the result of a function that returns nothing")
	}
	return register
}

// operand evaluates an expression that must have the given type.
func (g *generator) operand(n ast.Expression, typ Type) string {
	return g.ensure(g.value(n), typ)
}

// evaluateAs is evaluate for a value that goes where one of the wanted type is
// expected. That decides the type of an empty literal, and whether a
// constraint has to be checked. Without a wanted symbol it is just evaluate.
func (g *generator) evaluateAs(n ast.Expression, wanted symbol.Symbol, destination string) string {
	if wanted == nil {
		return g.evaluate(n, destination)
	}
	typ := g.typeFor(wanted)
	if typ == Nothing {
		return g.evaluate(n, destination)
	}
	if destination == "" {
		switch n.(type) {
		case *ast.NilLiteral:
			destination = g.newRegister("", OrNil(typ))
		case *ast.ArrayLiteral, *ast.MapLiteral:
			destination = g.newRegister("", typ)
		}
	}
	switch n := n.(type) {
	case *ast.ArrayLiteral:
		if array, ok := withoutNil(wanted).(*symbol.ArraySymbol); ok {
			g.array(n, array.ElementSymbol(), destination)
			return destination
		}
	case *ast.MapLiteral:
		if m, ok := withoutNil(wanted).(*symbol.MapSymbol); ok {
			g.mapping(n, m.Key, m.Value, destination)
			return destination
		}
	}
	given, _ := g.analyzer.GetSymbol(n)
	if constraint := g.unchecked(given, wanted); constraint != nil {
		return g.constrained(n, constraint, destination)
	}
	register := g.evaluate(n, destination)
	if register == "" {
		g.unsupported("using the result of a function that returns nothing")
	}
	return g.ensure(register, typ)
}

func withoutNil(s symbol.Symbol) symbol.Symbol {
	if nullable, ok := s.(*symbol.NullableSymbol); ok {
		return nullable.Underlying
	}
	return s
}

// unchecked returns the constraint that a value of type given still has to
// pass to become a wanted, if any.
func (g *generator) unchecked(given, wanted symbol.Symbol) *symbol.ConstraintSymbol {
	switch to := wanted.(type) {
	case *symbol.NullableSymbol:
		constraint, ok := to.Underlying.(*symbol.ConstraintSymbol)
		if !ok {
			return g.unchecked(withoutNil(given), to.Underlying)
		}
		if _, isNil := given.(*symbol.NullSymbol); isNil {
			return nil
		}
		if from, ok := withoutNil(given).(*symbol.ConstraintSymbol); ok && from.Name == constraint.Name {
			return nil
		}
		return constraint
	case *symbol.ArraySymbol:
		if from, ok := given.(*symbol.ArraySymbol); ok && g.unchecked(from.ElementSymbol(), to.ElementSymbol()) != nil {
			g.unsupported("turning an array into one of a constrained type")
		}
	case *symbol.MapSymbol:
		if from, ok := given.(*symbol.MapSymbol); ok && g.unchecked(from.Value, to.Value) != nil {
			g.unsupported("turning a map into one of a constrained type")
		}
	}
	return nil
}

// constrained gives the value if it passes the constraint, otherwise nil.
func (g *generator) constrained(n ast.Expression, constraint *symbol.ConstraintSymbol, destination string) string {
	predicate, ok := g.predicates[constraint.Name]
	if !ok {
		g.unsupported(fmt.Sprintf("the constraint '%s'", constraint.Name))
	}
	base := g.typeFor(constraint.BaseType)
	value := g.value(n)
	if destination == "" {
		destination = g.newRegister("", OrNil(base))
	}
	rejected, end := g.newLabel("rejected"), g.newLabel("end")
	if _, nullable := g.typeIn(value).(Nullable); nullable || g.typeIn(value) == Any {
		g.emit("brnil", Register(value), Target(string(rejected)))
	}
	value = g.ensure(value, base)
	accepted := g.newRegister("", Boolean)
	g.emit("call", Register(accepted), Call("@"+predicate.Name, []string{value}))
	g.emit("brfalse", Register(accepted), Target(string(rejected)))
	g.store(destination, value)
	g.orNil(destination, rejected, end)
	return destination
}

// orNil ends a value that can turn out to be nil: code that jumps to ifNil
// gets nil, and code that arrives here keeps what it has.
func (g *generator) orNil(destination string, ifNil, end Label) {
	if !g.current.jumps[ifNil] {
		return
	}
	g.emit("jmp", Target(string(end)))
	g.place(ifNil)
	g.emit("const", Register(destination), "nil")
	g.place(end)
}

// evaluate compiles an expression and returns the register that holds it. If
// destination isn't empty, that is the register. A call that returns nothing
// gives an empty name.
func (g *generator) evaluate(expression ast.Expression, destination string) string {
	register, ok := g.replaced[expression]
	if !ok {
		register = g.produce(expression, destination)
	}
	if destination == "" || register == destination || register == "" {
		return register
	}
	g.store(destination, register)
	return destination
}

// produce is evaluate, except that the value may end up in another register
// than the destination.
func (g *generator) produce(expression ast.Expression, destination string) string {
	target := func(typ Type) string {
		if destination == "" || !g.assignable(typ, g.typeIn(destination)) {
			return g.newRegister("", typ)
		}
		return destination
	}
	constant := func(typ Type, literal Operand) string {
		register := target(typ)
		g.emit("const", Register(register), literal)
		return register
	}
	outerLine := g.current.line
	g.at(expressionLine(expression))
	// The rest of the outer expression goes back to its own line.
	defer func() { g.current.line = outerLine }()

	switch n := expression.(type) {
	case *ast.NumberLiteral:
		return constant(Number, g.number(n))
	case *ast.StringLiteral:
		return constant(String, Text(n.Value))
	case *ast.BooleanLiteral:
		return constant(Boolean, Operand(fmt.Sprint(n.Value)))
	case *ast.InterpolatedStringLiteral:
		return g.interpolation(n, target)
	case *ast.Identifier:
		found := g.lookup(n.Value)
		if found.function != nil {
			g.unsupported("functions as values")
		}
		return found.register
	case *ast.PrefixExpression:
		return g.prefix(n, target)
	case *ast.InfixExpression:
		return g.infix(n, target)
	case *ast.CallExpression:
		return g.call(n, target)
	case *ast.NilLiteral:
		if destination != "" && OrNil(g.typeIn(destination)) == g.typeIn(destination) {
			return constant(g.typeIn(destination), "nil")
		}
		return constant(Any, "nil")
	case *ast.ArrayLiteral:
		item := symbol.Symbol(symbol.AnySymbol())
		if len(n.Elements) > 0 {
			item, _ = g.analyzer.GetSymbol(n.Elements[0])
		}
		register := target(Array{g.typeFor(item)})
		g.array(n, item, register)
		return register
	case *ast.MapLiteral:
		found, _ := g.analyzer.GetSymbol(n)
		m, ok := found.(*symbol.MapSymbol)
		if !ok {
			g.unsupported("this map")
		}
		register := target(g.typeFor(m))
		g.mapping(n, m.Key, m.Value, register)
		return register
	case *ast.StructLiteral:
		return g.structure(n, target)
	case *ast.PropertyExpression, *ast.IndexExpression:
		return g.read(n, target)
	case *ast.IsExpression:
		return g.is(n, target)
	case *ast.SafePipeExpression:
		return g.safePipe(n, target)
	case *ast.DateLiteral:
		g.unsupported("dates")
	case *ast.FunctionLiteral:
		g.unsupported("functions as values")
	case *ast.IfExpression:
		g.unsupported("if as a value")
	case *ast.StreamPipeExpression:
		g.unsupported("stream pipes")
	case *ast.AsyncExpression:
		g.unsupported("async")
	case *ast.UnwrapExpression:
		g.unsupported("unwrap")
	default:
		g.unsupported(fmt.Sprintf("the expression '%s'", expression.String()))
	}
	return ""
}

// number returns the literal's own digits: its Value is a rounded float64.
func (g *generator) number(n *ast.NumberLiteral) Operand {
	text := n.TokenLiteral()
	if len(strings.Trim(strings.Replace(text, ".", "", 1), "0")) > maxDigits {
		g.fail("the number %s has more than %d significant digits", text, maxDigits)
	}
	return Operand(text)
}

func (g *generator) array(n *ast.ArrayLiteral, item symbol.Symbol, destination string) {
	registers := make([]string, len(n.Elements))
	for i, element := range n.Elements {
		registers[i] = g.evaluateAs(element, item, "")
	}
	g.emit("array", Register(destination), List(registers))
}

func (g *generator) mapping(n *ast.MapLiteral, key, value symbol.Symbol, destination string) {
	keys := make([]ast.Expression, 0, len(n.Pairs))
	for key := range n.Pairs {
		keys = append(keys, key)
	}
	sortBySource(keys)
	var registers []string
	for _, k := range keys {
		registers = append(registers, "%"+g.evaluateAs(k, key, ""), g.evaluateAs(n.Pairs[k], value, ""))
	}
	g.emit("map", Register(destination), Pairs(registers))
}

func (g *generator) structure(n *ast.StructLiteral, target func(Type) string) string {
	found, _ := g.analyzer.GetSymbol(n)
	typ, _ := g.typeOf(n).(Named)
	fields := make([]string, 0, len(n.Fields))
	for field := range n.Fields {
		fields = append(fields, field)
	}
	// Two values can't start at the same place.
	slices.SortFunc(fields, func(a, b string) int { return compareSource(n.Fields[a], n.Fields[b]) })
	var registers []string
	for _, field := range fields {
		wanted := partOf(found, &ast.PropertyExpression{Property: &ast.Identifier{Value: field}})
		registers = append(registers, field, g.evaluateAs(n.Fields[field], wanted, ""))
	}
	register := target(typ)
	g.emit("struct", Register(register), Operand(typ)+" "+Pairs(registers))
	return register
}

// The parser keeps map pairs and struct fields in Go maps, which have no order.
func sortBySource(nodes []ast.Expression) { slices.SortFunc(nodes, compareSource) }

func compareSource(a, b ast.Expression) int {
	x, y := ast.StartToken(a), ast.StartToken(b)
	return cmp.Or(cmp.Compare(x.Line, y.Line), cmp.Compare(x.Column, y.Column))
}

// read compiles a.b and a[b].
func (g *generator) read(n ast.Expression, target func(Type) string) string {
	if !g.isPath(n) {
		property := n.(*ast.PropertyExpression)
		found, _ := g.analyzer.GetSymbol(property.Object)
		enum, ok := found.(*symbol.EnumSymbol)
		if !ok {
			g.unsupported(fmt.Sprintf("'%s'", n.String()))
		}
		name := property.Property.Value
		register := target(g.typeFor(enum))
		g.emitWith(enum.Name+"."+name, "const", Register(register), Text(enum.Members[name]))
		return register
	}
	ifNil, end := g.newLabel("nil"), g.newLabel("end")
	root, steps, typ := g.path(n, ifNil)
	if g.current.jumps[ifNil] {
		typ = OrNil(typ)
	}
	register := target(typ)
	g.emit("get", Register(register), Path(root, steps))
	g.orNil(register, ifNil, end)
	return register
}

func (g *generator) is(n *ast.IsExpression, target func(Type) string) string {
	wanted := NotNil(g.typeOf(n))
	value := g.value(n.Left)
	matches := g.newRegister("", Boolean)
	ifNot, end := g.newLabel("nil"), g.newLabel("end")
	register := target(OrNil(wanted))
	g.emit("is", Register(matches), Register(value), Operand(wanted.String()))
	g.emit("brfalse", Register(matches), Target(string(ifNot)))
	g.emit("check", Register(register), Register(value), Operand(wanted.String()))
	g.orNil(register, ifNot, end)
	return register
}

// safePipe compiles a ?> f: the call, or nil if a is nil.
func (g *generator) safePipe(n *ast.SafePipeExpression, target func(Type) string) string {
	value := g.value(n.Left)
	ifNil, end := g.newLabel("nil"), g.newLabel("end")
	g.emit("brnil", Register(value), Target(string(ifNil)))
	g.replaced[n.Left] = g.ensure(value, NotNil(g.typeIn(value)))
	result := g.evaluate(n.Call, "")
	delete(g.replaced, n.Left)
	if result == "" {
		g.place(ifNil)
		return ""
	}
	register := target(OrNil(g.typeIn(result)))
	g.store(register, result)
	g.orNil(register, ifNil, end)
	return register
}

func (g *generator) interpolation(n *ast.InterpolatedStringLiteral, target func(Type) string) string {
	var parts []Operand
	for _, segment := range n.Segments {
		if segment.Expr == nil {
			if segment.Text != "" {
				part := g.newRegister("", String)
				g.emit("const", Register(part), Text(segment.Text))
				parts = append(parts, Register(part))
			}
			continue
		}
		part := g.value(segment.Expr)
		if g.typeIn(part) != String {
			text := g.newRegister("", String)
			g.emit("text", Register(text), Register(part))
			part = text
		}
		parts = append(parts, Register(part))
	}
	destination := target(String)
	if len(parts) == 1 {
		g.emit("copy", Register(destination), parts[0])
	} else {
		g.emit("concat", append([]Operand{Register(destination)}, parts...)...)
	}
	return destination
}

func (g *generator) prefix(n *ast.PrefixExpression, target func(Type) string) string {
	if literal, ok := n.Right.(*ast.NumberLiteral); ok && n.Operator == "-" {
		register := target(Number)
		g.emit("const", Register(register), "-"+g.number(literal))
		return register
	}
	switch n.Operator {
	case "-":
		operand := g.operand(n.Right, Number)
		register := target(Number)
		g.emit("neg", Register(register), Register(operand))
		return register
	case "!":
		operand := g.operand(n.Right, Boolean)
		register := target(Boolean)
		g.emit("not", Register(register), Register(operand))
		return register
	case "move":
		// The analyzer has checked that nothing uses the variable again, so
		// this is its last read, and the runtime moves the value by itself.
		return g.value(n.Right)
	}
	g.unsupported(fmt.Sprintf("the operator '%s'", n.Operator))
	return ""
}

var operators = map[string]struct {
	instruction string
	result      Basic
}{
	"+": {"add", Number}, "-": {"sub", Number}, "*": {"mul", Number},
	"/": {"div", Number}, "%": {"mod", Number}, "^": {"pow", Number},
	"<": {"lt", Boolean}, "<=": {"le", Boolean}, ">": {"gt", Boolean}, ">=": {"ge", Boolean},
	"==": {"eq", Boolean}, "!=": {"ne", Boolean}, "xor": {"xor", Boolean},
}

func isShortCircuit(operator string) bool { return operator == "and" || operator == "or" }

func (g *generator) infix(n *ast.InfixExpression, target func(Type) string) string {
	if isShortCircuit(n.Operator) {
		// The left side decides on its own if it is false for "and", or true
		// for "or". Otherwise the result is the right side.
		register := target(Boolean)
		end := g.newLabel(n.Operator)
		g.evaluate(n.Left, register)
		branch := "brfalse"
		if n.Operator == "or" {
			branch = "brtrue"
		}
		g.emit(branch, Register(register), Target(string(end)))
		g.evaluate(n.Right, register)
		g.place(end)
		return register
	}
	operator, ok := operators[n.Operator]
	if !ok {
		g.unsupported(fmt.Sprintf("the operator '%s'", n.Operator))
	}
	left, right := g.value(n.Left), g.value(n.Right)
	operands := Type(Number)
	switch n.Operator {
	case "==", "!=":
		operands = Any
	case "xor":
		operands = Boolean
	case "+":
		// The analyzer lets one side be of any type.
		if NotNil(g.typeIn(left)) == String || NotNil(g.typeIn(right)) == String {
			operands = String
			operator.instruction, operator.result = "concat", String
		} else if g.typeIn(left) == Any && g.typeIn(right) == Any {
			g.unsupported("adding values of an unknown type")
		}
	}
	left, right = g.ensure(left, operands), g.ensure(right, operands)
	register := target(operator.result)
	g.emit(operator.instruction, Register(register), Register(left), Register(right))
	return register
}

// arguments evaluates a call's arguments for parameters of the wanted types.
func (g *generator) arguments(n *ast.CallExpression, wanted []symbol.Symbol) []string {
	if len(n.NamedArguments) > 0 {
		g.unsupported("named arguments")
	}
	if len(n.TypeArguments) > 0 {
		g.unsupported("generic functions")
	}
	arguments := make([]string, len(n.Arguments))
	for i, argument := range n.Arguments {
		arguments[i] = g.evaluateAs(argument, wanted[i], "")
	}
	return arguments
}

func (g *generator) call(n *ast.CallExpression, target func(Type) string) string {
	switch callee := n.Function.(type) {
	case *ast.Identifier:
		function, ok := g.known(callee.Value)
		if !ok {
			g.unsupported(fmt.Sprintf("calling '%s'", callee.Value))
		}
		arguments := g.arguments(n, function.source.ParamTypes())
		if function.Result == Nothing {
			g.emit("call", Discard, Call("@"+function.Name, arguments))
			return ""
		}
		register := target(function.Result)
		g.emit("call", Register(register), Call("@"+function.Name, arguments))
		return register
	case *ast.PropertyExpression:
		if _, ok := g.analyzer.GetUFCSModulePath(callee); ok {
			g.unsupported(fmt.Sprintf("the dot call '%s'", callee.String()))
		}
		return g.builtin(callee, n, target)
	}
	g.unsupported("calling a function value")
	return ""
}

func (g *generator) builtin(callee *ast.PropertyExpression, n *ast.CallExpression, target func(Type) string) string {
	found, _ := g.analyzer.GetSymbol(callee.Object)
	module, ok := found.(*symbol.ModuleSymbol)
	if !ok {
		g.unsupported("calling a function value")
	}
	name := module.Name() + "." + callee.Property.Value
	if len(n.NamedArguments) > 0 || len(n.TypeArguments) > 0 {
		g.unsupported("named or type arguments")
	}
	switch name {
	case "log.info", "log.warn", "log.error", "array.len", "array.push",
		"map.containsKey", "map.delete", "map.keys", "map.values":
	default:
		g.unsupported(name)
	}
	arguments := make([]string, len(n.Arguments))
	for i, argument := range n.Arguments {
		var wanted symbol.Symbol
		if name == "array.push" && i == 1 {
			list, _ := g.analyzer.GetSymbol(n.Arguments[0])
			wanted = partOf(list, nil)
		}
		arguments[i] = g.evaluateAs(argument, wanted, "")
		if arguments[i] == "" {
			g.unsupported("using the result of a function that returns nothing")
		}
	}
	if module.Name() == "log" {
		g.needs["log"] = true
		arguments[0] = g.ensure(arguments[0], String)
		g.emit("sys", Discard, Call(name, arguments))
		return ""
	}

	var result Type
	switch container := NotNil(g.typeIn(arguments[0])).(type) {
	case Array:
		arguments[0] = g.ensure(arguments[0], container)
		result = Number
		if name == "array.push" {
			result = container
			arguments[1] = g.ensure(arguments[1], container.Item)
		}
	case Map:
		arguments[0] = g.ensure(arguments[0], container)
		if len(arguments) > 1 {
			arguments[1] = g.ensure(arguments[1], container.Key)
		}
		switch name {
		case "map.containsKey":
			result = Boolean
		case "map.delete":
			result = container
		case "map.keys":
			result = Array{container.Key}
		case "map.values":
			result = Array{container.Value}
		}
	default:
		g.unsupported(fmt.Sprintf("%s of a value of type %s", name, g.typeIn(arguments[0])))
	}
	register := target(result)
	g.emit("native", Register(register), Call(name, arguments))
	return register
}

// expressionLine returns the source line an error in the expression belongs
// to, or 0 if the parser made it up.
func expressionLine(n ast.Expression) int {
	switch e := n.(type) {
	case *ast.InfixExpression:
		return e.Token.Line
	case *ast.PropertyExpression:
		return expressionLine(e.Object)
	case *ast.IndexExpression:
		return e.Token.Line
	case *ast.CallExpression:
		return expressionLine(e.Function)
	}
	return ast.StartToken(n).Line
}
