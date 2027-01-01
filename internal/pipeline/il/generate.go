package il

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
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

// UnsupportedError reports a language feature that has no IL yet.
type UnsupportedError struct {
	Feature string
	File    string
	Line    int
}

func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("not supported yet: %s (%s:%d)", e.Feature, e.File, e.Line)
}

// SourceError reports a problem in the program that only the generator checks.
type SourceError struct {
	Message string
	File    string
	Line    int
}

func (e *SourceError) Error() string {
	return fmt.Sprintf("%s (%s:%d)", e.Message, e.File, e.Line)
}

// Generate compiles an analyzed program.
func Generate(program *ast.Program, a *analyzer.Analyzer) (*Module, error) {
	return generate(program, a, "nil")
}

// GenerateRelease is Generate for a program that knows how many files with
// tests have passed, by program.testFiles.
func GenerateRelease(program *ast.Program, a *analyzer.Analyzer, testFiles int) (*Module, error) {
	return generate(program, a, Operand(strconv.Itoa(testFiles)))
}

func generate(program *ast.Program, a *analyzer.Analyzer, testFiles Operand) (module *Module, err error) {
	g := &generator{
		testFiles: testFiles,
		module:    &Module{Entry: entryName},
		units:     map[string]*unit{},
		// The runtime knows the structs of this module by their names.
		moduleNames:    map[string]int{"http": 1, symbol.ReflectionModule: 1, symbol.MCPModule: 1},
		needs:          map[string]bool{},
		names:          map[string]int{},
		globals:        map[string]*global{},
		structs:        map[Named]map[string]Type{},
		unions:         map[Named][]Named{},
		predicates:     map[string]*Function{},
		replaced:       map[ast.Expression]string{},
		elements:       map[ast.Expression]symbol.Symbol{},
		wrappers:       map[string]*Function{},
		helpers:        map[string]*Function{},
		annotated:      map[*ast.Annotation]*itemAnnotations{},
		builtinStructs: map[Named]bool{},
		domainParts:    map[ast.Expression]bool{},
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
	g.program(program, a)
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
	// The source file being compiled.
	*unit
	module *Module
	// units holds every source file by the ID that the analyzer gives it.
	units map[string]*unit
	// files has them in the order in which they run.
	files []*unit
	// moduleNames counts the files that asked for each name.
	moduleNames map[string]int
	needs       map[string]bool
	// testFiles is the value of program.testFiles.
	testFiles Operand
	// names counts the functions that asked for each name.
	names map[string]int
	// globals holds the top-level variables by register name.
	globals map[string]*global
	// structs holds the type of every field, and unions the structs in each.
	structs map[Named]map[string]Type
	unions  map[Named][]Named
	// predicates holds the function that checks each constrained type.
	predicates map[string]*Function
	// replaced holds expressions whose value is already in a register.
	replaced map[ast.Expression]string
	// elements holds the type of the replaced expressions that stand for one
	// element of a stream, while the analyzer only knows the whole.
	elements map[ast.Expression]symbol.Symbol
	// joined stands for the results of a join, in the call that takes them.
	joined []*ast.Identifier
	// wrappers holds the functions that call a built-in, for its use as a
	// value.
	wrappers map[string]*Function
	// builtinStructs holds the structs of built-in modules that the program
	// uses.
	builtinStructs map[Named]bool
	// helpers are the functions that httpHelper has made, by name.
	helpers map[string]*Function
	// annotated holds the function for the annotations of each item, by the
	// first of them.
	annotated map[*ast.Annotation]*itemAnnotations
	// unwritten writes the functions that read JSON or have annotations, which
	// come last.
	unwritten []func()
	// effects holds the functions that tell the effects of others.
	effects []effectsOf
	// domainParts holds the shapes that a domain is made of, and answering the
	// functions behind them.
	domainParts map[ast.Expression]bool
	answering   []answering
	// options are the names that the source gives to options.file.
	options []option
	// updates holds the functions given to shared.update.
	updates []update
	current *body
}

// global is a top-level variable. It lives in a register of the entry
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
	// captures is set for a function with captures, inside of itself. There
	// it can be called by name; as a value, it is in register once needed.
	captures bool
	// global is set if the register belongs to the entry function and the
	// name was looked up from another one.
	global *global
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
	// captured is what fills the function's captures, in terms of outer.
	captured []Operand
	// registerNames counts the registers that asked for each name.
	registerNames map[string]int
	temporaries   int
	labels        int
	// line is the source line being compiled, and written the last Location.
	line    int
	written Location
	// hidden is set for a function that isn't in the source.
	hidden bool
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

func (g *generator) program(program *ast.Program, a *analyzer.Analyzer) {
	entry := &Function{Name: entryName, Result: Nothing}
	g.module.Functions = append(g.module.Functions, entry)
	g.enter(entry, nil)
	files := g.load(program, a)
	g.files = files
	g.declareTypes(files)
	g.unit = files[len(files)-1]
	g.current.scopes[0] = g.scope
	g.importAll(program)

	g.statements(program.Statements)
	annotations := g.annotationsOf(files)
	g.oracle()
	g.writeUnwritten()
	g.leave()

	g.dropUnusedGlobals(entry)
	g.checkAnnotations(annotations)
	g.checkDomains()
	g.checkUpdates()
	g.fillEffects()
	g.findRefusals()
	g.findOptions()
	for need := range g.needs {
		g.module.Needs = append(g.module.Needs, need)
	}
	sort.Strings(g.module.Needs)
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
		if g.current.function.Result == Nothing {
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
	if location := (Location{File: g.index, Line: b.line}); location != b.written && !b.hidden {
		b.function.Body = append(b.function.Body, location)
		b.written = location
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
		name = uniqueRegister(b.registerNames, name)
	}
	b.function.Registers = append(b.function.Registers, Variable{Name: name, Type: typ})
	b.types[name] = typ
	return name
}

// uniqueRegister is unique for a register, where only the number has a dot. The
// functions for default values have one in their names.
func uniqueRegister(taken map[string]int, name string) string {
	return unique(taken, strings.ReplaceAll(name, ".", "_"))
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
	found, ok := g.findFrom(g.current, name)
	if !ok {
		g.unsupported(fmt.Sprintf("the name '%s'", name))
	}
	return g.local(found)
}

// local gives a binding that this function can use.
func (g *generator) local(found binding) binding {
	if found.global == nil {
		return found
	}
	found.global.used = true
	register := g.newRegister("", found.global.Type)
	g.emit("gload", Register(register), Global(found.global.Name))
	return binding{register: register, symbol: found.symbol}
}

// findFrom resolves a name as seen from a function. If that is a variable of
// another function, every function on the way captures it.
func (g *generator) findFrom(b *body, name string) (binding, bool) {
	if found, ok := b.find(name); ok {
		return found, true
	}
	if b.outer == nil {
		return binding{}, false
	}
	found, ok := g.findFrom(b.outer, name)
	if !ok || found.global != nil || found.function != nil && !found.captures {
		return found, ok
	}
	if b.outer.outer == nil {
		if found.global = g.globals[found.register]; found.global != nil {
			return found, true
		}
	}
	if found.captures {
		found = b.outer.itself(name, found)
	}
	register := b.capture(name, b.outer.types[found.register], Register(found.register))
	found = binding{register: register, symbol: found.symbol}
	b.scopes[0][name] = found
	return found, true
}

// capture adds a capture to the function and returns its register.
func (b *body) capture(name string, typ Type, value Operand) string {
	register := uniqueRegister(b.registerNames, name)
	b.function.Captures = append(b.function.Captures, Variable{Name: register, Type: typ})
	b.types[register] = typ
	b.captured = append(b.captured, value)
	return register
}

// itself makes sure that a function with captures has its own value in a
// register.
func (b *body) itself(name string, found binding) binding {
	if found.register == "" {
		found.register = b.capture(name, found.function.Type(), "self")
		b.scopes[0][name] = found
	}
	return found
}

// direct returns the function a name stands for, if a call can name it.
func (g *generator) direct(name string) *Function {
	for b := g.current; b != nil; b = b.outer {
		if found, ok := b.find(name); ok {
			if found.captures && b != g.current {
				return nil
			}
			return found.function
		}
	}
	return nil
}

// variable reads what a name stands for.
func (g *generator) variable(name string, target func(Type) string) string {
	found := g.lookup(name)
	if found.captures {
		return g.current.itself(name, found).register
	}
	return g.contents(found, target)
}

// contents reads a binding that isn't a function with captures.
func (g *generator) contents(found binding, target func(Type) string) string {
	if found.function != nil {
		return g.closure(found.function, nil, target)
	}
	switch typ := g.typeIn(found.register).(type) {
	case Cell:
		register := target(typ.Value)
		g.emit("cellget", Register(register), Register(found.register))
		return register
	case Active:
		register := target(typ.Value)
		g.emit("aget", Register(register), Register(found.register))
		return register
	}
	return found.register
}

// closure creates a function value.
func (g *generator) closure(function *Function, captured []Operand, target func(Type) string) string {
	register := target(function.Type())
	g.emit("closure", Register(register), Capturing(Global(function.Name), captured))
	return register
}

// temporary is a target that is always a new register.
func (g *generator) temporary(typ Type) string { return g.newRegister("", typ) }

// --- types ---

// symbolOf returns what the analyzer says about a node. A reactive variable
// counts as its value.
func (g *generator) symbolOf(node ast.Node) (symbol.Symbol, bool) {
	if expression, ok := node.(ast.Expression); ok && g.elements[expression] != nil {
		return g.elements[expression], true
	}
	found, ok := g.analyzer.GetSymbol(node)
	if active, isActive := found.(*symbol.ActiveSymbol); isActive {
		return active.Underlying, ok
	}
	return found, ok
}

func (g *generator) typeOf(node ast.Node) Type {
	found, ok := g.symbolOf(node)
	if !ok {
		g.unsupported(fmt.Sprintf("the expression '%s'", node.String()))
	}
	return g.typeFor(found)
}

func (g *generator) typeFor(s symbol.Symbol) Type {
	switch s := s.(type) {
	case nil:
		return Nothing
	case *symbol.NullSymbol, *symbol.GenericSymbol:
		// Generic functions and structs work with values of any type. What
		// comes out of them is checked where its type is known.
		return Any
	case *symbol.ActiveSymbol:
		return g.typeFor(s.Underlying)
	case *symbol.NullableSymbol:
		return OrNil(g.typeFor(s.Underlying))
	case *symbol.ArraySymbol:
		item := g.typeFor(s.ElementSymbol())
		if item == Nothing {
			// A stream gives one nil for each call of such a function.
			item = Any
		}
		return Array{item}
	case *symbol.MapSymbol:
		key := g.typeFor(s.Key)
		if _, ok := key.(Named); ok {
			// The struct's key function gives the actual key.
			key = String
		}
		return Map{key, g.typeFor(s.Value)}
	case *symbol.EnumSymbol:
		return g.basicType(s.BackingType, s)
	case *symbol.ConstraintSymbol:
		return g.typeFor(s.BaseType)
	case *symbol.StructInstanceSymbol:
		return g.typeFor(s.Def)
	case *symbol.StructDefSymbol:
		if s.Name == "Nothing" {
			return Nothing
		}
		for s.Generic != nil {
			s = s.Generic
		}
		return g.named(s.Name, s.FilePath, s)
	case *symbol.UnionSymbol:
		return g.named(s.Name, s.FilePath, s)
	case *symbol.BasicSymbol:
		return g.basicType(s.Type(), s)
	case *symbol.FunctionSymbol:
		parameters := make([]Type, len(s.ParamTypes()))
		for i, parameter := range s.ParamTypes() {
			parameters[i] = g.typeFor(parameter)
		}
		return NewCallable(parameters, g.typeFor(s.ReturnType()))
	case *symbol.AsyncSymbol:
		return Task{g.typeFor(s.Underlying)}
	case *symbol.SharedSymbol:
		return Shared{g.typeFor(s.Value)}
	}
	// Other kinds of symbol can report the type they wrap, so what Type says
	// doesn't help.
	if builtin, ok := s.(*symbol.BuiltinSymbol); ok {
		name, _, _ := strings.Cut(builtin.Label, "(")
		g.unsupported(name + " as a value")
	}
	g.unsupported(fmt.Sprintf("values of type %s", s.String()))
	return nil
}

func (g *generator) basicType(typ environment.ObjectType, s symbol.Symbol) Type {
	switch typ {
	case environment.NUMBER_OBJ:
		return Number
	case environment.STRING_OBJ, environment.SCRIPT_OBJ:
		return String
	case environment.DATE_OBJ:
		return Date
	case environment.INSTANT_OBJ:
		return Instant
	case environment.DURATION_OBJ:
		return Duration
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

// named returns a struct or a union that this program declares.
func (g *generator) named(name, path string, s symbol.Symbol) Type {
	if u, ok := g.units[path]; ok {
		typ := Named(u.moduleName + "." + name)
		_, isStruct := g.structs[typ]
		_, isUnion := g.unions[typ]
		if isStruct || isUnion {
			return typ
		}
	}
	if symbol.HasOwnTypes(path) {
		return g.builtinStruct(Named(path + "." + name))
	}
	if path == "" {
		if typ := Named("http." + name); builtinFields[typ] != nil {
			return g.builtinStruct(typ)
		}
		if name == string(Router) || name == string(Client) {
			return Basic(name)
		}
	}
	g.unsupported(fmt.Sprintf("values of type %s", s.String()))
	return nil
}

// declareTypes declares every struct and union, before anything refers to one.
func (g *generator) declareTypes(files []*unit) {
	each := func(declare func(name Named, statement ast.Statement)) {
		for _, file := range files {
			g.unit = file
			for _, statement := range file.program.Statements {
				switch s := statement.(type) {
				case *ast.TypeAliasStatement:
					if s.StructDefinition != nil {
						g.at(s.Token.Line)
						declare(Named(g.moduleName+"."+s.Name.Value), s)
					}
				case *ast.UnionStatement:
					g.at(s.Token.Line)
					declare(Named(g.moduleName+"."+s.Name.Value), s)
				}
			}
		}
	}
	each(func(name Named, statement ast.Statement) {
		if _, ok := statement.(*ast.UnionStatement); ok {
			g.unions[name] = nil
		} else {
			g.structs[name] = map[string]Type{}
		}
	})
	each(func(name Named, statement ast.Statement) {
		union, ok := statement.(*ast.UnionStatement)
		if !ok {
			return
		}
		for _, variant := range union.Variants {
			g.at(variant.Token.Line)
			// An alias can name a struct too.
			structure, ok := g.typeOf(variant).(Named)
			if !ok {
				g.unsupported(fmt.Sprintf("the variant '%s'", variant.Value))
			}
			g.unions[name] = append(g.unions[name], structure)
		}
	})
	each(func(name Named, statement ast.Statement) {
		declaration := TypeDeclaration{Name: name, Variants: g.unions[name]}
		if s, ok := statement.(*ast.TypeAliasStatement); ok {
			for _, field := range s.StructDefinition.Fields {
				g.at(field.Name.Token.Line)
				typ := g.typeOf(field.Name)
				g.structs[name][field.Name.Value] = typ
				declaration.Fields = append(declaration.Fields, Variable{Name: field.Name.Value, Type: typ})
			}
		}
		g.module.Types = append(g.module.Types, declaration)
	})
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
	case Task:
		to, ok := wanted.(Task)
		return ok && (to.Result == Nothing || g.assignable(from.Result, to.Result))
	case Map:
		to, ok := wanted.(Map)
		return ok && g.assignable(from.Key, to.Key) && g.assignable(from.Value, to.Value)
	case Callable:
		to, ok := wanted.(Callable)
		if !ok {
			return false
		}
		accepted, given := from.Parameters(), to.Parameters()
		return slices.EqualFunc(given, accepted, g.assignable) &&
			(to.Result == Nothing || g.assignable(from.Result, to.Result))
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
	converted := g.newRegister("", wanted)
	g.store(converted, register)
	return converted
}

// store puts a register's value in another.
func (g *generator) store(destination, source string) {
	given, wanted := g.typeIn(source), g.typeIn(destination)
	if g.assignable(given, wanted) {
		g.emit("copy", Register(destination), Register(source))
		return
	}
	from, isFunction := NotNil(given).(Callable)
	if to, ok := NotNil(wanted).(Callable); ok && isFunction {
		// If they fit, only a nil has to be ruled out.
		if len(from.Parameters()) == len(to.Parameters()) && !g.assignable(from, to) {
			g.adapt(destination, source, from, to)
			return
		}
	} else if g.holdsOtherFunctions(given, wanted) {
		g.unsupported(fmt.Sprintf("using a %s as a %s", given, wanted))
	}
	g.emit("check", Register(destination), Register(source), Operand(wanted.String()))
}

// holdsOtherFunctions tells whether the values inside of one type are
// functions that would have to be adapted to be inside of the other.
func (g *generator) holdsOtherFunctions(given, wanted Type) bool {
	switch from := NotNil(given).(type) {
	case Array:
		to, ok := NotNil(wanted).(Array)
		return ok && g.holdsOtherFunctions(from.Item, to.Item)
	case Task:
		to, ok := NotNil(wanted).(Task)
		return ok && g.holdsOtherFunctions(from.Result, to.Result)
	case Map:
		to, ok := NotNil(wanted).(Map)
		return ok && g.holdsOtherFunctions(from.Value, to.Value)
	case Callable:
		to, ok := NotNil(wanted).(Callable)
		return ok && !g.assignable(from, to)
	}
	return false
}

// adapt wraps a function whose type mentions Any where the wanted one has the
// actual type, or the other way around. That happens when it goes into a
// generic function or struct, or comes out of one.
func (g *generator) adapt(destination, source string, from, to Callable) {
	ifNil, end := g.newLabel("nil"), g.newLabel("end")
	if g.typeIn(source) != from {
		if g.typeIn(destination) != to {
			g.emit("brnil", Register(source), Target(string(ifNil)))
		}
		source = g.ensure(source, from)
	}
	function := &Function{Name: g.functionName("adapted"), Result: to.Result}
	g.module.Functions = append(g.module.Functions, function)
	g.enter(function, nil)
	g.current.hidden = true
	callee := g.current.capture("f", from, Register(source))
	arguments := make([]string, len(from.Parameters()))
	for i, typ := range to.Parameters() {
		parameter := g.parameter(fmt.Sprintf("a%d", i+1), typ)
		arguments[i] = g.ensure(parameter, from.Parameters()[i])
	}
	operand := Call("%"+callee, arguments)
	if to.Result == Nothing {
		result := Discard
		if from.Result != Nothing {
			result = Register(g.newRegister("", from.Result))
		}
		g.emit("callv", result, operand)
	} else {
		result := g.newRegister("", from.Result)
		g.emit("callv", Register(result), operand)
		g.emit("ret", Register(g.ensure(result, to.Result)))
	}
	captured := g.current.captured
	g.leave()
	g.emit("closure", Register(destination), Capturing(Global(function.Name), captured))
	g.orNil(destination, ifNil, end)
}

// concrete gives the result of an expression the type the analyzer knows it
// has, after it came out of something generic.
func (g *generator) concrete(n ast.Expression, register string) string {
	if register == "" || !mentionsAny(g.typeIn(register)) {
		return register
	}
	found, ok := g.symbolOf(n)
	if !ok {
		return register
	}
	typ := g.typeFor(found)
	if typ == Nothing {
		return register
	}
	return g.ensure(register, typ)
}

func mentionsAny(typ Type) bool {
	switch t := typ.(type) {
	case Basic:
		return t == Any
	case Nullable:
		return mentionsAny(t.Value)
	case Array:
		return mentionsAny(t.Item)
	case Task:
		return mentionsAny(t.Result)
	case Map:
		return mentionsAny(t.Key) || mentionsAny(t.Value)
	case Callable:
		return mentionsAny(t.Result) || slices.ContainsFunc(t.Parameters(), mentionsAny)
	}
	return false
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
	case *ast.LetStatement:
		g.at(s.Token.Line)
		if s.IsActive {
			g.declareActive(s.Name, s.Value)
			return
		}
		g.declareDefaults(s.Value)
		g.declare(s.Name, s.Value)
	case *ast.ConstStatement:
		g.at(s.Token.Line)
		g.declareDefaults(s.Value)
		g.declare(s.Name, s.Value)
	case *ast.AssignStatement:
		g.at(s.Token.Line)
		g.assign(g.lookup(s.Name.Value), s.Value)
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
	case *ast.TypeAliasStatement, *ast.UnionStatement, *ast.EnumStatement, *ast.ImportStatement:
		// declareTypes and importAll have done their part, and enums disappear.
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
		g.await(s)
	default:
		g.unsupported(fmt.Sprintf("the statement '%s'", statement.TokenLiteral()))
	}
}

// declareDefaults declares the functions that compute the default values of
// another one.
func (g *generator) declareDefaults(value ast.Expression) {
	for _, declaration := range ast.Defaults(value) {
		g.declare(declaration.Name, declaration.Value)
	}
}

func (g *generator) declare(identifier *ast.Identifier, value ast.Expression) {
	name, variable := identifier.Value, g.declared[identifier]
	literal, isLiteral := value.(*ast.FunctionLiteral)
	if isLiteral && variable.isFunction() {
		if !variable.literal.hasCaptures() {
			g.function(name, literal, true)
			return
		}
		function, captured := g.function(name, literal, true)
		register := g.closure(function, captured, func(typ Type) string { return g.newRegister(name, typ) })
		g.bind(name, binding{register: register, symbol: function.source})
		return
	}
	declared, ok := g.symbolOf(identifier)
	if !ok {
		g.unsupported(fmt.Sprintf("the variable '%s'", name))
	}
	typ := g.typeFor(declared)
	if typ == Nothing {
		g.unsupported("a variable without a value")
	}
	if variable.needsCell() {
		if !isLiteral {
			initial := g.evaluateAs(value, declared, "")
			register := g.newRegister(name, Cell{typ})
			g.emit("cell", Register(register), Register(initial))
			g.bind(name, binding{register: register, symbol: declared})
			return
		}
		// The function may use the variable, so that comes first.
		register := g.newRegister(name, Cell{typ})
		g.emit("cell", Register(register))
		g.bind(name, binding{register: register, symbol: declared})
		g.emit("cellset", Register(register), Register(g.evaluateAs(value, declared, "")))
		return
	}
	register := g.newRegister(name, typ)
	if isLiteral {
		g.bindGlobal(name, register, declared)
	}
	g.evaluateAs(value, declared, register)
	g.bindGlobal(name, register, declared)
	g.sync(register)
}

// bindGlobal binds a variable. At the top level, functions can read it too.
func (g *generator) bindGlobal(name, register string, declared symbol.Symbol) {
	g.bind(name, binding{register: register, symbol: declared})
	if g.current.outer == nil && len(g.current.scopes) == 1 && g.globals[register] == nil {
		g.globals[register] = &global{Variable: Variable{
			Name: unique(g.names, g.moduleName+"."+name), Type: g.typeIn(register),
		}}
	}
}

// sync stores a top-level variable for the functions that read it, after
// something changed it.
func (g *generator) sync(register string) {
	if g.current.outer != nil {
		return
	}
	if global, ok := g.globals[register]; ok {
		g.emit("gstore", Global(global.Name), Register(register))
	}
}

func (g *generator) declareActive(identifier *ast.Identifier, value ast.Expression) {
	declared, _ := g.symbolOf(identifier)
	typ := g.typeFor(declared)
	call, sources := reactiveCall(value)
	var register string
	if call == nil {
		initial := g.evaluateAs(value, declared, "")
		register = g.newRegister(identifier.Value, Active{typ})
		g.emit("active", Register(register), Register(initial))
	} else {
		variables := make([]string, len(sources))
		operands := make([]Operand, len(sources))
		for i, source := range sources {
			variables[i] = g.lookup(source.Right.(*ast.Identifier).Value).register
			operands[i] = Register(variables[i])
		}
		function := g.reaction(identifier.Value, call, sources, variables, declared)
		register = g.newRegister(identifier.Value, Active{typ})
		g.emit("react", Register(register), Capturing(Register(function), operands))
	}
	g.bindGlobal(identifier.Value, register, declared)
	g.sync(register)
}

// reaction returns a register with the function that computes a derived
// variable from its sources.
func (g *generator) reaction(name string, call *ast.CallExpression, sources []*ast.PrefixExpression, variables []string, declared symbol.Symbol) string {
	callee, arguments := g.resolve(call)
	if callee != nil && len(callee.Captures) == 0 && g.isPlainReaction(callee, arguments, call, declared) {
		return g.closure(callee, nil, g.temporary)
	}
	// Some arguments are computed again each time, or need a conversion.
	function := &Function{Name: g.functionName(name), Result: g.typeFor(declared)}
	g.module.Functions = append(g.module.Functions, function)
	types := make([]Type, len(sources))
	for i, variable := range variables {
		types[i] = g.typeIn(variable).(Active).Value
	}
	g.enter(function, declared)
	for i, source := range sources {
		g.replaced[source] = g.parameter(source.Right.(*ast.Identifier).Value, types[i])
	}
	g.returnValue(call)
	for _, source := range sources {
		delete(g.replaced, source)
	}
	captured := g.current.captured
	g.leave()
	return g.closure(function, captured, g.temporary)
}

// isPlainReaction tells whether the callee can compute the variable on its
// own: it gets all of its arguments from other variables, as they are.
func (g *generator) isPlainReaction(callee *Function, arguments []ast.Expression, call *ast.CallExpression, declared symbol.Symbol) bool {
	for i, argument := range arguments {
		prefix, ok := argument.(*ast.PrefixExpression)
		if !ok || prefix.Operator != "react" {
			return false
		}
		given, _ := g.symbolOf(prefix)
		wanted := callee.source.ParamTypes()[i]
		if !g.assignable(g.typeFor(given), callee.Parameters[i].Type) || g.unchecked(given, wanted) != nil {
			return false
		}
	}
	result, _ := g.symbolOf(call)
	return g.assignable(callee.Result, g.typeFor(declared)) && g.unchecked(result, declared) == nil
}

// functionName returns a new name for a function made here. Without a name of
// its own, it gets a number.
func (g *generator) functionName(name string) string {
	prefix := g.moduleName
	if g.current.outer != nil {
		prefix = g.current.function.Name
	}
	if name != "" {
		return unique(g.names, prefix+"."+name)
	}
	for {
		g.names[prefix+".fn"]++
		name := fmt.Sprintf("%s.fn%d", prefix, g.names[prefix+".fn"])
		if g.names[name] == 0 {
			return unique(g.names, name)
		}
	}
}

// parameter adds a parameter to the current function.
func (g *generator) parameter(name string, typ Type) string {
	register := uniqueRegister(g.current.registerNames, name)
	g.current.function.Parameters = append(g.current.function.Parameters, Variable{Name: register, Type: typ})
	g.current.types[register] = typ
	return register
}

// function generates a function, and returns what its captures are filled
// with. With bound, its body can call it by name.
func (g *generator) function(name string, literal *ast.FunctionLiteral, bound bool) (*Function, []Operand) {
	found, _ := g.symbolOf(literal)
	signature, ok := found.(*symbol.FunctionSymbol)
	if !ok {
		g.unsupported(fmt.Sprintf("the function '%s'", name))
	}
	function := &Function{
		Name:   g.functionName(name),
		IsMemo: literal.IsMemo,
		Result: g.typeFor(signature.ReturnType()),
		source: signature,
	}
	g.module.Functions = append(g.module.Functions, function)
	hasCaptures := g.functions[literal].hasCaptures()
	if bound && !hasCaptures {
		g.bind(name, binding{function: function})
	}
	g.enter(function, signature.ReturnType())
	parameters := map[string]binding{}
	for i, parameter := range literal.Parameters {
		wanted := signature.ParamTypes()[i]
		register := g.parameter(parameter.Name, g.typeFor(wanted))
		parameters[parameter.Name] = binding{register: register, symbol: wanted}
	}
	if bound && hasCaptures {
		// The parameters are complete, so its type is known.
		g.bind(name, binding{function: function, captures: true})
	}
	for name, parameter := range parameters {
		g.bind(name, parameter)
	}
	g.statements(literal.Body.Statements)
	captured := g.current.captured
	g.leave()
	return function, captured
}

// constraintKey identifies a constrained type by where its predicate is.
func (g *generator) constraintKey(file *unit, predicate ast.Expression) string {
	token := ast.StartToken(predicate)
	return fmt.Sprintf("%s:%d:%d", file.moduleName, token.Line, token.Column)
}

// constraint finds or generates the function that checks a constrained type.
func (g *generator) constraint(s *ast.TypeConstraintStatement) {
	key := g.constraintKey(g.unit, s.Predicate)
	switch predicate := s.Predicate.(type) {
	case *ast.FunctionLiteral:
		g.predicates[key], _ = g.function(s.Name.Value, predicate, false)
		return
	case *ast.Identifier:
		if function := g.direct(predicate.Value); function != nil {
			g.predicates[key] = function
			return
		}
	}
	// The predicate is a value, so a function of its own calls that.
	name := s.Name.Value
	register := g.newRegister(name, NewCallable([]Type{g.typeOf(s.BaseType)}, Boolean))
	g.store(register, g.value(s.Predicate))
	g.bindGlobal(name, register, nil)
	g.sync(register)
	function := &Function{Name: g.functionName(name), Result: Boolean}
	g.module.Functions = append(g.module.Functions, function)
	g.enter(function, nil)
	value := g.parameter("value", g.typeOf(s.BaseType))
	accepted := g.newRegister("", Boolean)
	g.emit("callv", Register(accepted), Call("%"+g.lookup(name).register, []string{value}))
	g.emit("ret", Register(accepted))
	g.leave()
	g.predicates[key] = function
}

func (g *generator) assign(variable binding, value ast.Expression) {
	switch g.typeIn(variable.register).(type) {
	case Cell:
		g.emit("cellset", Register(variable.register), Register(g.evaluateAs(value, variable.symbol, "")))
		return
	case Active:
		g.emit("aset", Register(variable.register), Register(g.evaluateAs(value, variable.symbol, "")))
		return
	}
	// and/or set their destination before they are done reading, and the
	// value may read the variable.
	if infix, ok := value.(*ast.InfixExpression); ok && isShortCircuit(infix.Operator) {
		g.store(variable.register, g.evaluateAs(value, variable.symbol, ""))
	} else {
		g.evaluateAs(value, variable.symbol, variable.register)
	}
	g.sync(variable.register)
}

// place is a part of a value: a register, and the steps from there to it.
type place struct {
	root  string
	steps []string
	typ   Type
	// after is what a write still has to do, last first.
	after []func()
}

// write compiles an assignment to a field or an element. The target is the
// whole left side, and container what it is a part of.
func (g *generator) write(target, container ast.Expression, value ast.Expression) {
	end := g.newLabel("end")
	p := g.path(target, end, writing)
	wanted, ok := g.symbolOf(container)
	if !ok {
		g.unsupported(fmt.Sprintf("writing to '%s'", target.String()))
	}
	register := g.ensure(g.evaluateAs(value, partOf(wanted, target), ""), p.typ)
	g.emit("set", Path(p.root, p.steps), Register(register))
	for i := len(p.after) - 1; i >= 0; i-- {
		p.after[i]()
	}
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

// access is what a path is for.
type access int

const (
	reading access = iota
	// tolerant is a read that takes a missing key for nil.
	tolerant
	writing
)

// path compiles everything a read or a write goes through. A nil before a ?.
// jumps to the label, and so does a missing key if the access is tolerant.
func (g *generator) path(target ast.Expression, ifNil Label, purpose access) place {
	var container ast.Expression
	switch n := target.(type) {
	case *ast.IndexExpression:
		container = n.Left
	case *ast.PropertyExpression:
		container = n.Object
	}
	var p place
	if _, done := g.replaced[container]; !done && g.isPath(container) {
		p = g.path(container, ifNil, purpose)
	} else {
		p = g.root(container, purpose == writing)
	}
	if NotNil(p.typ) == Any {
		p = g.inside(p, g.typeOf(container), purpose == writing)
	}
	if n, ok := target.(*ast.PropertyExpression); ok {
		if _, nullable := p.typ.(Nullable); n.Safe && nullable {
			g.emit("brnil", Register(g.get(p)), Target(string(ifNil)))
		}
		owner, _ := NotNil(p.typ).(Named)
		field, ok := g.structs[owner][n.Property.Value]
		if !ok {
			g.unsupported(fmt.Sprintf("'%s'", target.String()))
		}
		p.steps, p.typ = append(p.steps, "."+n.Property.Value), field
		return p
	}
	index := g.value(target.(*ast.IndexExpression).Index)
	if NotNil(p.typ) == Any {
		// The kind of index tells what the program expects to find.
		switch g.typeIn(index) {
		case String:
			p = g.inside(p, Map{String, Any}, purpose == writing)
		case Number:
			p = g.inside(p, Array{Any}, purpose == writing)
		}
	}
	switch container := NotNil(p.typ).(type) {
	case Array:
		index, p.typ = g.ensure(index, Number), container.Item
	case Map:
		index = g.key(index, container.Key)
		if purpose == tolerant {
			contains := signatures()["map.containsKey"][0]
			found := g.callBuiltin("map.containsKey", contains, []string{g.get(p), index}, g.temporary)
			g.emit("brfalse", Register(found), Target(string(ifNil)))
		}
		p.typ = container.Value
	default:
		g.unsupported(fmt.Sprintf("an element of a value of type %s", p.typ))
	}
	p.steps = append(p.steps, "[%"+index+"]")
	return p
}

// root starts a path at a value that isn't a part of another.
func (g *generator) root(n ast.Expression, writing bool) place {
	name, ok := n.(*ast.Identifier)
	if _, done := g.replaced[n]; !done && !writing && g.analyzer.IsCheckedForNil(n) {
		// A path can start at a value whose type allows nil.
		register := g.variable(name.Value, g.temporary)
		return place{root: register, typ: g.typeIn(register)}
	}
	if _, done := g.replaced[n]; done || !ok || !writing {
		register := g.value(n)
		return place{root: register, typ: g.typeIn(register)}
	}
	variable := g.lookup(name.Value).register
	switch typ := g.typeIn(variable).(type) {
	case Cell:
		return place{root: variable, typ: typ.Value}
	case Active:
		register := g.newRegister("", typ.Value)
		g.emit("aget", Register(register), Register(variable))
		return place{root: register, typ: typ.Value, after: []func(){func() {
			g.emit("aset", Register(variable), Register(register))
		}}}
	}
	return place{root: variable, typ: g.typeIn(variable), after: []func(){func() { g.sync(variable) }}}
}

// inside continues a path in a value whose type a generic struct doesn't
// know. A write changes a copy, and then puts that back.
func (g *generator) inside(p place, typ Type, writing bool) place {
	register := g.ensure(g.get(p), typ)
	next := place{root: register, typ: typ}
	if writing && len(p.steps) > 0 {
		next.after = append(p.after, func() {
			g.emit("set", Path(p.root, p.steps), Register(register))
		})
	}
	return next
}

// get returns a register with the value of a place.
func (g *generator) get(p place) string {
	if len(p.steps) == 0 && g.typeIn(p.root) == p.typ {
		return p.root
	}
	register := g.newRegister("", p.typ)
	if len(p.steps) == 0 {
		g.emit("cellget", Register(register), Register(p.root))
	} else {
		g.emit("get", Register(register), Path(p.root, p.steps))
	}
	return register
}

// key turns a value into the key a map knows it by. For a struct, that is what
// its key function returns.
func (g *generator) key(register string, typ Type) string {
	structure, ok := g.typeIn(register).(Named)
	if !ok {
		return g.ensure(register, typ)
	}
	function, ok := g.structs[structure]["key"].(Callable)
	if !ok {
		g.unsupported(fmt.Sprintf("a map key of type %s", structure))
	}
	callee := g.newRegister("", function)
	g.emit("get", Register(callee), Path(register, []string{".key"}))
	key := g.newRegister("", function.Result)
	g.emit("callv", Register(key), Call("%"+callee, nil))
	return g.ensure(key, typ)
}

// isPath tells whether an expression reads a part of another value.
func (g *generator) isPath(n ast.Expression) bool {
	switch n := n.(type) {
	case *ast.IndexExpression:
		return true
	case *ast.PropertyExpression:
		found, _ := g.symbolOf(n.Object)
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
	// Only calls to itself: replacing the frame loses it from the calls an
	// error lists, which matters less between equal ones. The results of a
	// memo function have to be kept for each call.
	if call, ok := value.(*ast.CallExpression); ok && !g.current.function.IsMemo {
		if callee, arguments := g.resolve(call); callee == g.current.function {
			g.emit("tailcall", Call("@"+callee.Name, g.arguments(arguments, callee.source, callee.Type())))
			return
		}
	}
	if g.current.function.Result == Nothing {
		g.evaluate(value, "")
		g.returnNothing()
		return
	}
	register := g.evaluateAs(value, g.current.result, "")
	g.emit("ret", Register(g.ensure(register, g.current.function.Result)))
}

// returnNothing ends the function without a value. A script always ends like
// this: only log prints, so nothing would use the value it returns.
func (g *generator) returnNothing() { g.emit("ret") }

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

// choice compiles an if whose value something uses: that of the last
// expression in the branch that runs.
func (g *generator) choice(n *ast.IfExpression, target func(Type) string) string {
	result, _ := g.symbolOf(n)
	register := target(g.typeFor(result))
	condition := g.operand(n.Condition, Boolean)
	otherwise, end := g.newLabel("else"), g.newLabel("end")
	g.emit("brfalse", Register(condition), Target(string(otherwise)))
	g.branch(n.Consequence, result, register)
	g.emit("jmp", Target(string(end)))
	g.place(otherwise)
	g.branch(n.Alternative, result, register)
	g.place(end)
	return register
}

func (g *generator) branch(block *ast.BlockStatement, result symbol.Symbol, destination string) {
	if ast.GuaranteesReturn(block) {
		g.block(block)
		return
	}
	b := g.current
	b.scopes = append(b.scopes, map[string]binding{})
	last := len(block.Statements) - 1
	g.statements(block.Statements[:last])
	g.evaluateAs(block.Statements[last].(*ast.ExpressionStatement).Expression, result, destination)
	b.scopes = b.scopes[:len(b.scopes)-1]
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
		g.unsupported("using the result of a function that returns nothing")
	}
	literal := n
	if _, done := g.replaced[n]; done {
		literal = nil
	}
	if destination == "" {
		switch literal.(type) {
		case *ast.NilLiteral:
			destination = g.newRegister("", OrNil(typ))
		case *ast.ArrayLiteral, *ast.MapLiteral:
			destination = g.newRegister("", typ)
		}
	}
	switch n := literal.(type) {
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
	given, _ := g.symbolOf(n)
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
		if from, ok := withoutNil(given).(*symbol.ConstraintSymbol); ok && from.Name == constraint.Name && from.FilePath == constraint.FilePath {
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

// predicateOf returns the function that checks a constrained type.
func (g *generator) predicateOf(constraint *symbol.ConstraintSymbol) *Function {
	if file, ok := g.units[constraint.FilePath]; ok {
		if predicate, ok := g.predicates[g.constraintKey(file, constraint.Predicate)]; ok {
			return predicate
		}
	}
	g.unsupported(fmt.Sprintf("the constraint '%s'", constraint.Name))
	return nil
}

// constrained gives the value if it passes the constraint, otherwise nil.
func (g *generator) constrained(n ast.Expression, constraint *symbol.ConstraintSymbol, destination string) string {
	predicate := g.predicateOf(constraint)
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
		if module, name, ok := g.builtinName(n); ok {
			return g.builtinValue(module, name, target)
		}
		register := g.variable(n.Value, target)
		if g.analyzer.IsCheckedForNil(n) {
			return g.ensure(register, g.typeOf(n))
		}
		return register
	case *ast.GenericIdentifier:
		return g.variable(n.Identifier.Value, target)
	case *ast.PrefixExpression:
		return g.prefix(n, target)
	case *ast.InfixExpression:
		return g.infix(n, target)
	case *ast.CallExpression:
		return g.concrete(n, g.call(n, target))
	case *ast.NilLiteral:
		if destination != "" && OrNil(g.typeIn(destination)) == g.typeIn(destination) {
			return constant(g.typeIn(destination), "nil")
		}
		return constant(Any, "nil")
	case *ast.ArrayLiteral:
		item := symbol.Symbol(symbol.AnySymbol())
		if found, ok := g.symbolOf(n); ok && len(n.Elements) > 0 {
			item = found.(*symbol.ArraySymbol).ElementSymbol()
		}
		register := target(Array{g.typeFor(item)})
		g.array(n, item, register)
		return register
	case *ast.MapLiteral:
		found, _ := g.symbolOf(n)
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
		return g.concrete(n, g.read(n, target))
	case *ast.IsExpression:
		return g.is(n, target)
	case *ast.SafePipeExpression:
		return g.safePipe(n, target)
	case *ast.DateLiteral:
		return constant(Date, "date"+Text(n.Value))
	case *ast.ShapeExpression:
		return g.shape(n, target)
	case *ast.FunctionLiteral:
		function, captured := g.function("", n, false)
		return g.closure(function, captured, target)
	case *ast.IfExpression:
		return g.choice(n, target)
	case *ast.StreamPipeExpression:
		return g.stream(n, target)
	case *ast.AsyncExpression:
		return g.async(n, target)
	case *ast.UnwrapExpression:
		return g.unwrap(n, target)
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
	keyType := g.typeFor(symbol.NewMapSymbol(key, value)).(Map).Key
	var registers []string
	for _, k := range keys {
		register := g.key(g.evaluateAs(k, key, ""), keyType)
		registers = append(registers, "%"+register, g.evaluateAs(n.Pairs[k], value, ""))
	}
	g.emit("map", Register(destination), Pairs(registers))
}

func (g *generator) structure(n *ast.StructLiteral, target func(Type) string) string {
	if n.StructName == "Nothing" {
		return "" // like a call of a function without a result
	}
	found, _ := g.symbolOf(n)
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
		register := g.ensure(g.evaluateAs(n.Fields[field], wanted, ""), g.structs[typ][field])
		registers = append(registers, field, register)
	}
	registers = g.emptyHidden(typ, registers)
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
		found, _ := g.symbolOf(property.Object)
		if module, ok := found.(*symbol.ModuleSymbol); ok {
			if module, name, ok := g.builtinName(n); ok {
				return g.builtinValue(module, name, target)
			}
			return g.member(module.FilePath, property.Property.Value, target)
		}
		enum, ok := found.(*symbol.EnumSymbol)
		if !ok {
			g.unsupported(fmt.Sprintf("'%s'", n.String()))
		}
		name := property.Property.Value
		register := target(g.typeFor(enum))
		g.emitWith(enum.Name+"."+name, "const", Register(register), Text(enum.Members[name]))
		return register
	}
	if member, ok := g.httpMember(n); ok {
		return g.memberValue(member, target)
	}
	return g.readPath(n, reading, target)
}

func (g *generator) readPath(n ast.Expression, purpose access, target func(Type) string) string {
	ifNil, end := g.newLabel("nil"), g.newLabel("end")
	p := g.path(n, ifNil, purpose)
	if g.current.jumps[ifNil] {
		p.typ = OrNil(p.typ)
	}
	register := target(p.typ)
	g.emit("get", Register(register), Path(p.root, p.steps))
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
	case "react":
		// Only a declaration with active keeps the connection.
		return g.value(n.Right)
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
	if operator.result == Boolean && g.typeIn(left) == Date && g.typeIn(right) == Date && n.Operator != "==" && n.Operator != "!=" {
		// a < b is b - a > 0, and the days from b to a are a - b.
		days, zero := g.callBuiltin("date.diffDays", signatures()["date.diffDays"][0], []string{right, left}, g.temporary), g.newRegister("", Number)
		g.emit("const", Register(zero), "0")
		left, right = days, zero
	}
	operands := Type(Number)
	switch n.Operator {
	case "==", "!=":
		operands = Any
	case "xor":
		operands = Boolean
	case "<", "<=", ">", ">=":
		if NotNil(g.typeIn(left)) == String || NotNil(g.typeIn(right)) == String {
			operands = String
		}
	case "+":
		// The analyzer lets one side be of any type.
		if NotNil(g.typeIn(left)) == String || NotNil(g.typeIn(right)) == String {
			operands = String
			operator.instruction, operator.result = "concat", String
		} else if g.typeIn(left) == Any && g.typeIn(right) == Any {
			g.fail("can't add these values: whether they are numbers or text isn't known here")
		}
	}
	left, right = g.ensure(left, operands), g.ensure(right, operands)
	register := target(operator.result)
	g.emit(operator.instruction, Register(register), Register(left), Register(right))
	return register
}

// arguments evaluates a call's arguments for a function of the given type. The
// default values come last, because they can use the others.
func (g *generator) arguments(arguments []ast.Expression, signature *symbol.FunctionSymbol, typ Callable) []string {
	registers := make([]string, len(arguments))
	for i, argument := range arguments {
		if _, isMissing := argument.(*ast.DefaultArgument); !isMissing {
			registers[i] = g.ensure(g.evaluateAs(argument, signature.ParamTypes()[i], ""), typ.Parameters()[i])
		}
	}
	for i, argument := range arguments {
		if missing, ok := argument.(*ast.DefaultArgument); ok {
			registers[i] = g.ensure(g.defaultValue(missing, registers[:i]), typ.Parameters()[i])
		}
	}
	return registers
}

// defaultValue computes a missing argument from the ones before it.
func (g *generator) defaultValue(missing *ast.DefaultArgument, before []string) string {
	name, module, isLocal := defaultOf(missing, g.analyzer)
	var function *Function
	if isLocal {
		function = g.direct(name)
	} else {
		function = g.exported(module, name).function
	}
	if function != nil {
		return g.emitCall("call", Call("@"+function.Name, before), function.Result, g.temporary)
	}
	if !isLocal {
		g.unsupported("the default value of '" + missing.Parameter + "'")
	}
	// It uses variables around it, so it is a value.
	callee := g.variable(name, g.temporary)
	return g.emitCall("callv", Call("%"+callee, before), g.typeIn(callee).(Callable).Result, g.temporary)
}

// resolve returns a call's arguments in the order of the parameters, and the
// function it names, if that is known here.
func (g *generator) resolve(n *ast.CallExpression) (*Function, []ast.Expression) {
	arguments := n.Arguments
	if resolved, ok := g.analyzer.GetResolvedCallArguments(n); ok {
		arguments = resolved
	} else if len(n.NamedArguments) > 0 {
		g.unsupported("these named arguments")
	}
	if i := slices.Index(arguments, nil); i >= 0 {
		// This call takes the results of a join.
		arguments = slices.Clone(arguments)
		for _, result := range g.joined {
			arguments[i] = result
			i++
		}
	}
	switch callee := n.Function.(type) {
	case *ast.Identifier:
		return g.direct(callee.Value), arguments
	case *ast.GenericIdentifier:
		return g.direct(callee.Identifier.Value), arguments
	case *ast.PropertyExpression:
		if path, ok := g.analyzer.GetUFCSModulePath(callee); ok {
			arguments = append([]ast.Expression{callee.Object}, arguments...)
			if path == "" {
				return g.direct(callee.Property.Value), arguments
			}
			return g.exported(path, callee.Property.Value).function, arguments
		}
		found, _ := g.symbolOf(callee.Object)
		if module, ok := found.(*symbol.ModuleSymbol); ok {
			return g.exported(module.FilePath, callee.Property.Value).function, arguments
		}
	}
	return nil, arguments
}

// builtinName returns the module and the name of a built-in function.
func (g *generator) builtinName(callee ast.Expression) (module, name string, ok bool) {
	switch n := callee.(type) {
	case *ast.Identifier:
		module, name = g.analyzer.GetImportedModule(n), n.Value
	case *ast.PropertyExpression:
		name = n.Property.Value
		if path, isDot := g.analyzer.GetUFCSModulePath(n); isDot {
			module = path
		} else if found, isModule := g.symbolOf(n.Object); isModule {
			if found, isModule := found.(*symbol.ModuleSymbol); isModule {
				module = found.FilePath
			}
		}
	}
	_, _, ok = symbol.GetStandardModule(module)
	return module, name, ok
}

func (g *generator) call(n *ast.CallExpression, target func(Type) string) string {
	if member, ok := g.httpMember(n.Function); ok {
		_, arguments := g.resolve(n)
		return g.callMember(member, arguments, target)
	}
	if module, name, ok := g.builtinName(n.Function); ok {
		_, arguments := g.resolve(n)
		if module == symbol.ReflectionModule && name == "constants" {
			return g.findConstants(n, target)
		}
		if module == symbol.ReflectionModule {
			return g.findAnnotation(n, arguments[0], target)
		}
		if module == symbol.SharedModule {
			return g.shared(name, n, arguments, target)
		}
		return g.builtin(module, name, arguments, target)
	}
	function, arguments := g.resolve(n)
	if function != nil {
		g.noteDomainParts(function, arguments)
		registers := g.arguments(arguments, function.source, function.Type())
		return g.emitCall("call", Call("@"+function.Name, registers), function.Result, target)
	}
	callee := g.callee(n.Function)
	typ, ok := g.typeIn(callee).(Callable)
	found, _ := g.symbolOf(n.Function)
	signature, known := found.(*symbol.FunctionSymbol)
	if !ok || !known {
		g.fail("can't call '%s': its type doesn't say that it is a function", n.Function.String())
	}
	registers := g.arguments(arguments, signature, typ)
	return g.emitCall("callv", Call("%"+callee, registers), typ.Result, target)
}

func (g *generator) emitCall(instruction string, call Operand, result Type, target func(Type) string) string {
	if result == Nothing {
		g.emit(instruction, Discard, call)
		return ""
	}
	register := target(result)
	g.emit(instruction, Register(register), call)
	return register
}

// callee evaluates the function of a call.
func (g *generator) callee(n ast.Expression) string {
	if property, ok := n.(*ast.PropertyExpression); ok {
		if path, ok := g.analyzer.GetUFCSModulePath(property); ok {
			if path == "" {
				return g.evaluate(property.Property, "")
			}
			return g.member(path, property.Property.Value, g.temporary)
		}
	}
	return g.value(n)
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
