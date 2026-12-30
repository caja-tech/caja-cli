package il

import (
	"fmt"
	"slices"
	"strings"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
)

// apart generates a function for a part of this one that runs in a task of
// its own. It gets the values that the given expressions have here, so later
// changes of a variable make no difference to it.
func (g *generator) apart(name string, given []ast.Expression, result symbol.Symbol, typ Type, build func()) (*Function, []Operand) {
	function := &Function{Name: g.functionName(name), Result: typ}
	g.module.Functions = append(g.module.Functions, function)
	registers := map[string]string{}
	var kept []ast.Expression
	for _, expression := range given {
		name := g.givenName(expression)
		if _, done := g.replaced[expression]; !done && g.direct(name) != nil {
			continue
		}
		kept = append(kept, expression)
		if registers[name] == "" {
			registers[name] = g.value(expression)
		}
	}
	outer := g.current
	g.enter(function, result)
	before := map[ast.Expression]string{}
	captures := map[string]string{}
	for _, expression := range kept {
		name := g.givenName(expression)
		if captures[name] == "" {
			register := registers[name]
			captures[name] = g.current.capture(strings.TrimSpace(name), outer.types[register], Register(register))
		}
		before[expression] = g.replaced[expression]
		g.replaced[expression] = captures[name]
	}
	build()
	for expression, register := range before {
		if register == "" {
			delete(g.replaced, expression)
		} else {
			g.replaced[expression] = register
		}
	}
	captured := g.current.captured
	g.leave()
	return function, captured
}

// elementName can't be the name of a variable. Its register is called item.
const elementName = " item"

// givenName names the register of a given expression: a variable, or the
// element of a stream.
func (g *generator) givenName(expression ast.Expression) string {
	if name, ok := expression.(*ast.Identifier); ok && g.elements[expression] == nil {
		return name.Value
	}
	return elementName
}

// spawn starts a task that evaluates an expression.
func (g *generator) spawn(name string, expression ast.Expression, given []ast.Expression, result symbol.Symbol, target func(Type) string) string {
	typ := g.typeFor(result)
	function, captured := g.apart(name, given, result, typ, func() { g.returnValue(expression) })
	register := target(Task{typ})
	if slices.ContainsFunc(function.Captures, func(v Variable) bool { return !isValue(v.Type) }) {
		closure := g.closure(function, captured, g.temporary)
		g.emit("spawn", Register(register), Call("%"+closure, nil))
		return register
	}
	// Nothing else calls the function, so it can take them as arguments.
	function.Parameters, function.Captures = function.Captures, nil
	g.emit("spawn", Register(register), Global(function.Name)+"("+operandList(captured)+")")
	return register
}

// isValue tells whether a function can take something of this type.
func isValue(typ Type) bool {
	switch typ.(type) {
	case Cell, Active:
		return false
	}
	return true
}

func (g *generator) async(n *ast.AsyncExpression, target func(Type) string) string {
	result, _ := g.symbolOf(n.Right)
	return g.spawn("async", n.Right, g.readsOf(n), result, target)
}

func (g *generator) readsOf(n ast.Expression) []ast.Expression {
	var reads []ast.Expression
	for _, name := range g.reads[n] {
		reads = append(reads, name)
	}
	return reads
}

// task evaluates an expression that must be a task.
func (g *generator) task(n ast.Expression, result Type) string {
	register := g.value(n)
	if _, ok := g.typeIn(register).(Task); ok {
		return register
	}
	return g.ensure(register, Task{result})
}

func (g *generator) await(s *ast.AwaitStatement) {
	tasks := make([]string, len(s.Pipelines))
	for i, pipeline := range s.Pipelines {
		tasks[i] = g.task(pipeline, Nothing)
	}
	for _, task := range tasks {
		g.emit("wait", Register(task))
	}
}

func (g *generator) unwrap(n *ast.UnwrapExpression, target func(Type) string) string {
	task := g.task(n.Right, Any)
	result := g.typeIn(task).(Task).Result
	if result == Nothing {
		g.emit("wait", Register(task))
		return ""
	}
	register := target(result)
	g.emit("result", Register(register), Register(task))
	return g.concrete(n, register)
}

// stream compiles a chain of |>> and ?>>, which ends with n.
func (g *generator) stream(n *ast.StreamPipeExpression, target func(Type) string) string {
	var chain []*ast.StreamPipeExpression
	source := ast.Expression(n)
	for {
		pipe, ok := source.(*ast.StreamPipeExpression)
		if !ok {
			break
		}
		chain = append(chain, pipe)
		source = pipe.Left
	}
	items := g.value(source)
	if _, ok := g.typeIn(items).(Array); !ok {
		items = g.ensure(items, Array{Any})
	}
	item := symbol.Symbol(symbol.AnySymbol())
	if found, _ := g.symbolOf(source); found != nil {
		if array, ok := found.(*symbol.ArraySymbol); ok {
			item = array.ElementSymbol()
		}
	}
	typ := g.typeIn(items).(Array).Item
	stages := make([]stage, len(chain))
	for i := range chain {
		pipe := chain[len(chain)-1-i]
		if pipe.Safe {
			item, typ = withoutNil(item), NotNil(typ)
		}
		function := g.stage(pipe, item, typ)
		stages[i] = stage{function: function, safe: pipe.Safe}
		item, _ = g.analyzer.GetStreamStageType(pipe)
		typ = g.typeIn(function).(Callable).Result
	}
	task := g.newRegister("", Task{Array{typ}})
	g.emit("stream", Register(task), Register(items), Stages(stages))
	register := target(Array{typ})
	g.emit("result", Register(register), Register(task))
	return register
}

// stage returns a register with the function that a stage calls for each
// element.
func (g *generator) stage(pipe *ast.StreamPipeExpression, item symbol.Symbol, typ Type) string {
	result, _ := g.analyzer.GetStreamStageType(pipe)
	given, resultType := g.readsOf(pipe), g.typeFor(result)
	g.elements[pipe.Left] = item
	defer delete(g.elements, pipe.Left)
	if resultType == Nothing {
		// Each element still gives one of the result.
		resultType = Any
	}
	if callee := g.plainStage(pipe, item, typ, resultType); callee != nil {
		return g.closure(callee, nil, g.temporary)
	}
	function, captured := g.apart("stage", given, result, resultType, func() {
		g.replaced[pipe.Left] = g.parameter("item", typ)
		defer delete(g.replaced, pipe.Left)
		if pipe.Join != nil {
			defer g.join(pipe)()
		}
		if g.typeFor(result) != Nothing {
			g.returnValue(pipe.Call)
			return
		}
		g.evaluate(pipe.Call, "")
		register := g.newRegister("", Any)
		g.emit("const", Register(register), "nil")
		g.emit("ret", Register(register))
	})
	return g.closure(function, captured, g.temporary)
}

// plainStage returns the function that a stage calls, if that can take the
// elements as they are.
func (g *generator) plainStage(pipe *ast.StreamPipeExpression, item symbol.Symbol, typ, result Type) *Function {
	if _, _, ok := g.builtinName(pipe.Call.Function); ok || pipe.Join != nil {
		return nil
	}
	callee, arguments := g.resolve(pipe.Call)
	// The runtime only keeps the results of a memo function for calls.
	if callee == nil || len(callee.Captures) > 0 || callee.IsMemo || len(arguments) != 1 || arguments[0] != pipe.Left {
		return nil
	}
	if !g.assignable(typ, callee.Parameters[0].Type) || !g.assignable(callee.Result, result) ||
		g.unchecked(item, callee.source.ParamTypes()[0]) != nil {
		return nil
	}
	return callee
}

// join runs the branches of a join stage, each in a task. The call after them
// finds their results in joined until the returned function is called.
func (g *generator) join(pipe *ast.StreamPipeExpression) func() {
	outer := g.joined
	tasks := make([]string, len(pipe.Join.Calls))
	for i, branch := range pipe.Join.Calls {
		result, _ := g.symbolOf(branch)
		tasks[i] = g.spawn("branch", branch, append(g.readsOf(branch), pipe.Left), result, g.temporary)
	}
	joined := make([]*ast.Identifier, len(tasks))
	for i, task := range tasks {
		typ := g.typeIn(task).(Task).Result
		if typ == Nothing {
			g.unsupported("using the result of a function that returns nothing")
		}
		register := g.newRegister("", typ)
		g.emit("result", Register(register), Register(task))
		joined[i] = &ast.Identifier{Value: fmt.Sprintf("joined%d", i+1)}
		g.elements[joined[i]], _ = g.symbolOf(pipe.Join.Calls[i])
		g.replaced[joined[i]] = register
	}
	g.joined = joined
	return func() {
		for _, result := range joined {
			delete(g.elements, result)
			delete(g.replaced, result)
		}
		g.joined = outer
	}
}
