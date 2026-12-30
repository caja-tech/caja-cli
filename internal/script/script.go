package script

import (
	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
	"caja-cli/internal/pipeline/lexer"
	"caja-cli/internal/pipeline/parser"
	"fmt"
	"io"
	"os"
)

// ParseWithDir parses a script and performs semantic analysis,
// returning the AST and the global environment with cached module ASTs. It
// prints the errors in the script.
func ParseWithDir(input string, baseDir string, filePath string) (*ast.Program, *environment.Environment, *analyzer.Analyzer, error) {
	return Parse(input, baseDir, filePath, os.Stdout)
}

// Parse is ParseWithDir for a caller that wants the errors somewhere else.
func Parse(input string, baseDir string, filePath string, report io.Writer) (*ast.Program, *environment.Environment, *analyzer.Analyzer, error) {
	tknzr := lexer.New(input)
	p := parser.New(tknzr)
	prog := p.Parse()
	p.WriteErrors(report)
	if p.HasErrors() {
		return nil, nil, nil, fmt.Errorf("errors found while parsing input")
	}

	globalEnv := environment.NewEnvironment(baseDir, filePath, false)
	a := analyzer.New(globalEnv)
	a.Run(prog)
	a.WriteErrors(report)
	if a.HasErrors() {
		return nil, nil, nil, fmt.Errorf("errors found while performing semantical analysis on input")
	}

	return prog, globalEnv, a, nil
}
