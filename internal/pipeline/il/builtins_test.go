package il

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/environment"
)

// notInTable holds the built-ins that aren't in builtins.txt: they compile
// to other instructions, or to functions around other built-ins.
var notInTable = map[string]string{
	"js.raw":                      "a constant",
	"program.testFiles":           "a constant",
	"mcp.tool":                    "a function that makes an mcp.Tool",
	"http.ok":                     "a struct",
	"http.text":                   "a struct",
	"http.json":                   "a struct",
	"http.notFound":               "a struct",
	"http.badRequest":             "a struct",
	"http.serverError":            "a struct",
	"http.listen":                 "a function around http.serve",
	"http.rateLimiter":            "a function around http.limitRate",
	"http.concurrencyLimiter":     "a function around http.limitConcurrency",
	"http.distributedRateLimiter": "a function around http.limitSharedRate",
	"http.reportErrors":           "a function around http.attempt",
	"shared.update":               "a call between shared.startUpdate and shared.endUpdate",
	"mcp.handler":                 "a function around mcp.prepare and mcp.respond",
}

// notInAnalyzer holds what programs can only use through other functions.
var notInAnalyzer = []string{
	"json.choice", "json.expected", "json.fields", "json.parse", "json.problem", "json.show", "json.tidy",
	"json.toDate", "json.toDuration", "json.toInstant", "json.toNumber",
	"http.route", "http.folder", "http.use", "http.handlers", "http.middleware", "http.serve", "http.send",
	"http.limitRate", "http.limitConcurrency", "http.limitSharedRate", "http.admit", "http.refusal", "http.finish",
	"http.attempt", "mcp.prepare", "mcp.respond", "shared.startUpdate", "shared.endUpdate",
}

// TestTableMatchesAnalyzer compares the types in builtins.txt with those the
// analyzer knows.
func TestTableMatchesAnalyzer(t *testing.T) {
	missing := map[string]bool{}
	for name := range signatures() {
		missing[name] = !slices.Contains(notInAnalyzer, name)
	}
	for _, module := range []string{"array", "cast", "date", "doc", "http", "js", "log", "map", "math", "mcp", "options", "program", "restart", "shared", "string", "time"} {
		members, _, ok := symbol.GetStandardModule(module)
		if !ok {
			t.Fatalf("there is no module %s", module)
		}
		for function, found := range members {
			name := module + "." + function
			delete(missing, name)
			var want string
			switch s := found.(type) {
			case *symbol.BuiltinSymbol:
				_, want, _ = strings.Cut(s.Label, "(")
				for _, parameter := range s.Params {
					_, typ, _ := strings.Cut(parameter, ": ")
					want = strings.Replace(want, parameter, typ, 1)
				}
				want = strings.Replace("("+want, "-> Nil", "-> Nothing", 1)
			case *symbol.FunctionSymbol:
				parameters := make([]string, len(s.ParamTypes()))
				for i, parameter := range s.ParamTypes() {
					parameters[i] = describe(t, parameter)
				}
				want = fmt.Sprintf("(%s) -> %s", strings.Join(parameters, ", "), describe(t, s.ReturnType()))
			default:
				if mathConstants[function] == "" {
					t.Errorf("the constant %s has no value", name)
				}
				continue
			}
			found := signatures()[name]
			if reason := notInTable[name]; reason != "" {
				if len(found) > 0 {
					t.Errorf("%s is in the table now; remove it from notInTable", name)
				}
				continue
			}
			if name == "cast.to" {
				// It has a line for each type it converts to.
				continue
			}
			if len(found) != 1 {
				t.Errorf("builtins.txt has %d lines for %s%s", len(found), name, want)
				continue
			}
			got := NewCallable(found[0].Parameters, found[0].Result).String()
			if got != "fn"+want {
				t.Errorf("%s is %s in builtins.txt, and %s in the analyzer", name, got, want)
			}
		}
	}
	for name, isMissing := range missing {
		if !isMissing {
			continue
		}
		t.Errorf("the analyzer has no %s", name)
	}
}

// describe writes the type of a parameter like builtins.txt does.
func describe(t *testing.T, s symbol.Symbol) string {
	t.Helper()
	switch s := s.(type) {
	case *symbol.GenericSymbol:
		return s.Name
	case *symbol.ArraySymbol:
		return "[" + describe(t, s.ElementSymbol()) + "]"
	case *symbol.NullableSymbol:
		if _, isBasic := s.Underlying.(*symbol.BasicSymbol); isBasic {
			return describe(t, s.Underlying) + "?"
		}
		return "(" + describe(t, s.Underlying) + ")?"
	case *symbol.MapSymbol:
		return "map[" + describe(t, s.Key) + "]" + describe(t, s.Value)
	case *symbol.StructDefSymbol:
		return s.String()
	case *symbol.BasicSymbol:
		switch s.Type() {
		case environment.ANY_OBJ:
			return "Any"
		case environment.NULL_OBJ:
			return "Nothing"
		}
		return string(s.Type())
	case *symbol.FunctionSymbol:
		return "function"
	}
	t.Fatalf("unexpected type %s", s)
	return ""
}

// The runtime has the same list in tests/builtins.rs.
func TestIsValidFormat(t *testing.T) {
	for _, format := range []string{
		"%s", "%4s|", "%-4v|", "100%% %d%%", "%05d", "%+d", "%+05d", "%-05d|", "%f", "%.0f", "%8.2f|", "%t", "%1000d",
	} {
		if !isValidFormat(format) {
			t.Errorf("%q should be valid", format)
		}
	}
	for _, format := range []string{
		"", "a", "%", "%%", "%5", "%x", "%d%d", "% d", "%1001d", "%.1001f", "%.2d", "%+s", "%0s", "%é", "%.f",
		"%99999999999999999999d",
	} {
		if isValidFormat(format) {
			t.Errorf("%q should be invalid", format)
		}
	}
}
