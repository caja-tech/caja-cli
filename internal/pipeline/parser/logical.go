package parser

import (
	"fmt"
	"slices"
	"strings"

	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/lexer"
)

// span is where an expression begins and ends.
type span struct{ first, last lexer.Token }

// logicalChain is a row of values with and, or and xor between them, such as
// a and b and c. What is in parentheses is a single value.
type logicalChain struct {
	values    []span
	operators []lexer.Token
}

func isLogical(tokenType lexer.TokenType) bool {
	return tokenType == lexer.AND || tokenType == lexer.OR || tokenType == lexer.XOR
}

// parseLogicalExpression parses what follows and, or or xor. These have the
// same strength, and other languages give and more. So whoever mixes them has
// to say with parentheses what is meant.
func (p *Parser) parseLogicalExpression(left ast.Expression) ast.Expression {
	chain := p.chains[left]
	if chain == nil {
		chain = &logicalChain{values: []span{p.beforeOperator}}
	}
	delete(p.chains, left)
	operator, first := p.currToken, p.peekToken

	expression := p.parseInfixExpression(left)

	chain.operators = append(chain.operators, operator)
	chain.values = append(chain.values, span{first, p.currToken})
	if isLogical(p.peekToken.Type) {
		if p.chains == nil {
			p.chains = make(map[ast.Expression]*logicalChain)
		}
		p.chains[expression] = chain
	} else {
		p.checkChain(chain)
	}
	return expression
}

func (p *Parser) checkChain(chain *logicalChain) {
	operators := make([]string, len(chain.operators))
	for i, operator := range chain.operators {
		operators[i] = operator.Literal
	}
	other := slices.IndexFunc(operators, func(operator string) bool { return operator != operators[0] })
	if other < 0 {
		return
	}
	values := make([]string, len(chain.values))
	for i, value := range chain.values {
		values[i] = shortened(p.tknzr.Source(value.first, value.last))
	}
	one, another := waysToGroup(values, operators)
	p.reportError(chain.operators[other], fmt.Sprintf(
		"syntax error: '%s' and '%s' can't be mixed without parentheses. Write '%s' or '%s'",
		operators[0], operators[other], one, another))
}

// shortened leaves out what would make a message hard to read.
func shortened(source string) string {
	const most = 60
	if len(source) > most || strings.Contains(source, "\n") {
		return "..."
	}
	return source
}

// waysToGroup returns two ways to write a chain of mixed operators with
// parentheses: from left to right, and another one, where and comes first if
// that makes a difference.
func waysToGroup(values, operators []string) (string, string) {
	fromLeft := groupFromLeft(values, operators)
	if another := groupFromLeft(groupAnds(values, operators)); another != fromLeft {
		return fromLeft, another
	}
	return fromLeft, groupFromRight(values, operators)
}

func groupFromLeft(values, operators []string) string {
	text := values[0]
	for i, operator := range operators {
		if i > 0 && operator != operators[i-1] {
			text = "(" + text + ")"
		}
		text += " " + operator + " " + values[i+1]
	}
	return text
}

func groupFromRight(values, operators []string) string {
	text := values[len(values)-1]
	for i, operator := range slices.Backward(operators) {
		if i+1 < len(operators) && operator != operators[i+1] {
			text = "(" + text + ")"
		}
		text = values[i] + " " + operator + " " + text
	}
	return text
}

// groupAnds makes one value of all that have only and between them. The
// operators that are left are the others.
func groupAnds(values, operators []string) ([]string, []string) {
	var grouped, others []string
	group := values[:1]
	finish := func() {
		text := strings.Join(group, " and ")
		if len(group) > 1 {
			text = "(" + text + ")"
		}
		grouped = append(grouped, text)
	}
	for i, operator := range operators {
		if operator == "and" {
			group = values[i+1-len(group) : i+2]
			continue
		}
		finish()
		others = append(others, operator)
		group = values[i+1 : i+2]
	}
	finish()
	return grouped, others
}
