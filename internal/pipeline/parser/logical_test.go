package parser

import (
	"strings"
	"testing"

	"caja-cli/internal/pipeline/lexer"
)

func errorsIn(source string) []string {
	p := New(lexer.New(source))
	p.Parse()
	return p.Errors()
}

func TestMixedLogicalOperatorsNeedParentheses(t *testing.T) {
	for source, want := range map[string]struct{ at, operators, one, another string }{
		"a and b or c":         {"1, Column 9", "'and' and 'or'", "(a and b) or c", "a and (b or c)"},
		"a or b and c":         {"1, Column 8", "'or' and 'and'", "(a or b) and c", "a or (b and c)"},
		"a and b xor c":        {"1, Column 9", "'and' and 'xor'", "(a and b) xor c", "a and (b xor c)"},
		"a xor b and c":        {"1, Column 9", "'xor' and 'and'", "(a xor b) and c", "a xor (b and c)"},
		"a or b xor c":         {"1, Column 8", "'or' and 'xor'", "(a or b) xor c", "a or (b xor c)"},
		"a xor b or c":         {"1, Column 9", "'xor' and 'or'", "(a xor b) or c", "a xor (b or c)"},
		"a and b or c and d":   {"1, Column 9", "'and' and 'or'", "((a and b) or c) and d", "(a and b) or (c and d)"},
		"a or b and c and d":   {"1, Column 8", "'or' and 'and'", "(a or b) and c and d", "a or (b and c and d)"},
		"a or b or c and d":    {"1, Column 13", "'or' and 'and'", "(a or b or c) and d", "a or b or (c and d)"},
		"a or b xor c and d":   {"1, Column 8", "'or' and 'xor'", "((a or b) xor c) and d", "(a or b) xor (c and d)"},
		"a == 1 or !b and c<2": {"1, Column 14", "'or' and 'and'", "(a == 1 or !b) and c<2", "a == 1 or (!b and c<2)"},
		// What is in parentheses stays as it is.
		"(a or b) and c or d": {"1, Column 16", "'and' and 'or'", "((a or b) and c) or d", "(a or b) and (c or d)"},
		// In text, and behind it.
		`f("x  # y") and s != "" or c`: {"1, Column 25", "'and' and 'or'", `(f("x  # y") and s != "") or c`, `f("x  # y") and (s != "" or c)`},
		`"é" == s and b or c`:          {"1, Column 17", "'and' and 'or'", `("é" == s and b) or c`, `"é" == s and (b or c)`},
		`"${a and b or c}"`:            {"1, Column 12", "'and' and 'or'", "(a and b) or c", "a and (b or c)"},
		// Over several lines, with comments between them.
		"a # one\n\tand b # two\n\tor c": {"3, Column 2", "'and' and 'or'", "(a and b) or c", "a and (b or c)"},
		// Long values, and those with several lines, would hide the rest.
		"f({\n\tx: 1\n}) and b or c":            {"3, Column 10", "'and' and 'or'", "(... and b) or c", "... and (b or c)"},
		strings.Repeat("a", 61) + " and b or c": {"1, Column 69", "'and' and 'or'", "(... and b) or c", "... and (b or c)"},
		"if (a and b or c) { d }":               {"1, Column 13", "'and' and 'or'", "(a and b) or c", "a and (b or c)"},
	} {
		message := "[Line " + want.at + "] syntax error: " + want.operators + " can't be mixed without parentheses. Write '" + want.one + "' or '" + want.another + "'"
		if got := errorsIn(source); len(got) != 1 || got[0] != message {
			t.Errorf("%s\ngot  %q\nwant %q", source, got, message)
		}
		if strings.Contains(want.one, "...") {
			continue
		}
		for _, suggestion := range []string{want.one, want.another} {
			if got := errorsIn(suggestion); len(got) > 0 {
				t.Errorf("the suggestion %s has errors: %q", suggestion, got)
			}
		}
	}
}

func TestLogicalOperatorsThatNeedNoParentheses(t *testing.T) {
	for _, source := range []string{
		"a and b and c and d",
		"a or b or c",
		"a xor b xor c",
		"(a and b) or c",
		"a and (b or c)",
		"(a or b) and (c xor d) and (e or f or g)",
		"a and f(b or c) and [d xor e][0]",
		"a and !(b or c)",
		"a and if (b or c) { d } else { e xor f }",
		"let x = a and b\nlet y = c or d",
		"[a and b, c or d]",
		"a and g(x => x or b) and c",
	} {
		if got := errorsIn(source); len(got) > 0 {
			t.Errorf("%s: %q", source, got)
		}
	}
}
