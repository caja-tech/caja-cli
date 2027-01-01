package il

import (
	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
)

// variable is what the whole source file says about one variable, which the
// generator has to know as soon as it declares it.
type variable struct {
	// owner is the function that declares it, nil for a top-level statement.
	owner *functionScope
	// global is set for the variables of the module itself. Functions read
	// them from a global, so they are never captured.
	global bool
	// written is set if something changes it after its declaration.
	written bool
	// captured is set if a function other than its owner uses it.
	captured bool
	// literal is the function it is declared with, if any.
	literal *functionScope
}

// isFunction tells whether the variable always stands for the same function
// of the source, so that a call to it doesn't have to read it.
func (v *variable) isFunction() bool { return v.literal != nil && !v.written }

// needsCell tells whether a closure has to see later changes.
func (v *variable) needsCell() bool { return v.captured && v.written && !v.global }

// functionScope is a function literal, or a reactive call: the runtime
// repeats that call, which makes it the body of a function.
type functionScope struct {
	outer *functionScope
	// uses holds every variable the function doesn't declare itself.
	uses map[*variable]bool
}

// hasCaptures tells whether creating the function takes any values.
func (f *functionScope) hasCaptures() bool {
	return f.capturesWithout(map[*functionScope]bool{})
}

func (f *functionScope) capturesWithout(seen map[*functionScope]bool) bool {
	if seen[f] {
		return false
	}
	seen[f] = true
	for v := range f.uses {
		if v.global {
			continue
		}
		if !v.isFunction() || v.literal.capturesWithout(seen) {
			return true
		}
	}
	return false
}

// variables holds what findVariables learned about a source file.
type variables struct {
	// declared is by the node that declares it: a name or a parameter.
	declared map[ast.Node]*variable
	// functions is by function literal or reactive call.
	functions map[ast.Expression]*functionScope
	// reads holds the names of variables in the expressions that run in a
	// task of their own, by async expression, stream stage or join branch.
	// It leaves out the ones in functions inside of them.
	reads map[ast.Expression][]*ast.Identifier
}

type variableFinder struct {
	variables
	analyzer *analyzer.Analyzer
	scopes   []map[string]*variable
	current  *functionScope
	// apart holds the expressions around this one that run in a task.
	apart []apart
	// visited holds the inputs of the stream stages, which the parser puts
	// in the calls of the stage as well.
	visited map[ast.Expression]bool
}

type apart struct {
	expression ast.Expression
	function   *functionScope
}

func findVariables(program *ast.Program, a *analyzer.Analyzer) variables {
	f := &variableFinder{
		variables: variables{
			declared:  map[ast.Node]*variable{},
			functions: map[ast.Expression]*functionScope{},
			reads:     map[ast.Expression][]*ast.Identifier{},
		},
		visited:  map[ast.Expression]bool{},
		analyzer: a,
		scopes:   []map[string]*variable{{}},
	}
	for _, statement := range program.Statements {
		f.visit(statement)
	}
	return f.variables
}

func (f *variableFinder) declare(node ast.Node, name string) *variable {
	v := &variable{owner: f.current, global: f.current == nil && len(f.scopes) == 1}
	f.declared[node] = v
	f.scopes[len(f.scopes)-1][name] = v
	return v
}

// use records a use of a name and returns its variable, or nil if the name is
// none: imported names and built-ins aren't.
func (f *variableFinder) use(name string) *variable {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		v, ok := f.scopes[i][name]
		if !ok {
			continue
		}
		for function := f.current; function != v.owner; function = function.outer {
			function.uses[v] = true
			v.captured = true
		}
		return v
	}
	return nil
}

// read is use for a name in an expression.
func (f *variableFinder) read(name *ast.Identifier) {
	if f.use(name.Value) == nil {
		return
	}
	for _, a := range f.apart {
		if a.function == f.current {
			f.reads[a.expression] = append(f.reads[a.expression], name)
		}
	}
}

// inTask visits a part of an expression that runs in a task of its own.
func (f *variableFinder) inTask(expression ast.Expression, visit func()) {
	f.apart = append(f.apart, apart{expression, f.current})
	visit()
	f.apart = f.apart[:len(f.apart)-1]
}

func (f *variableFinder) write(name string) {
	if v := f.use(name); v != nil {
		v.written = true
	}
}

// inFunction visits the content of a function in a scope of its own.
func (f *variableFinder) inFunction(node ast.Expression, visit func()) {
	function := f.function(node)
	outer := f.current
	f.current = function
	f.scopes = append(f.scopes, map[string]*variable{})
	visit()
	f.scopes = f.scopes[:len(f.scopes)-1]
	f.current = outer
}

func (f *variableFinder) function(node ast.Expression) *functionScope {
	if f.functions[node] == nil {
		f.functions[node] = &functionScope{outer: f.current, uses: map[*variable]bool{}}
	}
	return f.functions[node]
}

func (f *variableFinder) binding(name *ast.Identifier, value ast.Expression, active bool) {
	for _, declaration := range ast.Defaults(value) {
		f.visit(declaration)
	}
	if literal, ok := value.(*ast.FunctionLiteral); ok && !active {
		// The function can call itself.
		f.declare(name, name.Value).literal = f.function(literal)
		f.visit(value)
		return
	}
	if call, sources := reactiveCall(value); active && call != nil {
		for _, source := range sources {
			f.visit(source.Right)
		}
		f.inFunction(call, func() { f.visit(call) })
	} else {
		f.visit(value)
	}
	f.declare(name, name.Value)
}

func (f *variableFinder) visit(node ast.Node) {
	if expression, ok := node.(ast.Expression); ok && f.visited[expression] {
		return
	}
	switch n := node.(type) {
	case *ast.LetStatement:
		f.binding(n.Name, n.Value, n.IsActive)
		return
	case *ast.ConstStatement:
		f.binding(n.Name, n.Value, false)
		return
	case *ast.FunctionLiteral:
		f.inFunction(n, func() {
			for _, parameter := range n.Parameters {
				f.declare(parameter, parameter.Name)
			}
			for _, statement := range n.Body.Statements {
				f.visit(statement)
			}
		})
		return
	case *ast.BlockStatement:
		f.scopes = append(f.scopes, map[string]*variable{})
		for _, statement := range n.Statements {
			f.visit(statement)
		}
		f.scopes = f.scopes[:len(f.scopes)-1]
		return
	case *ast.Identifier:
		f.read(n)
		return
	case *ast.AsyncExpression:
		f.inTask(n, func() { f.visit(n.Right) })
		return
	case *ast.StreamPipeExpression:
		f.visit(n.Left)
		f.visited[n.Left] = true
		f.inTask(n, func() {
			if n.Join != nil {
				for _, branch := range n.Join.Calls {
					f.inTask(branch, func() { f.visit(branch) })
				}
			}
			f.visit(n.Call)
		})
		return
	case *ast.AssignStatement:
		f.write(n.Name.Value)
		f.visit(n.Value)
		return
	case *ast.IndexAssignmentStatement:
		f.write(rootName(n.Left))
	case *ast.PropertyAssignmentStatement:
		f.write(rootName(n.Object))
		f.visit(n.Object)
		f.visit(n.Value)
		return
	case *ast.PropertyExpression:
		if path, ok := f.analyzer.GetUFCSModulePath(n); ok && path == "" {
			f.read(n.Property)
		}
		f.visit(n.Object)
		return
	case *ast.CallExpression:
		arguments, _ := f.analyzer.GetResolvedCallArguments(n)
		for _, argument := range arguments {
			if missing, ok := argument.(*ast.DefaultArgument); ok {
				if name, _, ok := defaultOf(missing, f.analyzer); ok {
					f.read(&ast.Identifier{Value: name})
				}
			}
		}
	case *ast.ShapeExpression:
		// The shape of a function can call it, also with its default values.
		if shaped, ok := f.analyzer.ShapedBy(n); ok && shaped.Function != nil && n.Module == nil {
			f.read(n.Name)
			for i, parameter := range shaped.Function.Parameters {
				if shaped.Function.HasDefault(i) {
					f.read(&ast.Identifier{Value: ast.DefaultName(n.Name.Value, parameter.Name)})
				}
			}
		}
		return
	case *ast.NamedArgument:
		f.visit(n.Value)
		return
	case *ast.StructLiteral:
		for _, value := range n.Fields {
			f.visit(value)
		}
		return
	case *ast.IsExpression:
		f.visit(n.Left)
		return
	case *ast.TypeConstraintStatement:
		f.visit(n.Predicate)
		return
	case *ast.ImportStatement, *ast.TypeAliasStatement, *ast.UnionStatement, *ast.EnumStatement:
		// Their names aren't variables.
		return
	}
	for _, child := range ast.Children(node) {
		f.visit(child)
	}
}

// defaultOf returns the name of the function that computes a missing argument,
// and the module that has it. The name isn't local for a module.
func defaultOf(missing *ast.DefaultArgument, a *analyzer.Analyzer) (name, module string, isLocal bool) {
	switch callee := missing.Function.(type) {
	case *ast.Identifier:
		return ast.DefaultName(callee.Value, missing.Parameter), "", true
	case *ast.PropertyExpression:
		name := ast.DefaultName(callee.Property.Value, missing.Parameter)
		if path, ok := a.GetUFCSModulePath(callee); ok {
			return name, path, path == ""
		}
		object, _ := a.GetSymbol(callee.Object)
		if module, ok := object.(*symbol.ModuleSymbol); ok {
			return name, module.FilePath, false
		}
	}
	return "", "", false
}

// rootName returns the variable that a.b[c] is a part of.
func rootName(n ast.Expression) string {
	switch n := n.(type) {
	case *ast.Identifier:
		return n.Value
	case *ast.PropertyExpression:
		return rootName(n.Object)
	case *ast.IndexExpression:
		return rootName(n.Left)
	}
	return ""
}

// reactiveCall returns a call that has react arguments, and those arguments.
// Otherwise it returns nil.
func reactiveCall(n ast.Expression) (*ast.CallExpression, []*ast.PrefixExpression) {
	call, ok := n.(*ast.CallExpression)
	if !ok {
		return nil, nil
	}
	var sources []*ast.PrefixExpression
	arguments := call.Arguments
	for _, named := range call.NamedArguments {
		arguments = append(arguments[:len(arguments):len(arguments)], named.Value)
	}
	for _, argument := range arguments {
		if prefix, ok := argument.(*ast.PrefixExpression); ok && prefix.Operator == "react" {
			sources = append(sources, prefix)
		}
	}
	if len(sources) == 0 {
		return nil, nil
	}
	return call, sources
}
