package il

import (
	"fmt"
	"slices"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
)

const sharedEffect = "shared"

// fitInUpdate are the system calls that a function for shared.update can use.
// They don't wait, and what restart notes only counts at the end of the update.
// The runtime has the same list, in SystemCall::fits_in_update.
var fitInUpdate = []string{"time.now", "time.since", "date.today", "math.rand", "restart.keep", "restart.replace", "restart.tell"}

// update is a function that computes a shared value, and where the program
// gives it to shared.update.
type update struct {
	function *Function
	file     string
	line     int
}

// shared compiles a call of a function in the shared module.
func (g *generator) shared(name string, n *ast.CallExpression, arguments []ast.Expression, target func(Type) string) string {
	call := func(name string, target func(Type) string, arguments ...string) string {
		return g.callBuiltin("shared."+name, signatures()["shared."+name][0], arguments, target)
	}
	if name == "new" {
		found, _ := g.symbolOf(n)
		value := found.(*symbol.SharedSymbol).Value
		typ := g.typeFor(value)
		register := g.ensure(g.evaluateAs(arguments[0], value, ""), typ)
		if g.typeIn(register) != typ {
			// Its type also decides what an update may put there.
			exact := g.newRegister("", typ)
			g.store(exact, register)
			register = exact
		}
		return call(name, target, register)
	}
	memory := g.value(arguments[0])
	if name == "read" {
		return call(name, target, memory)
	}
	value, _ := g.symbolOf(n)
	typ := g.typeFor(value)
	start := len(g.current.function.Body)
	change := g.ensure(g.evaluateAs(arguments[1], symbol.SharedChange(value), ""), NewCallable([]Type{typ}, typ))
	g.noteUpdate(g.current.function.Body[start:])
	old := call("startUpdate", g.temporary, memory)
	result := target(typ)
	g.emit("callv", Register(result), Call("%"+change, []string{old}))
	call("endUpdate", g.temporary, memory, result)
	return result
}

// noteUpdate remembers the functions that these instructions make, to check
// them once the whole program is known.
func (g *generator) noteUpdate(lines []Line) {
	for _, line := range lines {
		closure, ok := line.(Instruction)
		if !ok || closure.Name != "closure" {
			continue
		}
		for _, function := range g.module.Functions {
			if Operand("@"+function.Name) == Operand(closure.Operands[1].target()) {
				g.updates = append(g.updates, update{function, g.file, g.current.line})
			}
		}
	}
}

// checkUpdates refuses a function for shared.update that does more than
// compute, because others wait for it. Tasks for that are fine. The runtime does
// the same with functions that only turn up there, and also makes sure that it
// doesn't wait for a task from before.
func (g *generator) checkUpdates() {
	for _, update := range g.updates {
		g.module.follow(update.function, false, func(line Instruction, from Location) {
			if line.Name != "sys" || slices.Contains(fitInUpdate, line.Operands[1].target()) {
				return
			}
			name := line.Operands[1].target()
			what := fmt.Sprintf("'%s'", Effects(name)[0])
			if name == "time.sleep" {
				what = "time.sleep"
			}
			panic(&SourceError{
				Message: fmt.Sprintf("the function of shared.update can only compute, because others wait for it, but it needs %s at %s:%d", what, g.module.Files[from.File], from.Line),
				File:    update.file,
				Line:    update.line,
			})
		})
	}
}
