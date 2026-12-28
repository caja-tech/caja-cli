package il

import (
	"fmt"
	"path/filepath"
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
	current *body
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
	typ      Type
	function *Function
}

// body is a function being generated.
type body struct {
	function *Function
	outer    *body
	scopes   []map[string]binding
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
	g.enter(entry)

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
		g.emit("ret", Register(g.value(result)))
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

// scriptResult is the entry function's return type.
func (g *generator) scriptResult(program *ast.Program, final ast.Expression) Type {
	var returned []ast.Expression
	var find func(node ast.Node)
	find = func(node ast.Node) {
		switch n := node.(type) {
		case *ast.FunctionLiteral:
			return
		case *ast.ReturnStatement:
			if n.ReturnValue != nil {
				returned = append(returned, n.ReturnValue)
			}
		}
		for _, child := range ast.Children(node) {
			find(child)
		}
	}
	find(program)
	always := final != nil
	if final != nil {
		returned = append(returned, final)
	} else if count := len(program.Statements); count > 0 {
		always = ast.GuaranteesReturn(program.Statements[count-1])
	}
	if len(returned) == 0 {
		return Nothing
	}
	g.at(expressionLine(returned[0]))
	if !always {
		g.unsupported("a script that returns a value on only some paths")
	}
	result := g.typeOf(returned[0])
	for _, value := range returned[1:] {
		if g.typeOf(value) != result {
			g.at(expressionLine(value))
			g.unsupported("a script that returns values of different types")
		}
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

func (g *generator) enter(function *Function) {
	line := 0
	if g.current != nil {
		line = g.current.line
	}
	g.current = &body{
		function:      function,
		outer:         g.current,
		scopes:        []map[string]binding{{}},
		registerNames: map[string]int{},
		jumps:         map[Label]bool{},
		line:          line,
	}
}

func (g *generator) leave() {
	if !g.current.unreachable {
		if g.current.function.Result == Nothing {
			g.emit("ret")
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
	b := g.current
	if b.unreachable {
		return
	}
	if b.line != b.written {
		b.function.Body = append(b.function.Body, Location{Line: b.line})
		b.written = b.line
	}
	b.function.Body = append(b.function.Body, Instruction{Name: name, Operands: operands})
	switch name {
	case "jmp", "brtrue", "brfalse":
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
			register := g.newRegister("", found.typ)
			g.emit("gload", Register(register), Global(constant.Name))
			return binding{register: register, typ: found.typ}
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
	if isNothing(s) {
		return Nothing
	}
	// Other kinds of symbol report the type they wrap, so only a basic one
	// can be trusted to be what Type says.
	if basic, ok := s.(*symbol.BasicSymbol); ok {
		switch basic.Type() {
		case environment.NUMBER_OBJ:
			return Number
		case environment.STRING_OBJ:
			return String
		case environment.BOOLEAN_OBJ:
			return Boolean
		case environment.ANY_OBJ:
			return Any
		}
	}
	switch s.(type) {
	case *symbol.FunctionSymbol:
		g.unsupported("functions as values")
	case *symbol.AsyncSymbol:
		g.unsupported("async")
	}
	g.unsupported(fmt.Sprintf("values of type %s", s.String()))
	return Nothing
}

func isNothing(s symbol.Symbol) bool {
	if s == nil || s.Type() == environment.NULL_OBJ {
		return true
	}
	definition, ok := s.(*symbol.StructDefSymbol)
	return ok && definition.Name == "Nothing"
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
		g.declare(s.Name.Value, s.Value, false)
	case *ast.ConstStatement:
		g.at(s.Token.Line)
		g.declare(s.Name.Value, s.Value, true)
	case *ast.AssignStatement:
		g.at(s.Token.Line)
		g.assign(g.lookup(s.Name.Value).register, s.Value)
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
	case *ast.TypeAliasStatement:
		g.at(s.Token.Line)
		if s.StructDefinition != nil {
			g.unsupported("structs")
		}
	case *ast.UnionStatement:
		g.at(s.Token.Line)
		g.unsupported("unions")
	case *ast.EnumStatement:
		g.at(s.Token.Line)
		g.unsupported("enums")
	case *ast.TypeConstraintStatement:
		g.at(s.Token.Line)
		g.unsupported("constrained types")
	case *ast.IndexAssignmentStatement:
		g.at(s.Token.Line)
		g.unsupported("writing to an element")
	case *ast.PropertyAssignmentStatement:
		g.at(s.Token.Line)
		g.unsupported("writing to a field")
	case *ast.AwaitStatement:
		g.at(s.Token.Line)
		g.unsupported("await")
	default:
		g.unsupported(fmt.Sprintf("the statement '%s'", statement.TokenLiteral()))
	}
}

func (g *generator) declare(name string, value ast.Expression, constant bool) {
	if literal, ok := value.(*ast.FunctionLiteral); ok {
		if g.reassigned[name] {
			g.unsupported(fmt.Sprintf("the function variable '%s', which is reassigned", name))
		}
		g.function(name, literal)
		return
	}
	typ := g.typeOf(value)
	if typ == Nothing {
		g.unsupported("a variable without a value")
	}
	register := g.newRegister(name, typ)
	g.evaluate(value, register)
	g.bind(name, binding{register: register, typ: typ})
	if constant && g.current.outer == nil && len(g.current.scopes) == 1 {
		constant := &global{Variable: Variable{Name: g.moduleName + "." + register, Type: typ}}
		g.globals[register] = constant
		g.emit("gstore", Global(constant.Name), Register(register))
	}
}

func (g *generator) function(name string, literal *ast.FunctionLiteral) {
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
	}
	g.module.Functions = append(g.module.Functions, function)
	// Bound first, so that the body can call it.
	g.bind(name, binding{function: function})
	g.enter(function)
	for i, parameter := range literal.Parameters {
		typ := g.typeFor(signature.ParamTypes()[i])
		register := unique(g.current.registerNames, parameter.Name)
		function.Parameters = append(function.Parameters, Variable{Name: register, Type: typ})
		g.bind(parameter.Name, binding{register: register, typ: typ})
	}
	g.statements(literal.Body.Statements)
	g.leave()
}

func (g *generator) assign(register string, value ast.Expression) {
	// and/or set their destination before they are done reading, and the
	// value may read the variable.
	if infix, ok := value.(*ast.InfixExpression); ok && isShortCircuit(infix.Operator) {
		g.emit("copy", Register(register), Register(g.evaluate(value, "")))
		return
	}
	g.evaluate(value, register)
}

func (g *generator) returnValue(value ast.Expression) {
	if value == nil {
		g.emit("ret")
		return
	}
	if call, ok := value.(*ast.CallExpression); ok {
		if name, ok := call.Function.(*ast.Identifier); ok {
			// Only calls to itself: replacing the frame loses it from the
			// calls an error lists, which matters less between equal ones.
			if callee, ok := g.known(name.Value); ok && callee == g.current.function {
				g.emit("tailcall", Call("@"+callee.Name, g.arguments(call)))
				return
			}
		}
	}
	if g.current.function.Result == Nothing {
		g.evaluate(value, "")
		g.emit("ret")
		return
	}
	g.emit("ret", Register(g.value(value)))
}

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
	condition := g.value(n.Condition)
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

// evaluate compiles an expression and returns the register that holds it. If
// destination isn't empty, that is the register. A call that returns nothing
// gives an empty name.
func (g *generator) evaluate(expression ast.Expression, destination string) string {
	target := func(typ Type) string {
		if destination == "" {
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
		if destination == "" {
			return found.register
		}
		g.emit("copy", Register(destination), Register(found.register))
		return destination
	case *ast.PrefixExpression:
		return g.prefix(n, target)
	case *ast.InfixExpression:
		return g.infix(n, target)
	case *ast.CallExpression:
		return g.call(n, target)
	case *ast.NilLiteral:
		g.unsupported("nil")
	case *ast.DateLiteral:
		g.unsupported("dates")
	case *ast.ArrayLiteral:
		g.unsupported("arrays")
	case *ast.MapLiteral:
		g.unsupported("maps")
	case *ast.StructLiteral:
		g.unsupported("structs")
	case *ast.FunctionLiteral:
		g.unsupported("functions as values")
	case *ast.IndexExpression:
		g.unsupported("reading an element")
	case *ast.PropertyExpression:
		g.unsupported(fmt.Sprintf("'%s'", n.String()))
	case *ast.IfExpression:
		g.unsupported("if as a value")
	case *ast.IsExpression:
		g.unsupported("is")
	case *ast.SafePipeExpression:
		g.unsupported("?>")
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
		if g.typeOf(segment.Expr) != String {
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
	operand := Register(g.value(n.Right))
	switch n.Operator {
	case "-":
		register := target(Number)
		g.emit("neg", Register(register), operand)
		return register
	case "!":
		register := target(Boolean)
		g.emit("not", Register(register), operand)
		return register
	}
	g.unsupported(fmt.Sprintf("the operator '%s'", n.Operator))
	return ""
}

var operators = map[string]struct {
	instruction string
	result      Type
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
	if n.Operator == "+" && g.typeOf(n) == String {
		operator.instruction, operator.result = "concat", String
	}
	left, right := g.value(n.Left), g.value(n.Right)
	register := target(operator.result)
	g.emit(operator.instruction, Register(register), Register(left), Register(right))
	return register
}

func (g *generator) arguments(n *ast.CallExpression) []string {
	if len(n.NamedArguments) > 0 {
		g.unsupported("named arguments")
	}
	if len(n.TypeArguments) > 0 {
		g.unsupported("generic functions")
	}
	arguments := make([]string, len(n.Arguments))
	for i, argument := range n.Arguments {
		arguments[i] = g.value(argument)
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
		arguments := g.arguments(n)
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
		return g.builtin(callee, n)
	}
	g.unsupported("calling a function value")
	return ""
}

func (g *generator) builtin(callee *ast.PropertyExpression, n *ast.CallExpression) string {
	found, _ := g.analyzer.GetSymbol(callee.Object)
	module, ok := found.(*symbol.ModuleSymbol)
	if !ok {
		g.unsupported("calling a function value")
	}
	name := module.Name() + "." + callee.Property.Value
	switch name {
	case "log.info", "log.warn", "log.error":
		g.needs["log"] = true
		g.emit("sys", Discard, Call(name, g.arguments(n)))
		return ""
	}
	g.unsupported(name)
	return ""
}

// expressionLine returns the source line an error in the expression belongs
// to, or 0 if the parser made it up.
func expressionLine(n ast.Expression) int {
	switch e := n.(type) {
	case *ast.NumberLiteral:
		return e.Token.Line
	case *ast.StringLiteral:
		return e.Token.Line
	case *ast.InterpolatedStringLiteral:
		return e.Token.Line
	case *ast.BooleanLiteral:
		return e.Token.Line
	case *ast.Identifier:
		return e.Token.Line
	case *ast.PrefixExpression:
		return e.Token.Line
	case *ast.InfixExpression:
		return e.Token.Line
	case *ast.PropertyExpression:
		return expressionLine(e.Object)
	case *ast.CallExpression:
		return expressionLine(e.Function)
	case *ast.IfExpression:
		return e.Token.Line
	}
	return 0
}
