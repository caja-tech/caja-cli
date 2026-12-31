package lsp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owenrumney/go-lsp/lsp"
	"github.com/owenrumney/go-lsp/servertest"
)

func TestTextDocumentHover(t *testing.T) {
	tests := []struct {
		name           string
		uri            string
		input          string
		queryLine      int
		queryChar      int
		expectedNil    bool
		expectedString string
	}{
		{
			name: "Type Constraint Hover Base Type",
			uri:  "file:///test_tc_hover_base.caja",
			input: `type Customer struct { age Number }
define MajorCustomer constraints Customer with: fn(c: Customer) -> Boolean { return true }`,
			queryLine:      1,
			queryChar:      35,
			expectedNil:    false,
			expectedString: "Customer",
		},
		{
			name: "Named Import Hover",
			uri:  "file:///test_named_import_hover.caja",
			input: `import { max } from "math"
max(1, 2)`,
			queryLine:      1,
			queryChar:      1,
			expectedNil:    false,
			expectedString: "max(a: Number, b: Number) -> Number",
		},
		{
			name:           "Shared Value Hover",
			uri:            "file:///test_shared_hover.caja",
			input:          "import \"shared\"\nconst visits = shared.new::<[Number]>([])\nshared.read(visits)",
			queryLine:      2,
			queryChar:      14,
			expectedString: "Shared<[Number]>",
		},
		{
			name:           "Shared Function Hover",
			uri:            "file:///test_shared_function_hover.caja",
			input:          "import { read } from \"shared\"\nread",
			queryLine:      0,
			queryChar:      10,
			expectedString: "read",
		},
		{
			name:           "Option Hover",
			uri:            "file:///test_option_hover.caja",
			input:          "import { file } from \"options\"\nlet text = file(\"data\")\ntext",
			queryLine:      2,
			queryChar:      1,
			expectedString: "String?",
		},
		{
			name:           "Kept Texts Hover",
			uri:            "file:///test_kept_hover.caja",
			input:          "import { kept } from \"restart\"\nlet texts = kept(\"data\")\ntexts",
			queryLine:      2,
			queryChar:      1,
			expectedString: "[String]",
		},
		{
			name:           "Held Value Hover",
			uri:            "file:///test_held_value_hover.caja",
			input:          "import \"reflection\"\ntype A struct { n Number }\nlet held = (::A).hold(A { n: 1 })\nheld",
			queryLine:      3,
			queryChar:      1,
			expectedString: "reflection.Reading<reflection.Value>",
		},
		{
			name:           "Valid Variable",
			uri:            "file:///test_valid_var.caja",
			input:          "let multiplier = 5 \nmultiplier",
			queryLine:      1,
			queryChar:      3,
			expectedNil:    false,
			expectedString: "Number",
		},
		{
			name:        "Unopened Document",
			uri:         "file:///test_unopened.caja",
			input:       "",
			queryLine:   0,
			queryChar:   0,
			expectedNil: true,
		},
		{
			name:        "Whitespace",
			uri:         "file:///test_whitespace.caja",
			input:       "let x = 10\n    \nx",
			queryLine:   1,
			queryChar:   2,
			expectedNil: true,
		},
		{
			name:           "Complex Type (Function)",
			uri:            "file:///test_complex_type.caja",
			input:          "let add = fn(x: Number, y: Number) -> Number { return x + y }\nadd(1, 2)",
			queryLine:      1,
			queryChar:      1,
			expectedNil:    false,
			expectedString: "add(x: Number, y: Number) -> Number",
		},
		{
			name:           "Default Values",
			uri:            "file:///test_default_values.caja",
			input:          "let add = fn(x: Number, y: Number = x) -> Number { return x + y }\nadd(1)",
			queryLine:      1,
			queryChar:      1,
			expectedString: "add(x: Number, y: Number = x) -> Number",
		},
		{
			name:           "Shape of a Function",
			uri:            "file:///test_shape.caja",
			input:          "let add = fn(x: Number, y: Number = 1) -> Number { return x + y }\nlet s = ::add",
			queryLine:      1,
			queryChar:      10,
			expectedString: "add(x: Number, y: Number = 1) -> Number",
		},
		{
			name:           "Variable with a Shape",
			uri:            "file:///test_shape_variable.caja",
			input:          "type A struct { n Number }\nlet s = ::A",
			queryLine:      1,
			queryChar:      4,
			expectedString: "reflection.Shape<A>",
		},
		{
			name:           "Annotation",
			uri:            "file:///test_annotation.caja",
			input:          "type Note struct { text String }\nconst note = fn(text: String) -> Note { return Note { text: text } }\n@note(\"a\")\ntype A struct { n Number }",
			queryLine:      2,
			queryChar:      2,
			expectedString: "note(text: String) -> Note",
		},
		{
			name:           "Built-in with Default Values",
			uri:            "file:///test_mcp.caja",
			input:          "import \"mcp\"\nmcp.listen([])",
			queryLine:      1,
			queryChar:      6,
			expectedString: `listen(tools: [mcp.Tool], instructions: String = "", timeoutSeconds: Number = 30) -> Nothing`,
		},
		{
			name:           "Undeclared Variable",
			uri:            "file:///test_undeclared.caja",
			input:          "let x = 10\ny",
			queryLine:      1,
			queryChar:      0,
			expectedNil:    false,
			expectedString: "Any",
		},
		{
			name: "Array push function hover",
			uri:  "file:///test_array_push_hover.caja",
			input: `import array
let arr = [1, 2]
array.push(arr, 3)`,
			queryLine:      2,
			queryChar:      9,
			expectedNil:    false,
			expectedString: "push(arr: [T], item: T) -> [T]",
		},
		{
			name: "cast.to function hover",
			uri:  "file:///test_cast_to_hover.caja",
			input: `import cast
cast.to(123, 0)`,
			queryLine:      1,
			queryChar:      6,
			expectedNil:    false,
			expectedString: "to(value: T, fallback: R) -> R",
		},
		{
			name: "map.KeyFunc function hover",
			uri:  "file:///test_map_keyfunc_hover.caja",
			input: `import map
type MyStruct struct { key map.KeyFunc }
let s = MyStruct{ key: fn() -> String { return "a" } }
s.key()`,
			queryLine:      3,
			queryChar:      2,
			expectedNil:    false,
			expectedString: "KeyFunc() -> String",
		},
		{
			name:           "Anonymous function parameter hover (LetStatement)",
			uri:            "file:///test_anon_func_param_let.caja",
			input:          `let sum: fn(Number, Number) -> Number = (p, q) => p + q`,
			queryLine:      0,
			queryChar:      41, // hovering over 'p' in '(p, q)'
			expectedNil:    false,
			expectedString: "Number",
		},
		{
			name:           "Anonymous function parameter body hover (LetStatement)",
			uri:            "file:///test_anon_func_body_let.caja",
			input:          `let sum: fn(Number, Number) -> Number = (p, q) => p + q`,
			queryLine:      0,
			queryChar:      50, // hovering over 'p' in 'p + q'
			expectedNil:    false,
			expectedString: "Number",
		},
		{
			name: "Anonymous function parameter hover (CallExpression)",
			uri:  "file:///test_anon_func_param_call.caja",
			input: `let applyOp = fn(op: fn(Number, String) -> Number) -> Number { return op(1, "a") }
applyOp((x, y) => 1)`,
			queryLine:      1,
			queryChar:      12, // hovering over 'y' in '(x, y)'
			expectedNil:    false,
			expectedString: "String",
		},
		{
			name: "Union variant name hover resolves to its struct type",
			uri:  "file:///test_union_variant_hover.caja",
			input: `type Cat struct { name String }
type Dog struct { name String }
union Animal = Cat | Dog`,
			queryLine:      2,
			queryChar:      15, // hovering over 'C' in 'Cat'
			expectedNil:    false,
			expectedString: "Cat",
		},
		{
			name:           "Identifier inside a string interpolation hover",
			uri:            "file:///test_interpolation_hover.caja",
			input:          "let multiplier = 5\nlet msg = \"value is ${multiplier}\"",
			queryLine:      1,
			queryChar:      24, // hovering over 'multiplier' inside "${multiplier}"
			expectedNil:    false,
			expectedString: "Number",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewCajaHandler()
			s := servertest.New(t, h)

			if tt.input != "" {
				s.DidOpen(lsp.DocumentURI(tt.uri), "caja", tt.input)
				_, _ = s.WaitForDiagnostics(context.Background(), lsp.DocumentURI(tt.uri))
			}

			hover, err := s.Hover(lsp.DocumentURI(tt.uri), tt.queryLine, tt.queryChar)
			if err != nil {
				t.Fatalf("Hover returned error: %v", err)
			}

			if tt.expectedNil {
				if hover != nil {
					t.Fatalf("Expected hover response to be nil, got %v", hover)
				}
				return
			}

			if hover == nil {
				t.Fatalf("Expected hover response, got nil")
			}

			if hover.Contents.Markup == nil {
				t.Fatalf("Expected hover.Contents.Markup to be non-nil")
			}

			if !strings.Contains(hover.Contents.Markup.Value, tt.expectedString) {
				t.Errorf("Expected hover content to contain '%s', got %s", tt.expectedString, hover.Contents.Markup.Value)
			}
		})
	}
}

func TestTextDocumentDefinition(t *testing.T) {
	tests := []struct {
		name         string
		uri          string
		input        string
		queryLine    int
		queryChar    int
		expectedNil  bool
		expectedLine int
		expectedCol  int
	}{

		{
			name: "Named Import Definition",
			uri:  "file:///test_named_import_def.caja",
			input: `import { max } from "math"
max(1, 2)`,
			queryLine:    1,
			queryChar:    1,
			expectedNil:  false,
			expectedLine: 0,
			expectedCol:  9,
		},
		{
			name:         "Valid Variable Definition",
			uri:          "file:///test_def_valid.caja",
			input:        "let multiplier = 5 \nmultiplier",
			queryLine:    1,
			queryChar:    3,
			expectedNil:  false,
			expectedLine: 0,
			expectedCol:  4,
		},
		{
			name:         "Parameter in a Default Value",
			uri:          "file:///test_def_default.caja",
			input:        "let add = fn(x: Number, y: Number = x) -> Number { return x + y }",
			queryLine:    0,
			queryChar:    36,
			expectedLine: 0,
			// Where the function starts, as for any use of a parameter.
			expectedCol: 10,
		},
		{
			name:        "Built-in Function",
			uri:         "file:///test_def_builtin.caja",
			input:       "std.math.abs(-5)",
			queryLine:   0,
			queryChar:   9,
			expectedNil: true,
		},
		{
			name:         "Function Call Definition",
			uri:          "file:///test_def_fn.caja",
			input:        "let add = fn(x: Number) -> Number { return x }\nadd(5)",
			queryLine:    1,
			queryChar:    1,
			expectedNil:  false,
			expectedLine: 0,
			expectedCol:  4,
		},
		{
			name:        "Undeclared Variable",
			uri:         "file:///test_def_undeclared.caja",
			input:       "undefined_var",
			queryLine:   0,
			queryChar:   0,
			expectedNil: true,
		},
		{
			name:         "Anonymous Function Parameter Definition",
			uri:          "file:///test_anon_func_def.caja",
			input:        `let sum = (p: Number, q: Number) => p + q`,
			queryLine:    0,
			queryChar:    36, // query over 'p' in 'p + q'
			expectedNil:  false,
			expectedLine: 0,
			expectedCol:  10, // jumps to 'p' in '(p: Number, q: Number)'
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewCajaHandler()
			s := servertest.New(t, h)

			if tt.input != "" {
				s.DidOpen(lsp.DocumentURI(tt.uri), "caja", tt.input)
				_, _ = s.WaitForDiagnostics(context.Background(), lsp.DocumentURI(tt.uri))
			}

			locs, err := s.Definition(lsp.DocumentURI(tt.uri), tt.queryLine, tt.queryChar)
			if err != nil {
				t.Fatalf("Definition returned error: %v", err)
			}

			if tt.expectedNil {
				if locs != nil {
					t.Fatalf("Expected definition response to be nil, got %v", locs)
				}
				return
			}

			if len(locs) == 0 {
				t.Fatalf("Expected definition response, got nil")
			}

			loc := locs[0]

			if loc.URI != lsp.DocumentURI(tt.uri) {
				t.Errorf("Expected URI %s, got %s", tt.uri, loc.URI)
			}

			if loc.Range.Start.Line != tt.expectedLine {
				t.Errorf("Expected definition to start at line %d, got %d", tt.expectedLine, loc.Range.Start.Line)
			}

			if loc.Range.Start.Character != tt.expectedCol {
				t.Errorf("Expected definition to start at col %d, got %d", tt.expectedCol, loc.Range.Start.Character)
			}
		})
	}
}

func TestModuleLSPFeatures(t *testing.T) {
	h := NewCajaHandler()
	s := servertest.New(t, h)

	// Create a temporary directory for our physical workspace
	tempDir := t.TempDir()

	modulePath := filepath.Join(tempDir, "calculus.caja")
	moduleURI := "file://" + modulePath
	moduleText := `let add = fn(x: Number, y: Number) -> Number { return x + y }`

	// Physically write the file because modules.Load reads from disk
	err := os.WriteFile(modulePath, []byte(moduleText), 0644)
	if err != nil {
		t.Fatalf("Failed to write mock module to disk: %v", err)
	}

	// Tell LSP client we opened it
	s.DidOpen(lsp.DocumentURI(moduleURI), "caja", moduleText)
	_, _ = s.WaitForDiagnostics(context.Background(), lsp.DocumentURI(moduleURI))

	mainPath := filepath.Join(tempDir, "main.caja")
	mainURI := "file://" + mainPath
	mainText := `import "./calculus"
calculus.add(1, 2)`

	s.DidOpen(lsp.DocumentURI(mainURI), "caja", mainText)
	_, _ = s.WaitForDiagnostics(context.Background(), lsp.DocumentURI(mainURI))

	// Test Hover on 'add'
	hover, err := s.Hover(lsp.DocumentURI(mainURI), 1, 10) // 'a' in 'add'
	if err != nil {
		t.Fatalf("Hover returned error: %v", err)
	}
	if hover == nil {
		t.Fatalf("Expected hover response, got nil")
	}
	if hover.Contents.Markup == nil || !strings.Contains(hover.Contents.Markup.Value, "add(x: Number, y: Number) -> Number") {
		t.Errorf("Expected hover content to contain 'fn(NUMBER, NUMBER) -> NUMBER', got %v", hover)
	}

	// Test Go to Definition on 'add'
	locs, err := s.Definition(lsp.DocumentURI(mainURI), 1, 10)
	if err != nil {
		t.Fatalf("Definition returned error: %v", err)
	}
	if len(locs) == 0 {
		t.Fatalf("Expected definition response, got none")
	}

	if string(locs[0].URI) != moduleURI {
		t.Errorf("Expected definition URI %s, got %s", moduleURI, locs[0].URI)
	}
	if locs[0].Range.Start.Line != 0 {
		t.Errorf("Expected definition line 0, got %d", locs[0].Range.Start.Line)
	}
}

func TestDiagnosticsAreClearedOnFix(t *testing.T) {
	h := NewCajaHandler()
	s := servertest.New(t, h)

	mainURI := lsp.DocumentURI("file:///main.caja")

	// 1. Open document with an error
	badText := `let x = 5 +` // Missing right operand
	s.DidOpen(mainURI, "caja", badText)
	diags, _ := s.WaitForDiagnostics(context.Background(), mainURI)

	// 2. Fetch diagnostics, there should be an error
	if len(diags) == 0 {
		t.Fatalf("Expected diagnostics for missing argument, got none")
	}

	// 3. Fix the error
	goodText := `let x = 5 + 5`
	s.ClearDiagnostics()

	s.DidChange(mainURI, 2, goodText)
	diags, _ = s.WaitForDiagnostics(context.Background(), mainURI)

	// 4. Fetch diagnostics, it should be EMPTY
	if len(diags) > 0 {
		t.Fatalf("Expected diagnostics to be cleared after fix, but got %v", diags)
	}
}

func TestLowercaseTypeDiagnostic(t *testing.T) {
	h := NewCajaHandler()
	s := servertest.New(t, h)

	mainURI := lsp.DocumentURI("file:///main.caja")

	badText := `type money Number`
	s.DidOpen(mainURI, "caja", badText)
	diags, _ := s.WaitForDiagnostics(context.Background(), mainURI)

	if len(diags) == 0 {
		t.Fatalf("Expected diagnostics for lowercase type, got none")
	}

	expectedMsg := "type name 'money' must start with a capital letter"
	if diags[0].Message != expectedMsg {
		t.Fatalf("Expected message %q, got %q", expectedMsg, diags[0].Message)
	}

	goodText := `type Money Number`
	s.ClearDiagnostics()
	s.DidChange(mainURI, 2, goodText)
	diags, _ = s.WaitForDiagnostics(context.Background(), mainURI)

	if len(diags) > 0 {
		t.Fatalf("Expected diagnostics to be cleared after fix, but got %v", diags)
	}
}

func TestMultipleStatementsOnSameLine(t *testing.T) {
	h := NewCajaHandler()
	s := servertest.New(t, h)

	mainURI := lsp.DocumentURI("file:///main.caja")

	// Open document with missing operator, which creates two statements on the same line
	badText := `let area = calculus.PI 10 * 10`
	s.DidOpen(mainURI, "caja", badText)
	diags, _ := s.WaitForDiagnostics(context.Background(), mainURI)
	if len(diags) == 0 {
		t.Fatalf("Expected syntax error for missing operator, got none")
	}

	foundMissingNewlineErr := false
	for _, diag := range diags {
		if strings.Contains(diag.Message, "newline between statements") {
			foundMissingNewlineErr = true
			break
		}
	}

	if !foundMissingNewlineErr {
		t.Fatalf("Expected 'newline between statements' error, got %v", diags)
	}
}

func TestSignatureHelp(t *testing.T) {
	tests := []struct {
		name          string
		text          string
		line          int
		col           int
		setupFiles    map[string]string
		expectedLabel string
		expectedParam int
		expectNil     bool
	}{
		{
			name:          "Builtin function string.substring second parameter",
			text:          `let x = string.substring("hello", `,
			line:          0,
			col:           34,
			expectedLabel: "substring(str: String, start: Number, end: Number) -> String",
			expectedParam: 1,
		},
		{
			name: "Local function first parameter",
			text: `let myFunc = fn(a: Number, b: String) -> Nil {}
myFunc(`,
			line:          1,
			col:           7,
			expectedLabel: "myFunc(a: Number, b: String) -> Any",
			expectedParam: 0,
		},
		{
			name: "Block without parentheses",
			text: `let sum = fn(items: [Number]) -> Number { return items[0] }
let x = sum { 1 }`,
			line:          1,
			col:           14,
			expectedLabel: "sum(items: [Number]) -> Number",
			expectedParam: 0,
		},
		{
			name: "Default values",
			text: `let greet = fn(name: String, greeting: String = "Hello") -> String { return name }
let x = greet("Ana", `,
			line:          1,
			col:           21,
			expectedLabel: `greet(name: String, greeting: String = "Hello") -> String`,
			expectedParam: 1,
		},
		{
			name: "Default values of a function inside another",
			text: `let f = fn(k: Number) -> Number {
	let g = fn(a: Number, b: Number = k + 1) -> Number { return a }
	return g(1)
}`,
			line:          2,
			col:           10,
			expectedLabel: "g(a: Number, b: Number = (k + 1)) -> Number",
			expectedParam: 0,
		},
		{
			name: "Nested function calls",
			text: `let add = fn(x: Number, y: Number) -> Number { return x + y }
let mult = fn(a: Number, b: Number) -> Number { return a * b }
mult(10, add(5, `,
			line:          2,
			col:           16,
			expectedLabel: "mult(a: Number, b: Number) -> Number",
			expectedParam: 1,
		},
		{
			name: "Module function call",
			setupFiles: map[string]string{
				"math_mod.caja": `let power = fn(base: Number, exp: Number) -> Number { return base }`,
			},
			text: `import "./math_mod"
math_mod.power(2, `,
			line:          1,
			col:           18,
			expectedLabel: "power(base: Number, exp: Number) -> Number",
			expectedParam: 1,
		},
		{
			name:          "Array push function",
			text:          "import array\nlet arr = [1, 2]\narray.push(arr, ",
			line:          2,
			col:           16,
			expectedLabel: "push(arr: [T], item: T) -> [T]",
			expectedParam: 1,
		},
		{
			name:          "cast.to function",
			text:          "import cast\ncast.to(123, ",
			line:          1,
			col:           13,
			expectedLabel: "to(value: T, fallback: R) -> R",
			expectedParam: 1,
		},
		{
			name:          "map.KeyFunc function",
			text:          "import map\ntype MyStruct struct { key map.KeyFunc }\nlet s = MyStruct{ key: fn() -> String { return \"a\" } }\ns.key(",
			line:          3,
			col:           6,
			expectedLabel: "KeyFunc() -> String",
			expectedParam: 0,
		},
		{
			name:      "Outside function call",
			text:      `let x = 10`,
			line:      0,
			col:       10,
			expectNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewCajaHandler()
			s := servertest.New(t, h)

			tempDir := t.TempDir()
			for filename, content := range tt.setupFiles {
				path := filepath.Join(tempDir, filename)
				err := os.WriteFile(path, []byte(content), 0644)
				if err != nil {
					t.Fatalf("Failed to write mock module %s: %v", filename, err)
				}
			}

			uri := "file://" + filepath.Join(tempDir, "test.caja")
			s.DidOpen(lsp.DocumentURI(uri), "caja", tt.text)
			_, _ = s.WaitForDiagnostics(context.Background(), lsp.DocumentURI(uri))

			res, err := s.SignatureHelp(lsp.DocumentURI(uri), tt.line, tt.col)
			if err != nil {
				t.Fatalf("SignatureHelp returned error: %v", err)
			}

			if tt.expectNil {
				if res != nil {
					t.Errorf("Expected nil SignatureHelp, got %+v", res)
				}
				return
			}

			if res == nil {
				t.Fatalf("Expected SignatureHelp, got nil")
			}

			if len(res.Signatures) == 0 {
				t.Fatalf("Expected signatures, got 0")
			}

			sig := res.Signatures[0]
			if sig.Label != tt.expectedLabel {
				t.Errorf("Expected label %q, got %q", tt.expectedLabel, sig.Label)
			}

			if res.ActiveParameter != nil && *res.ActiveParameter != tt.expectedParam {
				t.Errorf("Expected active parameter %d, got %d", tt.expectedParam, *res.ActiveParameter)
			}
		})
	}
}

func TestIncompleteLetStatementDoesNotPanic(t *testing.T) {
	h := NewCajaHandler()
	s := servertest.New(t, h)

	mainURI := lsp.DocumentURI("file:///main.caja")
	// The user opens a valid file
	validText := `let welcomeMessage = "Hello"`
	s.DidOpen(mainURI, "caja", validText)
	_, _ = s.WaitForDiagnostics(context.Background(), mainURI)

	// The user starts typing "let " and stops, which used to panic
	incompleteText := validText + "\nlet "
	s.ClearDiagnostics()
	s.DidChange(mainURI, 2, incompleteText)

	// If the server panics, WaitForDiagnostics will hang or the test will fail
	diags, _ := s.WaitForDiagnostics(context.Background(), mainURI)

	// We should receive a diagnostic for the expected identifier error
	if len(diags) == 0 {
		t.Fatalf("Expected diagnostics for incomplete let statement, got none")
	}
}
func TestCompletion(t *testing.T) {
	tests := []struct {
		name           string
		text           string
		line           int
		col            int
		setupFiles     map[string]string
		expectedLabels []string
		missingLabels  []string
	}{
		{
			name:           "Keywords and Local Variables",
			text:           "let myVar = 10\nmyVar",
			line:           1,
			col:            5,
			expectedLabels: []string{"let", "fn", "async", "await", "unwrap", "union", "is", "myVar"},
			missingLabels:  []string{"otherVar"},
		},
		{
			name:           "Struct Properties",
			text:           "type User struct { age Number name String }\nlet u = User{age: 20, name: \"Alice\"}\nu.",
			line:           2,
			col:            2,
			expectedLabels: []string{"age", "name"},
			missingLabels:  []string{"let", "myVar"},
		},
		{
			name: "Module Exports",
			setupFiles: map[string]string{
				"math_mod.caja": "let add = fn(x: Number, y: Number) -> Number { return x + y }\n",
			},
			text:           "import \"./math_mod\"\nmath_mod.",
			line:           1,
			col:            9,
			expectedLabels: []string{"add"},
		},
		{
			// A wildcard import has no per-name AST nodes, so its members come
			// from the module's symbol table rather than the import statement.
			name:           "Wildcard Import Members Are Offered Bare",
			text:           "import * from array\n",
			line:           1,
			col:            0,
			expectedLabels: []string{"push", "head", "tail", "len"},
		},
		{
			name: "Wildcard Import Of A User Module",
			setupFiles: map[string]string{
				"helpers_mod.caja": "let add = fn(x: Number, y: Number) -> Number { return x + y }\n",
			},
			text:           "import * from \"./helpers_mod\"\n",
			line:           1,
			col:            0,
			expectedLabels: []string{"add"},
		},
		{
			// 'len' is exported by both modules, so accepting it bare would
			// only produce an ambiguity error — it must not be suggested.
			name:           "Ambiguous Wildcard Name Is Not Offered",
			text:           "import * from array\nimport * from string\n",
			line:           2,
			col:            0,
			expectedLabels: []string{"push", "toUpper"},
			missingLabels:  []string{"len", "join"},
		},
		{
			// An import is a local binding, never a re-export, so a facade's
			// completion list must show only what the facade itself declares.
			// Offering 'add' here would suggest a member that the analyzer
			// then rejects as "no exported member 'add'".
			name: "Facade Members Exclude Its Named Imports",
			setupFiles: map[string]string{
				"leaf_mod.caja": "let add = fn(x: Number, y: Number) -> Number { return x + y }\n",
				"facade_mod.caja": "import { add } from \"./leaf_mod\"\n" +
					"let addTwice = fn(x: Number) -> Number { return add(x, x) }\n",
			},
			text:           "import \"./facade_mod\"\nfacade_mod.",
			line:           1,
			col:            11,
			expectedLabels: []string{"addTwice"},
			missingLabels:  []string{"add"},
		},
		{
			// The module-alias half: 'leaf' is bound inside facade_alias_mod
			// via plain declare(), not declareImport(), so it is excluded by
			// its *symbol.ModuleSymbol type rather than by IsImport.
			name: "Facade Members Exclude Its Module Alias",
			setupFiles: map[string]string{
				"leaf_mod.caja": "let add = fn(x: Number, y: Number) -> Number { return x + y }\n",
				"facade_alias_mod.caja": "import \"./leaf_mod\" as leaf\n" +
					"let addTwice = fn(x: Number) -> Number { return leaf.add(x, x) }\n",
			},
			text:           "import \"./facade_alias_mod\"\nfacade_alias_mod.",
			line:           1,
			col:            17,
			expectedLabels: []string{"addTwice"},
			missingLabels:  []string{"leaf", "add"},
		},
		{
			// A wildcard binds exactly the exporter's export set, so it must
			// not launder the facade's imports into the bare namespace either.
			name: "Wildcard Of A Facade Excludes Its Imports",
			setupFiles: map[string]string{
				"leaf_mod.caja": "let add = fn(x: Number, y: Number) -> Number { return x + y }\n",
				"facade_mod.caja": "import { add } from \"./leaf_mod\"\n" +
					"let addTwice = fn(x: Number) -> Number { return add(x, x) }\n",
			},
			text:           "import * from \"./facade_mod\"\n",
			line:           1,
			col:            0,
			expectedLabels: []string{"addTwice"},
			missingLabels:  []string{"add"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewCajaHandler()
			s := servertest.New(t, h)

			tempDir := t.TempDir()
			for filename, content := range tt.setupFiles {
				path := filepath.Join(tempDir, filename)
				err := os.WriteFile(path, []byte(content), 0644)
				if err != nil {
					t.Fatalf("Failed to write mock module %s: %v", filename, err)
				}
			}

			uri := "file://" + filepath.Join(tempDir, "test.caja")
			s.DidOpen(lsp.DocumentURI(uri), "caja", tt.text)
			_, _ = s.WaitForDiagnostics(context.Background(), lsp.DocumentURI(uri))

			time.Sleep(200 * time.Millisecond)

			res, err := h.Completion(context.Background(), &lsp.CompletionParams{
				TextDocumentPositionParams: lsp.TextDocumentPositionParams{
					TextDocument: lsp.TextDocumentIdentifier{URI: lsp.DocumentURI(uri)},
					Position:     lsp.Position{Line: tt.line, Character: tt.col},
				},
			})

			if err != nil {
				t.Fatalf("Completion returned error: %v", err)
			}

			if res == nil {
				t.Fatalf("Expected CompletionList, got nil")
			}

			labels := make(map[string]bool)
			for _, item := range res.Items {
				labels[item.Label] = true
			}

			for _, expected := range tt.expectedLabels {
				if !labels[expected] {
					t.Errorf("Expected completion item %q, but it was missing", expected)
				}
			}

			for _, missing := range tt.missingLabels {
				if labels[missing] {
					t.Errorf("Did not expect completion item %q, but it was present", missing)
				}
			}
		})
	}
}
