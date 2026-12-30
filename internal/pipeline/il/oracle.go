package il

import (
	"slices"
	"strings"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
)

// A program with domains can answer questions about them. The library that
// makes domains does the work, and this only connects the two: it finds the
// constants that hold a domain, and writes a function that passes them on.

// domainLibrary is the package that makes domains, and domainVersion the one
// that this compiler knows. It relies on the type Domain, on
//
//	answer(domains: [Domain], constants: [reflection.Field], question: String)
//
// which gives a struct with a code, a text and data, and on the function
// description(text), whose texts are also in JSON Schemas.
const (
	domainLibrary = "@caja/domain"
	domainVersion = "0.1.0"
)

// oracle writes the function that answers questions, if the program has
// domains.
func (g *generator) oracle(files []*unit) {
	library := g.units[domainLibrary]
	if library == nil {
		return
	}
	answer := g.answerFunction(library)
	type exposed struct {
		annotatedItem
		value binding
	}
	var domains []exposed
	for _, file := range files {
		// Packages use domains for themselves, and only the project shows its.
		if slices.Contains(strings.Split(file.file, "/"), "node_modules") {
			continue
		}
		for _, statement := range file.program.Statements {
			constant, ok := statement.(*ast.ConstStatement)
			if !ok || constant.IsPrivate || isName(constant.Value) {
				continue
			}
			typ, _ := file.analyzer.GetSymbol(constant.Value)
			def := symbol.StructDefinition(typ)
			if _, isNullable := typ.(*symbol.NullableSymbol); isNullable || def == nil || def.FilePath != domainLibrary || def.Name != "Domain" {
				continue
			}
			item, _ := annotatedStatement(file, statement)
			domains = append(domains, exposed{item, file.scope[constant.Name.Value]})
		}
	}
	if len(domains) == 0 {
		return
	}

	function := &Function{Name: unique(g.names, entryName+".oracle"), Result: answer.Result}
	g.module.Functions = append(g.module.Functions, function)
	g.module.Oracle = function.Name
	g.enter(function, nil)
	g.current.hidden = true
	question := g.parameter("question", String)
	values := make([]string, len(domains))
	constants := make([]string, len(domains))
	for i, domain := range domains {
		domain.value.global = g.globals[domain.value.register]
		values[i] = g.local(domain.value).register
		constants[i] = g.shapeStruct("reflection.Field", g.temporary, []string{
			"name", g.text(domain.name),
			"kind", g.text("Domain"),
			"id", g.text(string(answer.Parameters[0].Type.(Array).Item.(Named))),
			annotationsField, g.annotations(domain.annotatedItem),
		})
	}
	array := func(items []string, typ Type) string {
		register := g.newRegister("", typ)
		g.emit("array", Register(register), List(items))
		return register
	}
	given := []string{array(values, answer.Parameters[0].Type), array(constants, answer.Parameters[1].Type), question}
	g.emit("ret", Register(g.emitCall("call", Call("@"+answer.Name, given), answer.Result, g.temporary)))
	g.leave()
}

// isName tells whether an expression only names something. A constant with that
// value is another name for a domain, and not another domain.
func isName(n ast.Expression) bool {
	switch n := n.(type) {
	case *ast.Identifier:
		return true
	case *ast.PropertyExpression:
		return isName(n.Object)
	}
	return false
}

// answerFunction finds the function of the library that answers questions.
func (g *generator) answerFunction(library *unit) *Function {
	answer := library.scope["answer"].function
	if answer != nil {
		typ := func(name string) Type { return Named(library.moduleName + "." + name) }
		var wants, has []Type
		wants = []Type{Array{typ("Domain")}, Array{Named("reflection.Field")}, String, typ("Answer")}
		for _, parameter := range answer.Parameters {
			has = append(has, parameter.Type)
		}
		result := g.structs[Named(library.moduleName+".Answer")]
		if slices.Equal(wants, append(has, answer.Result)) && len(result) == 3 &&
			result["code"] == Number && result["text"] == String && result["data"] == String {
			return answer
		}
	}
	panic(&SourceError{
		Message: "the installed version of " + domainLibrary + " doesn't fit this version of caja. Suggestion: npm install " + domainLibrary + "@" + domainVersion,
		File:    library.file,
		Line:    1,
	})
}

// findRefusals finds the lines that do more than answer. The clock and random
// numbers are fine: they change nothing outside.
func (g *generator) findRefusals() {
	if g.module.Oracle == "" {
		return
	}
	for _, function := range g.module.Functions {
		if function.Name != g.module.Entry && function.Name != g.module.Oracle {
			continue
		}
		for _, use := range g.module.usesOf(function) {
			// Seen from the oracle, what the program made has no line. It has
			// one as seen from the entry.
			if use.Line > 0 && use.Effect != "time" && use.Effect != "rand" && !slices.Contains(g.module.Refusals, use) {
				g.module.Refusals = append(g.module.Refusals, use)
			}
		}
	}
}

// descriptionOf returns the description of a type, if it has one.
func (g *generator) descriptionOf(path, name string) string {
	file := g.units[path]
	if file == nil {
		return ""
	}
	item, _ := annotatedStatement(file, g.statementOf(path, name))
	return g.description(item)
}

// description returns the text of the library's @description above an item. As
// its argument is fixed, there's no need to run it.
func (g *generator) description(item annotatedItem) string {
	library := g.units[domainLibrary]
	if library == nil {
		return ""
	}
	entry := library.analyzer.GlobalScope()["description"]
	for _, annotation := range item.annotations {
		call := annotation.Call
		if entry.Function == nil || item.file.analyzer.FunctionOf(call.Function) != entry.Function {
			continue
		}
		arguments := call.Arguments
		for _, named := range call.NamedArguments {
			arguments = append(arguments[:len(arguments):len(arguments)], named.Value)
		}
		if len(arguments) == 1 {
			if text, ok := arguments[0].(*ast.StringLiteral); ok {
				return text.Value
			}
		}
	}
	return ""
}
