package il

import (
	"fmt"
	"slices"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
)

// A program with domains can answer questions about them. The library that
// makes domains does the work, and this only connects the two: it finds the
// constants that hold a domain, and writes a function that passes them on.

// domainLibrary is the package that makes domains, and domainVersion the one
// that this compiler knows. It relies on the type Domain, on
//
//	answer(domains: [reflection.Constant<Domain>], question: String)
//
// which gives a struct with a code, a text, data and notes, on the functions in
// partMakers, and on description(text), whose texts are also in JSON Schemas.
const (
	domainLibrary = "@caja/domain"
	domainVersion = "0.1.0"
)

// partMakers are the functions that take the shape of a function, and make a
// part of a domain out of it.
var partMakers = []string{"rule", "law", "action", "generator"}

// oracle writes the function that answers questions, if the program has
// domains.
func (g *generator) oracle() {
	library := g.units[domainLibrary]
	if library == nil {
		return
	}
	answer, domain := g.answerFunction(library)
	if len(g.constantsOf(domain)) == 0 {
		return
	}
	function := &Function{Name: unique(g.names, entryName+".oracle"), Result: answer.Result}
	g.module.Functions = append(g.module.Functions, function)
	g.module.Oracle = function.Name
	g.enter(function, nil)
	g.current.hidden = true
	question := g.parameter("question", String)
	finder := g.constantFinder(domain)
	domains := g.emitCall("call", Call("@"+finder.Name, nil), finder.Result, g.temporary)
	g.emit("ret", Register(g.emitCall("call", Call("@"+answer.Name, []string{domains, question}), answer.Result, g.temporary)))
	g.leave()
}

// answerFunction finds the function of the library that answers questions, and
// the type of a domain.
func (g *generator) answerFunction(library *unit) (*Function, symbol.Symbol) {
	answer := library.scope["answer"].function
	if answer != nil && len(answer.Parameters) == 2 {
		typ := Named(library.moduleName + ".Answer")
		has := []Type{answer.Parameters[0].Type, answer.Parameters[1].Type, answer.Result}
		result := g.structs[typ]
		if slices.Equal([]Type{Array{constantType}, String, typ}, has) && len(result) == 4 &&
			result["code"] == Number && result["text"] == String && result["data"] == String &&
			result["notes"] == OrNil(String) {
			item := answer.source.ParamTypes()[0].(*symbol.ArraySymbol).ElementSymbol()
			domain := symbol.StructDefinition(symbol.StructDefinition(item).InstantiatedTypes[0])
			if domain != nil && domain.FilePath == domainLibrary && domain.Name == "Domain" {
				return answer, domain
			}
		}
	}
	panic(&SourceError{
		Message: "the installed version of " + domainLibrary + " doesn't fit this version of caja. Suggestion: npm install " + domainLibrary + "@" + domainVersion,
		File:    library.file,
		Line:    1,
	})
}

// answering is a function that a domain calls to answer something.
type answering struct {
	name     string
	function *Function
	// file and line are where the domain names it.
	file string
	line int
}

// noteDomainParts looks at a call, and remembers the shapes that become a part
// of a domain. One that gets there in another way, such as in a variable, is
// refused by the library when somebody asks.
func (g *generator) noteDomainParts(called *Function, arguments []ast.Expression) {
	library := g.units[domainLibrary]
	if library == nil {
		return
	}
	isMaker := func(name string) bool { return library.scope[name].function == called }
	if !slices.ContainsFunc(partMakers, isMaker) {
		return
	}
	for _, argument := range arguments {
		if _, isShape := argument.(*ast.ShapeExpression); isShape {
			g.domainParts[argument] = true
		}
	}
}

// checkDomains refuses a rule, a law, an action or a generator that does more than
// calculate. Asking a question must not change anything.
func (g *generator) checkDomains() {
	for _, part := range g.answering {
		for _, use := range g.module.usesOf(part.function, nil) {
			if isHarmless(use) {
				continue
			}
			panic(&SourceError{
				Message: fmt.Sprintf("'%s' is a part of a domain, so it must only calculate, but it needs '%s' at %s:%d", part.name, use.Effect, g.module.Files[use.File], use.Line),
				File:    part.file,
				Line:    part.line,
			})
		}
	}
}

// isHarmless tells whether an answer may depend on this. The clock and random
// numbers change nothing outside.
func isHarmless(use Use) bool { return use.Effect == "time" || use.Effect == "rand" }

// offers are the built-ins that let others ask the program. A question from the
// command line doesn't start any of this. The runtime has the same list, in
// SystemCall::is_harmless.
var offers = []string{
	"http.newRouter", "http.route", "http.use", "http.handlers", "http.middleware", "http.serve",
	"http.limitRate", "http.limitConcurrency", "http.admit", "http.refusal", "http.finish", "http.attempt",
	"mcp.listen", "mcp.prepare", "mcp.respond", "options.file", "options.refuse",
	"restart.kept", "restart.keep", "restart.replace", "restart.tell",
}

// findRefusals finds the lines that do more than answer a question from the
// command line. Shared memory is gone with the program, so it is no reason.
func (g *generator) findRefusals() {
	if g.module.Oracle == "" {
		return
	}
	for _, function := range g.module.Functions {
		if function.Name != g.module.Entry && function.Name != g.module.Oracle {
			continue
		}
		for _, use := range g.module.usesOf(function, offers) {
			// Seen from the oracle, what the program made has no line. It has
			// one as seen from the entry.
			if use.Line > 0 && !isHarmless(use) && use.Effect != sharedEffect && !slices.Contains(g.module.Refusals, use) {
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
