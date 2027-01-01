package conformance

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"caja-cli/internal/script"
)

// TestQuotesAPI runs the API in programs/lib, which uses the same prices as
// price_quotes.caja.
func TestQuotesAPI(t *testing.T) {
	folder := t.TempDir()
	lib := os.DirFS(filepath.Join("programs", helperDir))
	if err := os.CopyFS(folder, lib); err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(filepath.Join(folder, "quotes_api.caja"))
	if err != nil {
		t.Fatal(err)
	}
	s := start(t, folder, string(source))
	const key, secret = "X-Api-Key", "secret"
	s.expect("GET", "/health", 401, `{"error":"missing X-Api-Key"}`)
	s.expect("GET", "/health", 401, `{"error":"wrong X-Api-Key"}`, key, "guess")
	s.expect("GET", "/health", 200, `{"ok":true}`, key, secret)
	s.expect("GET", "/products/mug", 200, `{"name":"Mug","price":12.5,"sku":"MUG","taxFree":false}`, key, secret)
	s.expect("GET", "/products/cup", 404, `{"error":"no product CUP"}`, key, secret)

	for body, want := range map[string]string{
		`{"state":"NY","lines":[{"sku":"MUG","quantity":10}]}`: `200 {"couponDiscount":0,"lines":[{"discount":6.25,"product":{"name":"Mug","price":12.5,"sku":"MUG","taxFree":false},"quantity":10,"total":118.75}],"shipping":0,"subtotal":118.75,"tax":10.54,"tierDiscount":0,"total":129.29}`,
		`{"state":"NY","lines":[{"sku":"CUP"},{"sku":"MUG"}]}`: `422 {"errors":["no product 'CUP'","quantity of MUG must be more than 0"]}`,
		`{"state":"TX","lines":[{"sku":"MUG","quantity":10}]}`: `422 {"errors":["no tax rate for 'TX'"]}`,
		`{"state":`: `400 {"error":"the body must be a JSON object"}`,
		`[]`:        `400 {"error":"the body must be a JSON object"}`,
		`{}`:        `422 {"errors":["no tax rate for ''"]}`,
	} {
		request, err := http.NewRequest("POST", "http://"+s.address+"/quotes", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set(key, secret)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%d %s", response.StatusCode, answer); got != want {
			t.Errorf("%s gives\n%s\nwant\n%s", body, got, want)
		}
	}
}

// TestRefusedPrograms checks what the compiler must not let through.
func TestRefusedPrograms(t *testing.T) {
	const types = "type A struct { n Number }\ntype B struct { s String }\nunion E = A | B\ndefine P constraints Number with: fn(n: Number) -> Boolean { return n > 0 }\ndefine T constraints String with: fn(s: String) -> Boolean { return s != \"\" }\nlet yes = true\n"
	for name, test := range map[string]struct{ source, want string }{
		"early return of another type":      {"let f = fn(n: Number) -> Number {\n\tif (n == 0) { return \"zero\" }\n\treturn n\n}", "[Line 8, Column 16] type error: function declared to return Number, but body returns String"},
		"early return of nil":               {"let f = fn(n: Number) -> A {\n\tif (n == 0) { return nil }\n\treturn A{n: 1}\n}", "[Line 8, Column 16] type error: function declared to return A, but body returns Nil"},
		"early return of nothing":           {"let f = fn(n: Number) -> Number {\n\tif (n == 0) { return }\n\treturn n\n}", "[Line 8, Column 16] type error: function declared to return Number, but this returns nothing"},
		"a value for nothing":               {"let f = fn(n: Number) -> Nothing {\n\tif (n == 0) { return 5 }\n}", "[Line 8, Column 16] type error: function declared to return Nothing, but body returns Number"},
		"return in a lambda":                {"let f = fn(g: fn(Number) -> Number) -> Number { return g(1) }\nlet x = f(n => {\n\tif (n == 1) { return \"x\" }\n\treturn 1\n})", "[Line 9, Column 16] type error: function declared to return Number, but body returns String"},
		"nil in a variable":                 {"let a: A = nil", "[Line 7, Column 1] type error: cannot assign Nil to A"},
		"branches of different types":       {"let n = if (yes) { 1 } else { \"x\" }", "[Line 7, Column 9] type error: the branches of this 'if' have different types, Number and String"},
		"a branch that can be nil":          {"let n: A = if (yes) { A{n: 1} } else { nil }", "[Line 7, Column 1] type error: cannot assign A? to A"},
		"if without else":                   {"let n = if (yes) { 1 }", "[Line 7, Column 9] semantic error: an 'if' used as a value needs an 'else'"},
		"a branch without a value":          {"let n = if (yes) { let y = 1 } else { 2 }", "[Line 7, Column 18] semantic error: a branch of an 'if' used as a value must end with that value"},
		"branches that return":              {"let f = fn() -> Number {\n\tlet n = if (yes) { return 1 } else { return 2 }\n\treturn n\n}", "semantic error: this 'if' has no value, because both of its branches return"},
		"variants without a union":          {"let x = [A{n: 1}, B{s: \"\"}]", "type error: array elements must have the same type, expected A, got B"},
		"something else than a variant":     {"let x: [E] = [A{n: 1}, 5]", "type error: array elements must have the same type, expected A, got Number"},
		"a date with a number":              {"let x = '2026-01-01' < 5", "type error: operator '<' requires two Numbers, two Strings or two Dates, got Date and Number"},
		"and with or":                       {"let x = yes or yes and false", "[Line 7, Column 20] syntax error: 'or' and 'and' can't be mixed without parentheses. Write '(yes or yes) and false' or 'yes or (yes and false)'"},
		"values of any type in order":       {"let f = fn<V>(a: V, b: V) -> Boolean { return a < b }", "[Line 7, Column 49] type error: operator '<' can't compare values of type V, because it can stand for a type without an order. Suggestion: add a parameter that compares them, such as 'comesBefore: fn(V, V) -> Boolean'"},
		"subtracting values of any type":    {"let f = fn<V>(a: V, b: V) -> V { return a - b }", "[Line 7, Column 43] type error: operator '-' can't be used with values of type V, because it can stand for any type. Suggestion: add a parameter that combines them, such as 'combine: fn(V, V) -> V'"},
		"adding values of any type":         {"let f = fn<V>(a: V, b: V) -> V { return a + b }", "type error: operator '+' can't be used with values of type V"},
		"a number times any type":           {"let f = fn<V>(a: V) -> Number { return 2 * a }", "type error: operator '*' can't be used with values of type V"},
		"any type divided":                  {"let f = fn<V>(a: V) -> Number { return a / 2 }", "type error: operator '/' can't be used with values of type V"},
		"the rest of any type":              {"let f = fn<V>(a: [V]) -> Number { return a[0] % 2 }", "type error: operator '%' can't be used with values of type V"},
		"a power of any type":               {"let f = fn<V>(a: V) -> Number { return a ^ 2 }", "type error: operator '^' can't be used with values of type V"},
		"a text and any type":               {"let f = fn<V>(a: V) -> String { return \"is \" + a }", "type error: operator '+' can't be used with values of type V, because it can stand for any type. Suggestion: put the value into the text, as in \"${value}\""},
		"any type as a condition":           {"let f = fn<V>(a: V) -> Boolean { return a and true }", "type error: operator 'and' requires two Booleans, got V and Boolean"},
		"any type in an if":                 {"let f = fn<V>(a: V) -> Number { return if (a) { 1 } else { 2 } }", "type error: condition must be a Boolean, got a type parameter"},
		"any type in xor":                   {"let f = fn<V>(a: V) -> Boolean { return a xor true }", "type error: operator 'xor' requires two Booleans, got V and Boolean"},
		"any type as an index":              {"let f = fn<V>(a: V) -> Number { return [1, 2][a] }", "type error: array index expected Number, got a type parameter"},
		"an index of any type":              {"let f = fn<V>(a: V) -> Number { return a[0] }", "type error: index operator not supported for a type parameter"},
		"any type as a key":                 {"let f = fn<V>(a: V) -> map[String]Number { return {a: 1} }", "semantic error: map key must be String, Number"},
		"any type for a Number":             {"let f = fn<V>(a: V) -> Number { return a }", "type error: function declared to return Number, but body returns V"},
		"a Number for any type":             {"let f = fn<V>(a: V) -> V { return 1 }", "type error: function declared to return V, but body returns Number"},
		"any type in a variable":            {"let f = fn<V>(a: V) -> Number {\n\tlet n: Number = a\n\treturn n\n}", "[Line 8, Column 2] type error: cannot assign V to Number"},
		"any type as an argument":           {"let f = fn<V>(a: V, g: fn(Number) -> Number) -> Number { return g(a) }", "type error: argument 1 expected Number, got V"},
		"any type in a field":               {"let f = fn<V>(a: V) -> A { return A { n: a } }", "type error: field 'n' expects Number, got V"},
		"a list of any type":                {"let f = fn<V>(a: V) -> [Number] { return [a] }", "type error: function declared to return [Number], but body returns [V]"},
		"another value than any type":       {"let f = fn<V>(a: V) -> Boolean { return a == 1 }", "type error: cannot compare a type parameter and Number using '=='"},
		"a function that takes any type":    {"let f = fn<V>(g: fn(V) -> V) -> fn(Number) -> Number { return g }", "type error: function declared to return fn(Number) -> Number, but body returns fn(V) -> V"},
		"any type that can be nil":          {"let f = fn<V>(a: V?) -> V { return a }", "type error: function declared to return V, but body returns V?"},
		"any type can be nil":               {"let f = fn<V>(a: V) -> V {\n\tlet b: V? = nil\n\tb = a\n\treturn b\n}", "type error: function declared to return V, but body returns V?"},
		"a generic argument":                {"let same = fn<V>(a: V) -> V { return a }\nlet apply = fn<V, W>(a: V, h: fn(V) -> W) -> W { return h(a) }\nlet c: String = apply(1, same)", "type error: cannot assign Number to String"},
		"a nested generic argument":         {"let same = fn<V>(a: V) -> V { return a }\nlet apply = fn<V, W>(a: V, h: fn(V) -> W) -> W { return h(a) }\nlet twice = fn<V>(h: fn(V) -> V) -> fn(V) -> V { return h }\nlet c: String = apply(1, twice(same))", "type error: cannot assign Number to String"},
		"an unknown type parameter":         {"let none = fn<V>() -> [V] { return [] }\nlet c = none()", "type error: nothing says what V stands for in this call of 'none'. Suggestion: write the type, as in none::<V>(...), with a type like Number for V"},
		"an unknown type of a function":     {"let same = fn<V>(a: V) -> V { return a }\nlet twice = fn<V>(h: fn(V) -> V) -> fn(V) -> V { return h }\nlet c = twice(same)", "nothing says what V stands for in this call of 'twice'"},
		"an unknown type of an empty list":  {"let rest = fn<V>(items: [V]) -> [V] { return items }\nlet c = rest([])", "nothing says what V stands for in this call of 'rest'"},
		"an item of any type in order":      {"let f = fn<V>(items: [V]) -> Boolean { return 1 >= items[0] }", "type error: operator '>=' can't compare values of type V"},
		"a field of any type in order":      {"type Box<V> struct { value V }\nlet f = fn<V>(a: Box<V>, b: Box<V>) -> Boolean { return a.value <= b.value }", "type error: operator '<=' can't compare values of type V"},
		"a text with a number":              {"let x = \"10\" >= 9", "[Line 7, Column 14] type error: operator '>=' requires two Numbers, two Strings or two Dates, got String and Number"},
		"a number with a text":              {"let x = 9 < \"10\"", "type error: operator '<' requires two Numbers, two Strings or two Dates, got Number and String"},
		"a text with a date":                {"let x = \"2026-01-01\" > '2026-01-01'", "type error: operator '>' requires two Numbers, two Strings or two Dates, got String and Date"},
		"a text with nil":                   {"let f = fn(s: String?) -> Boolean { return s < \"a\" }", "type error: operator '<' requires a value that can't be nil, got String?"},
		"a constrained text with a number":  {"let f = fn(t: T) -> Boolean { return t <= 1 }", "type error: operator '<=' requires two Numbers, two Strings or two Dates, got String and Number"},
		"two Booleans in order":             {"let x = yes < false", "type error: operator '<' requires two Numbers, two Strings or two Dates, got Boolean and Boolean"},
		"members of an enum in order":       {"enum Level { Low = \"low\", High = \"high\" }\nlet x = Level.Low < Level.High", "[Line 8, Column 19] type error: operator '<' can't compare values of the enum Level, because its members have no order"},
		"a member of an enum with a text":   {"enum Level { Low = \"low\" }\nlet x = \"a\" < Level.Low", "type error: operator '<' can't compare values of the enum Level, because its members have no order"},
		"nil that isn't checked":            {"let f = fn(a: A?) -> Number { return a.n }", "property access on nullable type requires safe navigation operator '?.' (property: n). Suggestion: check it first, as in 'if (a != nil)'"},
		"the wrong branch":                  {"let f = fn(a: A?) -> Number {\n\tif (a == nil) { return a.n }\n\treturn 1\n}", "[Line 8, Column 26] semantic error: property access on nullable type"},
		"after a check that goes on":        {"let f = fn(a: A?) -> Number {\n\tif (a != nil) { let b = a.n }\n\treturn a.n\n}", "[Line 9, Column 10] semantic error: property access on nullable type"},
		"a check that proves nothing":       {"let f = fn(a: A?, b: Boolean) -> Number {\n\tif (a != nil or b) { return a.n }\n\treturn 1\n}", "property access on nullable type"},
		"nil after the check":               {"let f = fn(a: A?) -> Number {\n\tlet b = a\n\tif (b == nil) { return 0 }\n\tb = nil\n\treturn b.n\n}", "[Line 11, Column 10] semantic error: property access on nullable type"},
		"nil in one branch":                 {"let f = fn(a: A?, c: Boolean) -> Number {\n\tlet b = a\n\tif (b == nil) { return 0 }\n\tif (c) { b = a }\n\treturn b.n\n}", "[Line 11, Column 10] semantic error: property access on nullable type"},
		"nil from the condition":            {"let f = fn(a: A?) -> Number {\n\tlet b = a\n\tif (b != nil and (if (yes2) {\n\t\tb = nil\n\t\ttrue\n\t} else { false })) { return b.n }\n\treturn 1\n}\nconst yes2 = true", "property access on nullable type"},
		"an active variable runs later":     {"let a: A? = nil\nif (a != nil) {\n\tlet active one = 1\n\tlet active two = (react one) + a.n\n}", "[Line 10, Column 34] semantic error: property access on nullable type"},
		"a checked field":                   {"type H struct { a A? }\nlet f = fn(h: H) -> Number {\n\tif (h.a != nil) { return h.a.n }\n\treturn 1\n}", "Suggestion: copy it into a variable and check that first"},
		"nil for a Number":                  {"let f = fn(n: Number?) -> Number { return n }", "type error: function declared to return Number, but body returns Number?"},
		"adding nil":                        {"let f = fn(n: Number?) -> Number { return n + 1 }", "type error: operator '+' requires a value that can't be nil, got Number?"},
		"an index of nil":                   {"let f = fn(n: [Number]?) -> Number { return n[0] }", "type error: an index requires a value that can't be nil, got [Number]?"},
		"an index after ?.":                 {"type H struct { l [Number] }\nlet f = fn(h: H?) -> Number { return h?.l[0] }", "but body returns Number?"},
		"calling nil":                       {"let f = fn(g: (fn() -> Number)?) -> Number { return g() }", "type error: a call requires a value that can't be nil, got (fn() -> Number)?"},
		"nil as a key":                      {"let m: map[String?]Number = {}", "syntax error: the key of a map cannot be nil"},
		"a Number for a constraint":         {"let f = fn(p: P) -> P { return p + 1 }", "type error: function declared to return P, but body returns Number"},
		"a Number in a constrained list":    {"let f = fn(l: [P]) -> [P] {\n\tlet m = l\n\tm[0] = -5\n\treturn m\n}", "type error: cannot assign Number to array of P"},
		"constraints of other types":        {"let f = fn(p: P, t: T) -> Boolean { return p == t }", "type error: cannot compare Number and String using '=='"},
		"a function that takes less":        {"let f: fn(Number) -> Number = fn(p: P) -> Number { return p }", "type error: cannot assign fn(p: P) -> Number to fn(Number) -> Number"},
		"a function that takes no nil":      {"let f: fn(A?) -> Number = fn(a: A) -> Number { return a.n }", "type error: cannot assign fn(a: A) -> Number to fn(A?) -> Number"},
		"a function that takes one variant": {"let f: fn(E) -> Number = fn(a: A) -> Number { return a.n }", "type error: cannot assign fn(a: A) -> Number to fn(E) -> Number"},
		"a function that isn't checked":     {"let f: fn(Number) -> P? = fn(n: Number) -> Number { return n }", "type error: cannot assign fn(n: Number) -> Number to fn(Number) -> P?"},
		"changing a parameter":              {"let f = fn(a: A) -> A {\n\ta.n = 5\n\treturn a\n}", "[Line 8, Column 6] semantic error: cannot change the parameter 'a'. Suggestion: return a new value, or change a copy: let copy = a"},
		"a default of another type":         {"let f = fn(n: Number = \"x\") -> Number { return n }", "[Line 7, Column 24] type error: parameter 'n' is of type Number, but its default value is String"},
		"a default for any type":            {"let f = fn<T>(a: [T], b: T = 1) -> T { return b }", "type error: parameter 'b' is of type T, but its default value is Number"},
		"a default before a required one":   {"let f = fn(a: Number = 1, b: Number) -> Number { return b }", "[Line 7, Column 27] semantic error: parameter 'b' needs a default value too, because 'a' before it has one"},
		"a default with a later parameter":  {"let f = fn(a: Number = b, b: Number = 1) -> Number { return a }", "undeclared variable 'b'"},
		"a default with its own function":   {"let f = fn(a: Number = f()) -> Number { return a }", "undeclared variable 'f'"},
		"a default with a variable":         {"let n = 1\nlet f = fn(a: Number = n) -> Number { return a }", "pure functions cannot capture global/module variable 'n'"},
		"a default without a name":          {"let f = [fn(a: Number = 1) -> Number { return a }]", "[Line 7, Column 13] semantic error: parameter 'a' can't have a default value, because only calls to a function declared with 'let' or 'const' can leave it out"},
		"a missing required argument":       {"let f = fn(a: Number, b: Number = 1) -> Number { return a }\nlet x = f(b: 2)", "arity error: missing argument for parameter 'a'"},
		"more arguments than parameters":    {"let f = fn(a: Number, b: Number = 1) -> Number { return a }\nlet x = f(1, 2, 3)", "arity error: expected 1 to 2 arguments, got 3"},
		"a default of a copy":               {"let f = fn(a: Number = 1) -> Number { return a }\nlet g = f\nlet x = g()", "[Line 9, Column 10] arity error: expected 1 arguments, got 0"},
		"a default in a parameter":          {"let f = fn(a: Number = 1) -> Number { return a }\nlet g = fn(h: fn(Number) -> Number) -> Number { return h() }\nlet x = g(f)", "[Line 8, Column 57] arity error: expected 1 arguments, got 0"},
		"the shape of a parameter":          {"let f = fn(n: Number) -> Number {\n\tlet s = ::n\n\treturn n\n}", "[Line 8, Column 12] semantic error: 'n' is a parameter, and only a declared type or function has a shape"},
		"the shape of a type parameter":     {"let f = fn<T>(n: T) -> T {\n\tlet s = ::T\n\treturn n\n}", "[Line 8, Column 12] semantic error: 'T' is a type parameter, so its shape isn't known here. Suggestion: take the shape as a parameter, of type reflection.Shape<T>"},
		"the shape of a variable":           {"let s = ::yes", "[Line 7, Column 11] semantic error: 'yes' is a variable, and only a declared type or function has a shape"},
		"the shape of a copy":               {"let f = fn(a: Number) -> Number { return a }\nlet g = f\nlet s = ::g", "[Line 9, Column 11] semantic error: 'g' is a variable that holds a function, which has no shape. Suggestion: use the name that the function was declared with"},
		"the shape of a lambda":             {"let s = ::fn(a: Number) -> Number { return a }", "[Line 7, Column 11] syntax error: a function without a name has no shape. Suggestion: declare it with 'const', and use that name after '::'"},
		"the shape of a value":              {"let s = ::5", "[Line 7, Column 11] syntax error: expected the name of a type or function after '::'"},
		"the shape of nothing known":        {"let s = ::Missing", "[Line 7, Column 11] semantic error: 'Missing' isn't a declared type or function"},
		"the shape of nothing":              {"let s = ::Nothing", "[Line 7, Column 11] semantic error: 'Nothing' has no shape, because it has no values"},
		"a part of a shape":                 {"let f = fn(a: Number) -> Number { return a }\nlet s = ::f.name", "[Line 8, Column 13] semantic error: 'f' isn't a module. Suggestion: read a part of a shape with parentheses, as in (::f).name"},
		"the shape of a generic function":   {"let f = fn<T>(n: T) -> T { return n }\nlet s = ::f", "[Line 8, Column 11] type error: 'f' needs 1 type argument(s), got 0. Suggestion: write them as in ::f::<Number>"},
		"types that a shape doesn't take":   {"let s = ::A::<Number>", "[Line 7, Column 11] type error: 'A' takes no type arguments, got 1"},
		"a variable of the module":          {"let f = fn() -> Boolean { return yes }", "semantic error: pure functions cannot capture global/module variable 'yes'. Suggestion: declare it with 'const', or pass it as a parameter"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := refusal(t, map[string]string{"main.caja": types + test.source}); !strings.Contains(got, test.want) {
				t.Errorf("got\n%s\nwant\n%s", got, test.want)
			}
		})
	}
}

// TestRefusedShapes checks what needs imports, which come first in a file.
func TestRefusedShapes(t *testing.T) {
	const start = "import \"reflection\"\nimport \"math\"\nimport \"./shop\"\ntype A struct { n Number }\ntype B struct { n Number }\nconst f = fn(a: A) -> Number { return a.n }\n"
	for name, test := range map[string]struct{ source, want string }{
		"a built-in function":       {"let s = ::math.abs", "[Line 7, Column 16] semantic error: 'math.abs' is built in, and only functions written in Caja have a shape"},
		"a module":                  {"let s = ::shop", "semantic error: 'shop' is a module, which has no shape. Suggestion: name something in it, as in ::shop.name"},
		"a private function":        {"let s = ::shop.secret", "semantic error: 'shop.secret' is private in its module"},
		"something missing":         {"let s = ::shop.missing", "semantic error: 'shop.missing' isn't a declared type or function"},
		"a function's other result": {"let g = fn(s: reflection.FunctionShape<Boolean>) -> Number { return 1 }\nlet x = g(::f)", "type error: argument 1 expected reflection.FunctionShape<Boolean>, got reflection.FunctionShape<Number>"},
		"the shape of another type": {"let g = fn(s: reflection.Shape<A>) -> Number { return 1 }\nlet x = g(::B)", "type error: argument 1 expected reflection.Shape<A>, got reflection.Shape<B>"},
		"a value of another type":   {"let g = fn<T>(s: reflection.Shape<T>, value: T) -> T { return value }\nlet x = g(::A, B { n: 1 })", "type inference error: conflicting types for T: A and B"},
		"reading a function":        {"type Button struct { press fn(Number) -> Number }\ntype Panel struct { buttons [Button] }\nlet x = (::Panel).read(\"\")", "type error: 'Panel' can't be read from JSON, because 'buttons[].press' is a function"},
		"calling with a function":   {"let g = fn(n: Number, by: fn(Number) -> Number) -> Number { return by(n) }\nlet x = (::g).call(\"\")", "type error: 'g' can't be called with JSON, because 'by' is a function"},
		"reading into another type": {"let x: B? = (::A).read(\"\").value", "type error: cannot assign A? to B?"},
		"a reading that can be nil": {"let x = (::A).read(\"\").value\nlet y = x.n", "property access on nullable type requires safe navigation"},
		"the same name in a module": {"let x = shop.show(A { n: 1 })", "type error: argument 1 expected A, got A"},
		"a program's own Shape":     {"type Shape<T> struct { name String }\nlet g = fn(s: Shape<A>) -> Number { return 1 }\nlet x = g(::A)", "type error: argument 1 expected Shape<A>, got reflection.Shape<A>"},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"main.caja": start + test.source, "shop.caja": "type A struct { n Number }\nconst show = fn(a: A) -> Number { return a.n }\nprivate const secret = fn() -> Number { return 1 }\n"}
			if got := refusal(t, files); !strings.Contains(got, test.want) {
				t.Errorf("got\n%s\nwant\n%s", got, test.want)
			}
		})
	}
}

// TestErrorsInModules checks that an error names the file it is in, and that
// none is shown that it only causes.
func TestErrorsInModules(t *testing.T) {
	const main = "import \"./shop\"\nlet p = shop.Product { price: 1 }\nlet q = shop.double(2)\n"
	for name, test := range map[string]struct{ module, want string }{
		"syntax": {"let x = 1\nlet y = [1, 2\n", "shop.caja, Line 3, Column 1] "},
		"types":  {"let double = fn(n: Number) -> Number {\n\treturn \"x\"\n}\n", "shop.caja, Line 2, Column 2] type error: function declared to return Number, but body returns String\n"},
	} {
		t.Run(name, func(t *testing.T) {
			got := refusal(t, map[string]string{"main.caja": main, "shop.caja": test.module})
			if !strings.Contains(got, test.want) || strings.Contains(got, "undefined struct") || strings.Contains(got, "undeclared") {
				t.Errorf("got\n%s\nwant only\n%s", got, test.want)
			}
		})
	}
}

// refusal returns what the compiler shows for a program that has errors.
func refusal(t *testing.T, files map[string]string) string {
	t.Helper()
	folder := t.TempDir()
	for name, source := range files {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	shown, err := os.Create(filepath.Join(folder, "shown"))
	if err != nil {
		t.Fatal(err)
	}
	defer shown.Close()
	// The errors go to standard output.
	stdout := os.Stdout
	os.Stdout = shown
	_, _, _, err = script.ParseWithDir(files["main.caja"], folder, filepath.Join(folder, "main.caja"))
	os.Stdout = stdout
	if err == nil {
		t.Error("the compiler accepts it")
	}
	text, err := os.ReadFile(shown.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}
