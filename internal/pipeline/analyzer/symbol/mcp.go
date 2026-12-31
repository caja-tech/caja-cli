package symbol

import (
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"caja-cli/internal/pipeline/lexer"
)

// MCPModule offers functions to agents as tools. A program can make a Tool by
// itself, and not only with mcp.tool.
const MCPModule = "mcp"

var (
	mcpAnswerSymbol = NewStructDefSymbol("Answer", nil, map[string]StructFieldSymbol{
		"text":    {Type: textSymbol},
		"data":    {Type: &NullableSymbol{Underlying: textSymbol}},
		"isError": {Type: NewBasicSymbol(environment.BOOLEAN_OBJ)},
	}, MCPModule)

	mcpToolSymbol = NewStructDefSymbol("Tool", nil, map[string]StructFieldSymbol{
		"name":        {Type: textSymbol},
		"description": {Type: textSymbol},
		"schema":      {Type: textSymbol},
		"isReadOnly":  {Type: NewBasicSymbol(environment.BOOLEAN_OBJ)},
		"call":        {Type: NewFunctionSymbol("", "call", []string{"json"}, nil, 1, []Symbol{textSymbol}, mcpAnswerSymbol)},
	}, MCPModule)
)

func mcpModule() (map[string]Symbol, map[string]Symbol, bool) {
	result := NewGenericSymbol("R")
	shape := instanceOf(functionShapeSymbol, result, functionShapeFields(result))
	_, httpTypes, _ := GetStandardModule("http")
	number := NewBasicSymbol(environment.NUMBER_OBJ)
	return map[string]Symbol{
			"tool":   NewFunctionSymbol(MCPModule, "tool", []string{"shape", "description"}, []string{"R"}, 2, []Symbol{shape, textSymbol}, mcpToolSymbol),
			"listen": NewFunctionSymbol(MCPModule, "listen", []string{"tools", "instructions", "timeoutSeconds"}, nil, 3, []Symbol{NewArraySymbol(mcpToolSymbol), textSymbol, number}, NewBasicSymbol(environment.NULL_OBJ)),
			// The same over HTTP, for a route of any path.
			"handler": NewFunctionSymbol(MCPModule, "handler", []string{"tools", "instructions", "timeoutSeconds"}, nil, 3, []Symbol{NewArraySymbol(mcpToolSymbol), textSymbol, number}, httpTypes["Handler"]),
		}, map[string]Symbol{
			"Tool":   mcpToolSymbol,
			"Answer": mcpAnswerSymbol,
		}, true
}

// HasOwnTypes tells whether the types of a built-in module have its name, and
// are ordinary structs. Those of http came before, and belong to no module.
func HasOwnTypes(module string) bool {
	return module == ReflectionModule || module == MCPModule
}

// builtinDefaults has functions of built-in modules with parameters that a call
// can leave out. The literals only have the parameters, and each default value
// is a constant.
var builtinDefaults = map[string]map[string]*ast.FunctionLiteral{
	MCPModule: {"listen": toolParameters, "handler": toolParameters},
	"http": {"listen": {Parameters: []*ast.Parameter{
		{Name: "router"},
		{Name: "port"},
		{Name: "host", Default: &ast.StringLiteral{Value: "0.0.0.0"}},
		{Name: "tokenVariable", Default: &ast.StringLiteral{}},
		{Name: "isPublic", Default: &ast.BooleanLiteral{}},
		{Name: "onlyOwnSite", Default: &ast.BooleanLiteral{}},
	}}},
}

var toolParameters = &ast.FunctionLiteral{Parameters: []*ast.Parameter{
	{Name: "tools"},
	{Name: "instructions", Default: &ast.StringLiteral{}},
	{Name: "timeoutSeconds", Default: &ast.NumberLiteral{Token: lexer.Token{Type: lexer.NUMBER, Literal: "30"}, Value: 30}},
}}

// NewStandardModuleSymbol returns a built-in module for an import.
func NewStandardModuleSymbol(name, path string) (*ModuleSymbol, bool) {
	scope, types, ok := GetStandardModule(path)
	if !ok {
		return nil, false
	}
	module := NewModuleSymbol(name, scope, types, nil, nil, nil, path)
	module.Functions = builtinDefaults[path]
	return module, true
}
