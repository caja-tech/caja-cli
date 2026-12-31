package il

import "caja-cli/internal/pipeline/analyzer/symbol"

const (
	toolType      = Named(symbol.MCPModule + ".Tool")
	mcpAnswerType = Named(symbol.MCPModule + ".Answer")
)

// toolFunction makes the function for mcp.tool. The tool calls the function of
// a shape, whose result or problem becomes the answer.
func (g *generator) toolFunction(name string) *Function {
	function := g.addHelper(name, g.builtinStruct(toolType))
	shape := g.parameter("shape", g.builtinStruct("reflection.FunctionShape"))
	description := g.parameter("description", String)
	call := g.field(shape, ".call")
	callType := g.typeIn(call)

	answer := g.addHelper("mcp.call", g.builtinStruct(mcpAnswerType))
	json := g.parameter("json", String)
	held := g.current.capture("call", callType, Register(call))
	reading := g.newRegister("", g.builtinStruct(readingType))
	g.emit("callv", Register(reading), Call("%"+held, []string{json}))
	problem, fine := g.field(reading, ".problem"), g.newLabel("fine")
	g.emit("brnil", Register(problem), Target(string(fine)))
	g.returnAnswer(g.concat(g.text("error: "), g.ensure(problem, String)), g.nothing(String), "true")
	g.place(fine)
	value := g.field(reading, ".value")
	json = g.native("http.toJSON", value)
	data := g.concat(g.text(`{"result":`), json, g.text("}"))
	// Text is easier to read without quotes.
	isText, other, text := g.newRegister("", Boolean), g.newLabel("other"), g.newRegister("", String)
	g.emit("is", Register(isText), Register(value), Operand(String))
	g.emit("brfalse", Register(isText), Target(string(other)))
	g.emit("check", Register(text), Register(value), Operand(String))
	g.returnAnswer(text, data, "false")
	g.place(other)
	g.returnAnswer(json, data, "false")
	captured := g.current.captured
	g.leave()

	isReadOnly, count, none := g.newRegister("", Boolean), g.native("array.len", g.field(shape, ".effects")), g.newRegister("", Number)
	g.emit("const", Register(none), "0")
	g.emit("eq", Register(isReadOnly), Register(count), Register(none))
	tool := g.newRegister("", toolType)
	g.emit("struct", Register(tool), Operand(toolType)+" "+Pairs([]string{
		"name", g.field(shape, ".name"),
		"description", description,
		"schema", g.field(shape, ".schema"),
		"isReadOnly", isReadOnly,
		"call", g.closure(answer, captured, g.temporary),
	}))
	g.emit("ret", Register(tool))
	g.leave()
	return function
}

// agentHandlerFunction makes the function for mcp.handler. It checks the tools
// once, and returns a handler that passes each request on to them.
func (g *generator) agentHandlerFunction(name string) *Function {
	call := func(name string, arguments ...string) string {
		return g.callBuiltin(name, signatures()[name][0], arguments, g.temporary)
	}
	handlerType := signatures()["http.attempt"][0].Parameters[0].(Callable)
	function := g.addHelper(name, handlerType)
	tools := g.parameter("tools", Array{g.builtinStruct(toolType)})
	prepared := call("mcp.prepare", tools, g.parameter("instructions", String), g.parameter("seconds", Number))

	handler := g.addHelper("mcp.handle", handlerType.Result)
	request := g.parameter("request", handlerType.Parameters()[0])
	prepared = g.current.capture("prepared", Tools, Register(prepared))
	tools = g.current.capture("tools", Array{toolType}, Register(tools))
	g.emit("ret", Register(call("mcp.respond", prepared, tools, request)))
	captured := g.current.captured
	g.leave()

	g.emit("ret", Register(g.closure(handler, captured, g.temporary)))
	g.leave()
	return function
}

func (g *generator) returnAnswer(text, data string, isError Operand) {
	flag, register := g.newRegister("", Boolean), g.newRegister("", mcpAnswerType)
	g.emit("const", Register(flag), isError)
	g.emit("struct", Register(register), Operand(mcpAnswerType)+" "+Pairs([]string{"text", text, "data", data, "isError", flag}))
	g.emit("ret", Register(register))
}
