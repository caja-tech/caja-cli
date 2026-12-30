package ast

import (
	"caja-cli/internal/pipeline/lexer"
	"fmt"
)

// DiagnosticError represents an error with its associated token and message.
type DiagnosticError struct {
	Token   lexer.Token
	Message string
	// File is the path of the module that has the error. It is empty for the
	// file that is analyzed itself.
	File string
}

func (e DiagnosticError) String() string {
	place := fmt.Sprintf("Line %d, Column %d", e.Token.Line, e.Token.Column)
	if e.File != "" {
		place = e.File + ", " + place
	}
	return fmt.Sprintf("[%s] %s", place, e.Message)
}
