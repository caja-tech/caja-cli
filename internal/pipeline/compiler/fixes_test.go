package compiler_test

import (
	"caja-cli/internal/pipeline/compiler"
	"caja-cli/internal/script"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The tests in this file reproduce the bugs described in fixes/.

func expectOutput(t *testing.T, source, want string) {
	t.Helper()
	got := runCajaSource(t, source)
	if strings.TrimSpace(got) != strings.TrimSpace(want) {
		t.Errorf("got:\n%s\nwant:\n%s\nsource:\n%s", got, want, source)
	}
}

// expectFailure checks that a program fails, while it is compiled or when it
// runs, with an error that contains want.
func expectFailure(t *testing.T, source, want string) {
	t.Helper()
	dir := t.TempDir()
	program, _, a, err := script.ParseWithDir(source, dir, filepath.Join(dir, "main.caja"))
	if err != nil {
		t.Fatalf("failed to parse script: %v", err)
	}
	var stderr strings.Builder
	goCode, err := compiler.Transpile(program, a, compiler.TranspileOptions{})
	if err == nil {
		err = compiler.Run(goCode, nil, nil, &stderr, &stderr)
	}
	if err == nil || !strings.Contains(err.Error()+stderr.String(), want) {
		t.Errorf("got %v, want %q\n%s\nsource:\n%s", err, want, stderr.String(), source)
	}
}

// BUG-1. The order used to change from build to build, so one run proves
// little: each literal here has six parts, which leaves a 1 in 518,400 chance
// of passing by accident.
func TestLiteralsAreEvaluatedInSourceOrder(t *testing.T) {
	expectOutput(t, `import "log"
type Point struct {
	a Number
	b Number
	c Number
	d Number
	e Number
	f Number
}
let show = fn(n: Number) -> Number {
	log.info("step", n)
	return n
}
let point = Point { f: show(1), b: show(2), e: show(3),
	a: show(4), d: show(5), c: show(6) }
let names = {show(17): show(18), show(13): show(14),
	show(15): show(16)}
log.info("done", point.a + names[13])
`, `[INFO] step 1
[INFO] step 2
[INFO] step 3
[INFO] step 4
[INFO] step 5
[INFO] step 6
[INFO] step 17
[INFO] step 18
[INFO] step 13
[INFO] step 14
[INFO] step 15
[INFO] step 16
[INFO] done 18
`)
}

// BUG-2.
func TestMoveLeavesOtherOwnersAlone(t *testing.T) {
	expectOutput(t, `import "log"
import "array"
type Box struct {
	items [Number]
}
let box = Box { items: [1, 2] }
log.info("pushed", array.push(move box.items, 3))
log.info("box", box.items)
log.info("popped", array.pop(move box.items))
log.info("box", box.items)
let lists = [[1], [2]]
let first = move lists[0]
first[0] = 9
log.info("first", first)
log.info("lists", lists)
let a = [1, 2]
let b = a
log.info("pushed", array.push(move b, 3))
log.info("a", a)
let c = a
log.info("popped", array.pop(move c))
log.info("a", a)
`, `[INFO] pushed [1, 2, 3]
[INFO] box [1, 2]
[INFO] popped [1]
[INFO] box [1, 2]
[INFO] first [9]
[INFO] lists [[1], [2]]
[INFO] pushed [1, 2, 3]
[INFO] a [1, 2]
[INFO] popped [1]
[INFO] a [1, 2]
`)
}

// BUG-3.
func TestSafeWritesToNilDoNothing(t *testing.T) {
	expectOutput(t, `import "log"
type Node struct {
	value Number
	next Node?
	tags [String]
}
let show = fn(n: Number) -> Number {
	log.info("evaluated", n)
	return n
}
let none: Node? = nil
none?.value = show(1)
none?.next?.value = show(2)
none?.next?.next?.value = show(3)
none?.tags[0] = "x"
log.info("none", none == nil)

let node: Node? = Node { value: 1, next: Node { value: 2, next: nil, tags: ["a"] }, tags: ["b"] }
let before = node
node?.value = show(10)
node?.next?.value = show(20)
node?.next?.next?.value = show(30)
node?.next?.tags[0] = "c"
log.info("value", node?.value)
log.info("next", node?.next?.value)
log.info("tags", node?.next?.tags)
log.info("before", before?.value)
log.info("before", before?.next?.value)
log.info("before", before?.next?.tags)
`, `[INFO] none true
[INFO] evaluated 10
[INFO] evaluated 20
[INFO] value 10
[INFO] next 20
[INFO] tags [c]
[INFO] before 1
[INFO] before 2
[INFO] before [a]
`)
}

const people = `import "log"
import "array"
type Person struct {
	age Number
}
define Adult constraints Person with: fn(p: Person) -> Boolean { return p.age >= 18 }
define Positive constraints Number with: fn(n: Number) -> Boolean { return n > 0 }
type Team struct {
	lead Adult?
}
let ana = Person { age: 20 }
let bob = Person { age: 10 }
`

// BUG-4.
func TestConstraintsAreCheckedEverywhere(t *testing.T) {
	expectOutput(t, people+`
let isAdult = fn(a: Adult?) -> Boolean { return a != nil }
log.info("argument", [isAdult(ana), isAdult(bob), isAdult(nil)])
let named = fn(p: Person, a: Adult?) -> Boolean { return a != nil }
log.info("named", [named(p: bob, a: ana), named(p: ana, a: bob)])
log.info("dot call", [bob.named(ana), ana.named(bob)])
let check = fn(p: Person) -> Adult? { return p }
log.info("result", [check(ana), check(bob)])
log.info("result", check(ana)?.age)
log.info("result", check(bob)?.age)
let last = fn(n: Number, a: Adult?, p: Person) -> Boolean {
	if (n == 0) {
		return a != nil
	}
	return last(n - 1, p, p)
}
log.info("tail call", [last(0, ana, bob), last(1, ana, bob)])
let team = Team { lead: bob }
log.info("field", team.lead)
team.lead = ana
log.info("field", team.lead)
let list: [Adult?] = [ana, bob]
log.info("elements", list)
list[0] = bob
log.info("elements", list)
log.info("pushed", array.push(array.push(list, ana), bob))
let lists: [[Adult?]] = [[ana, bob], [bob]]
log.info("nested", lists)
let someone: Adult? = ana
someone = bob
log.info("assigned", someone)
let count: Positive? = 5
let debt: Positive? = -5
log.info("numbers", [count, debt])
let counts: [Positive?] = [1, -1]
log.info("numbers", counts)
`, `[INFO] argument [true, false, false]
[INFO] named [true, false]
[INFO] dot call [true, false]
[INFO] result [Person { Age: 20 }, nil]
[INFO] result 20
[INFO] result nil
[INFO] tail call [true, false]
[INFO] field nil
[INFO] field Person { Age: 20 }
[INFO] elements [Person { Age: 20 }, nil]
[INFO] elements [nil, nil]
[INFO] pushed [nil, nil, Person { Age: 20 }, nil]
[INFO] nested [[Person { Age: 20 }, nil], [nil]]
[INFO] assigned nil
[INFO] numbers [5, nil]
[INFO] numbers [1, nil]
`)
}

// BUG-4. An accepted value is still a copy of the original.
func TestConstrainedValuesAreCopies(t *testing.T) {
	expectOutput(t, people+`
let adult: Adult? = ana
ana.age = 1
log.info("adult", adult?.age)
let back = fn(a: Adult) -> Person { return a }
let person = adult ?> back
person?.age = 2
log.info("adult", adult?.age)
`, `[INFO] adult 20
[INFO] adult 20
`)
}

// BUG-4. Only a literal's elements can be checked one by one.
func TestUncheckedArrayIsNotAnArrayOfAConstrainedType(t *testing.T) {
	_, err := transpile(t, people+`let everyone = [ana, bob]
let adults: [Adult?] = everyone
`)
	if err == nil || !strings.Contains(err.Error(), "line 14: [Person] can't be used as [Adult?]") {
		t.Errorf("got error %v", err)
	}
}

func transpile(t *testing.T, source string) (string, error) {
	t.Helper()
	program, _, a, err := script.ParseWithDir(source, t.TempDir(), "test.caja")
	if err != nil {
		t.Fatal(err)
	}
	return compiler.Transpile(program, a, compiler.TranspileOptions{})
}

// BUG-5.
func TestCopiesOfGenericStructsAreIndependent(t *testing.T) {
	expectOutput(t, `import "log"
type Point struct {
	x Number
}
type Pair<A, B> struct {
	first A
	second B
	rest [B]
}
let one = Pair::<Point, Point> { first: Point { x: 1 }, second: Point { x: 1 }, rest: [Point { x: 1 }] }
let two = one
two.first.x = 9
two.second.x = 9
two.rest[0].x = 9
log.info("one", one.first.x + one.second.x + one.rest[0].x)
log.info("two", two.first.x + two.second.x + two.rest[0].x)
let plain = Pair::<Number, String> { first: 1, second: "a", rest: ["b"] }
let other = plain
other.first = 2
log.info("plain", plain.first)
`, "[INFO] one 3\n[INFO] two 27\n[INFO] plain 1\n")
}

// BUG-6.
func TestMemoInsideAFunction(t *testing.T) {
	expectOutput(t, `import "log"
let make = fn(k: Number) -> Number {
	let slow = memo fn(n: Number) -> Number {
		log.info("computing", n)
		if (n == 0) {
			return k
		}
		return slow(n - 1) + 0
	}
	const double = memo fn(n: Number) -> Number { return n * 2 }
	return slow(1) + slow(1) + double(slow(0))
}
log.info("total", make(3))
log.info("other capture", make(4))
`, `[INFO] computing 1
[INFO] computing 0
[INFO] total 12
[INFO] computing 1
[INFO] computing 0
[INFO] other capture 16
`)
}

// BUG-7.
func TestStructKeysInMapFunctions(t *testing.T) {
	expectOutput(t, `import "log"
import "map"
type User struct {
	id Number
	key fn() -> String
}
let user = fn(name: String) -> User {
	return User { id: 1, key: fn() -> String { return name } }
}
let ana = User { id: 1, key: fn() -> String { return "ana" } }
let bob = user("bob")
let scores = {ana: 10}
log.info("ana", map.containsKey(scores, ana))
log.info("bob", scores.containsKey(bob))
log.info("same key", map.containsKey(scores, user("ana")))
log.info("piped", scores |> map.containsKey(ana))
let fewer = map.delete(scores, ana)
log.info("deleted", map.containsKey(fewer, ana))
log.info("original", scores[ana])
`, `[INFO] ana true
[INFO] bob false
[INFO] same key true
[INFO] piped true
[INFO] deleted false
[INFO] original 10
`)
}

// expectOutputOfFiles runs the last source given beside the other files, which
// are pairs of a path and its contents.
func expectOutputOfFiles(t *testing.T, files map[string]string, source, want string) {
	t.Helper()
	dir := t.TempDir()
	for name, contents := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := runCajaSourceInDir(t, dir, source)
	if strings.TrimSpace(got) != strings.TrimSpace(want) {
		t.Errorf("got:\n%s\nwant:\n%s\nsource:\n%s", got, want, source)
	}
}

// BUG-8.
func TestFilesImportedByTheSamePathStayApart(t *testing.T) {
	expectOutputOfFiles(t, map[string]string{
		"helper.caja":     "type T struct {\n\tn Number\n}\nlet who = fn() -> String { return \"root\" }\nlet make = fn() -> T { return T { n: 1 } }\n",
		"lib/helper.caja": "type T struct {\n\ts String\n}\nlet who = fn() -> String { return \"lib\" }\nlet make = fn() -> T { return T { s: \"one\" } }\n",
		"lib/tool.caja":   "import \"./helper\"\nimport { make } from \"./helper\"\nlet name = fn() -> String { return helper.who() + make().s }\n",
		"a-b.caja":        "let v = 1\n",
		"a_b.caja":        "let v = 2\n",
	}, `import "log"
import "./helper"
import "./lib/tool"
import "./a-b" as dash
import "./a_b" as underscore
log.info("root", helper.who())
log.info("root", helper.make().n)
log.info("lib", tool.name())
log.info("names", dash.v * 10 + underscore.v)
`, "[INFO] root root\n[INFO] root 1\n[INFO] lib libone\n[INFO] names 12\n")
}

func TestFileImportedByTwoPathsRunsOnce(t *testing.T) {
	expectOutputOfFiles(t, map[string]string{
		"counter.caja":  "import \"log\"\ntype Box<T> struct {\n\tvalue T\n}\nlog.info(\"loading\", 1)\nlet make = fn() -> Box<Number> { return Box::<Number> { value: 1 } }\n",
		"lib/tool.caja": "import { Box } from \"../counter\"\nlet get = fn(b: Box<Number>) -> Number { return b.value }\n",
	}, `import "log"
import "./lib/tool"
import "./counter"
log.info("value", tool.get(counter.make()))
`, "[INFO] loading 1\n[INFO] value 1\n")
}

// BUG-9.
func TestWritingAnElementUpdatesReactiveVariables(t *testing.T) {
	expectOutput(t, `import "log"
type Item struct {
	price Number
	next Item?
}
let sum = fn(xs: [Number]) -> Number { return xs[0] + xs[1] }
let get = fn(m: map[String]Number) -> Number { return m["a"] }
let corner = fn(g: [[Number]]) -> Number { return g[1][0] }
let price = fn(items: [Item]) -> Number { return items[0].price }

let active xs = [1, 2]
let copy = xs
let active total = sum(react xs)
xs[0] = 9
xs[1] = xs[0] + 1
log.info("array", total)
log.info("copy", copy[0])

let active prices = {"a": 1}
let active a = get(react prices)
prices["a"] = 5
log.info("map", a)

let active grid = [[1, 2], [3, 4]]
let before = grid
let active c = corner(react grid)
grid[1][0] = 8
log.info("grid", c)
log.info("before", before[1][0])

let active items = [Item { price: 1, next: nil }]
let active p = price(react items)
items[0].price = 7
items[0].next?.price = 100
log.info("field", p)
`, `[INFO] array 19
[INFO] copy 1
[INFO] map 5
[INFO] grid 8
[INFO] before 3
[INFO] field 7
`)
}

// BUG-10.
func TestNamesThatMeanSomethingInGo(t *testing.T) {
	expectOutput(t, `import "log"
type Point struct {
	x Number
}
define chan constraints Point with: fn(p: Point) -> Boolean { return p.x > 1 }
let go = 1
go = go + 1
let go_ = 10
const select = 3
let range = fn(defer: Number, string: String) -> Number {
	let switch = defer * 2
	if (switch > 100) {
		return range(defer - 1, string)
	}
	return switch
}
let func = fn<map>(var: map) -> map { return var }
let goto = memo fn(key: Number, result: Number) -> Number { return key - result }
let strings = [1]
let fmt = strings
fmt[0] = 2 ^ 3
let p: chan? = Point { x: 2 }
log.info("sum ${go} ${go_} ${select}", range(51, "a") + func(1) + goto(9, 2))
log.info("arrays", strings[0] + fmt[0])
log.info("constraint", p != nil)
`, "[INFO] sum 2 10 3 108\n[INFO] arrays 9\n[INFO] constraint true\n")
}

// BUG-11.
func TestParseJSONIsTheOnlyUseOfHTTP(t *testing.T) {
	expectOutput(t, `import "http"
let data = http.parseJSON("{}")
`, "")
	expectOutput(t, `import "http"
let size = memo fn(xs: [Number]) -> Number { return xs[0] }
let response = http.ok("a")
let one = size([1])
`, "")
}

// BUG-12.
func TestToJSONOfDatesAndInstants(t *testing.T) {
	expectOutput(t, `import "log"
import "http"
import "date"
import "time"
import "cast"
type Order struct {
	due Date
}
let day = '2026-12-28'
log.info("dates", http.toJSON([day, date.new(2026, 1, 32), date.addDays(day, 4), date.parse("2026-01-02"), cast.to("2026-01-03", day)]))
log.info("fields", http.toJSON(Order { due: day }))
log.info("instant", http.toJSON(time.parse("2006-01-02 15:04", "2026-12-28 13:40")))
log.info("midnight", http.toJSON(time.parse("2006-01-02", "2026-12-28")))
log.info("equal", day == date.parse("2026-12-28"))
let today = date.today()
log.info("today", today == date.new(date.year(today), date.month(today), date.day(today)))
`, `[INFO] dates ["2026-12-28","2026-02-01","2027-01-01","2026-01-02","2026-01-03"]
[INFO] fields {"due":"2026-12-28"}
[INFO] instant "2026-12-28T13:40:00Z"
[INFO] midnight "2026-12-28T00:00:00Z"
[INFO] equal true
[INFO] today true
`)
}

// BUG-13.
func TestParseOfAnInvalidDate(t *testing.T) {
	for _, text := range []string{"junk", "", "28/12/2026", "2026-02-30"} {
		expectFailure(t, fmt.Sprintf("import \"date\"\nlet day = date.parse(%q)\n", text),
			fmt.Sprintf("invalid date '%s': write it like 2026-12-28", text))
	}
}

// BUG-14.
func TestBuiltinsAsValues(t *testing.T) {
	expectOutput(t, `import "log"
import "array"
import "http"
import "map"
import "math"
import { trim } from "string"
import "string"
let apply = fn(f: fn(String) -> String, text: String) -> String { return f(text) }
log.info("argument", apply(string.toUpper, "é"))
log.info("named import", apply(trim, " a "))
let root = math.sqrt
log.info("variable", root(9))
let functions = [math.floor, math.ceil]
log.info("in an array", functions[1](1.5))
let measure = fn(f: fn([Number]) -> Number) -> Number { return f([1, 2]) }
log.info("generic", measure(array.len) + measure(array.head))
let keysOf = fn(f: fn(map[String]Number) -> [String]) -> [String] { return f({"a": 1}) }
log.info("keys", keysOf(map.keys))
let respond = fn(f: fn(String) -> http.Response) -> http.Response { return f("no") }
log.info("response", respond(http.notFound).status)
log.info("stream", ["a", "b"] |>> string.toUpper)
`, `[INFO] argument É
[INFO] named import a
[INFO] variable 3
[INFO] in an array 2
[INFO] generic 3
[INFO] keys [a]
[INFO] response 404
[INFO] stream [A, B]
`)
	expectFailure(t, "import \"date\"\nlet f = [date.year]\n", "date.year can't be used as a value")
}

// BUG-15.
func TestCastOfANullableStruct(t *testing.T) {
	expectOutput(t, `import "log"
import "cast"
type Pet struct {
	name String
	friend Pet?
}
let tom = Pet { name: "Tom", friend: nil }
let ana = Pet { name: "Ana", friend: tom }
log.info("friend", cast.to(ana.friend, ana).name)
log.info("no friend", cast.to(tom.friend, ana).name)
`, "[INFO] friend Tom\n[INFO] no friend Ana\n")
}

// BUG-16.
func TestCastToText(t *testing.T) {
	expectOutput(t, `import "log"
import "cast"
import "http"
import "time"
let data = http.parseJSON("{\"list\": [1, \"b\"], \"none\": null, \"n\": 1.5}")
log.info("nil", cast.to(nil, "none"))
log.info("null", cast.to(data["none"], "none"))
log.info("null to number", cast.to(data["none"], 7))
log.info("number", cast.to(data["n"], "none"))
log.info("list", cast.to(data["list"], "none"))
log.info("array", cast.to([1, 2], "none"))
log.info("map", cast.to({"a": true}, "none"))
log.info("duration", cast.to(time.minutes(90), "none"))
log.info("instant", cast.to(time.parse("2006-01-02 15:04", "2026-12-28 13:40"), "none"))
let show = fn<T>(value: T) -> String { return cast.to(value, "none") }
log.info("date", show('2026-12-28') + " " + show("text"))
`, `[INFO] nil none
[INFO] null none
[INFO] null to number 7
[INFO] number 1.5
[INFO] list [1, b]
[INFO] array [1, 2]
[INFO] map {a: true}
[INFO] duration 1h30m0s
[INFO] instant 2026-12-28 13:40:00
[INFO] date 2026-12-28 text
`)
}

func TestAsyncOnlyInsideAFunction(t *testing.T) {
	expectOutput(t, `import "log"
let double = fn(n: Number) -> Number { return n * 2 }
let run = fn(n: Number) -> Number {
	let task = async double(n)
	await task
	let result = unwrap task
	return result
}
log.info("result", run(4))
`, "[INFO] result 8")
}

func TestAsyncWithAFunctionThatReturnsNothing(t *testing.T) {
	expectOutput(t, `import "log"
let say = fn(text: String) -> Nothing { log.info("say", text) }
let first = async say("a")
await first
let second = async say("b")
unwrap second
let third = async log.info("built-in", "c")
await third
`, `[INFO] say a
[INFO] say b
[INFO] built-in c`)
}

func TestStreamStagesThatReturnNothing(t *testing.T) {
	expectOutput(t, `import "log"
let say = fn(n: Number) -> Nothing { log.info("say", n) }
let double = fn(n: Number) -> Number { return n * 2 }
let both = fn(a: Number, b: Number) -> Nothing { log.info("both", a + b) }
let ns = [1, 2]
ns |>> say
ns |>> double |>> say
let results = ns |>> (double & double) |>> both
log.info("done", ns)
`, `[INFO] say 1
[INFO] say 2
[INFO] say 2
[INFO] say 4
[INFO] both 4
[INFO] both 8
[INFO] done [1, 2]`)
}

func TestErrorsInTasksNameTheLineThatFailed(t *testing.T) {
	pick := `import "log"
let pick = fn(i: Number) -> Number {
	let xs = [1, 2]
	return xs[i]
}
let same = fn(a: Number, b: Number) -> Number { return a }
let indexes = [0, 5]
`
	for _, source := range []string{
		"let task = async pick(5)\nlet n = unwrap task\nlog.info(\"n\", n)\n",
		"log.info(\"ns\", indexes |>> pick)\n",
		"log.info(\"ns\", indexes |>> (pick & pick) |>> same)\n",
	} {
		expectFailure(t, pick+source, "main.caja:4")
	}
	// Nothing is called here, so the line of the task itself is right.
	expectFailure(t, pick+"let task = async indexes[7]\nawait task\n", "main.caja:8")
}

func TestTasksGetTheValuesAtAsync(t *testing.T) {
	expectOutput(t, `import "log"
type Box struct { size Number }
let plus = fn(a: Number, b: Number) -> Number { return a + b }
let minus = fn(a: Number, b: Number) -> Number { return a - b }
let first = fn(xs: [Number]) -> Number { return xs[0] }
let same = fn<T>(value: T) -> T { return value }

let n = 1
let sum = async n.plus(n)
n = 50
let a = unwrap sum
log.info("number", a)

let xs = [1, 2]
let head = async first(xs)
xs[0] = 50
let b = unwrap head
log.info("array", b)

let box = Box { size: 1 }
let size = async plus(box.size, 0)
box.size = 50
let c = unwrap size
log.info("struct", c)

let active count = 1
let counted = async plus(count + 0, 1)
count = 50
let d = unwrap counted
log.info("active", d)

let operation = plus
let result = async operation(5, 2)
operation = minus
let e = unwrap result
log.info("function", e)

let k = 1
let stream = async [1, 2] |>> plus(k) |>> (plus(k) & same) |>> plus
k = 50
let f = unwrap stream
log.info("stream", f)

let countdown = fn(i: Number, tasks: Number) -> Number {
	if (i == 0) { return tasks }
	let task = async plus(i, tasks)
	let next = unwrap task
	return countdown(i - 1, next)
}
log.info("tail call", countdown(3, 0))

let local = fn(start: Number) -> [Number] {
	let m = start
	let ms = [m, m]
	let one = async plus(m, 1)
	let two = async first(ms)
	m = 50
	ms[0] = 50
	let x = unwrap one
	let y = unwrap two
	return [x, y]
}
log.info("local", local(1))
let generic = async same(k)
k = 0
let g = unwrap generic
log.info("generic", g)

let active list = [1, 2]
let listed = async plus(list[0], 0)
list[0] = 50
let h = unwrap listed
log.info("active array", h)

let apply = fn(f: fn() -> Number, extra: Number) -> Number { return f() + extra }
let nested = async apply(fn() -> Number { return 1 }, k)
k = 50
let i = unwrap nested
log.info("function inside", i)

let scale = fn(b: Box, by: Number) -> Box { return Box { size: b.size * by } }
let maybe: Box? = Box { size: 2 }
let piped = async maybe ?> scale(2)
maybe = nil
let j = unwrap piped
log.info("safe pipe", j?.size)
`, `[INFO] number 2
[INFO] array 1
[INFO] struct 1
[INFO] active 2
[INFO] function 7
[INFO] stream [5, 7]
[INFO] tail call 6
[INFO] local [2, 1]
[INFO] generic 50
[INFO] active array 1
[INFO] function inside 1
[INFO] safe pipe 4`)
}

// BUG-22.
func TestStructFromAFunctionAsAMapKey(t *testing.T) {
	expectOutput(t, `import "log"
type User struct {
	id Number
	key fn() -> String
}
let user = fn(name: String) -> User {
	return User { id: 1, key: fn() -> String { return name } }
}
let bob = user("bob")
let scores = {bob: 1, user("ana"): 2}
log.info("ana", scores[user("ana")])
log.info("bob", scores[bob])
let one = fn(who: User) -> map[User]Number { return {who: 3} }
log.info("parameter", one(bob)[bob])
`, "[INFO] ana 2\n[INFO] bob 1\n[INFO] parameter 3\n")
}

// BUG-23.
func TestSafePipeIntoAFunctionThatGivesAPlainValue(t *testing.T) {
	expectOutput(t, `import "log"
type Point struct {
	x Number
}
let size = fn(p: Point) -> Number { return p.x }
let name = fn(p: Point) -> String { return "point ${p.x}" }
let big = fn(p: Point) -> Boolean { return p.x > 1 }
let grow = fn(p: Point) -> Point { return Point { x: p.x + 1 } }
let show = fn(p: Point) -> Nothing { log.info("show", p.x) }
let showAll = fn(p: Point?) -> Nothing { return p ?> show }
let some: Point? = Point { x: 1 }
let none: Point? = nil
log.info("size", some ?> size)
log.info("name", some ?> name)
log.info("big", some ?> big)
log.info("chain", some ?> grow ?> size)
log.info("none", none ?> size)
some ?> show
none ?> show
showAll(some)
let shown = async some ?> show
await shown
`, `[INFO] size 1
[INFO] name point 1
[INFO] big false
[INFO] chain 2
[INFO] none nil
[INFO] show 1
[INFO] show 1
[INFO] show 1`)
}

// BUG-24.
func TestScriptThatEndsInAnIf(t *testing.T) {
	expectOutput(t, `import "log"
let x = 1
if (x > 0) {
	log.info("in", x)
	return x
}
`, "[INFO] in 1\n")
	expectOutput(t, `import "log"
let x = 1
if (x > 1) {
	log.info("big", x)
} else {
	log.info("small", x)
}
`, "[INFO] small 1\n")
}

// BUG-25.
func TestActiveVariableOfAModuleReadByAlias(t *testing.T) {
	expectOutputOfFiles(t, map[string]string{
		"lib.caja": "let active count = 1\nlet active list = [1, 2]\n",
	}, `import "log"
import "./lib"
let copied = lib.count
log.info("sum", lib.count + copied)
log.info("item", lib.list[1])
log.info("text", "${lib.count}")
log.info("list", lib.list)
`, "[INFO] sum 2\n[INFO] item 2\n[INFO] text 1\n[INFO] list [1, 2]\n")
}

// BUG-26.
func TestActiveVariableInALiteral(t *testing.T) {
	expectOutput(t, `import "log"
let active count = 1
let active name = "a"
let xs = [count, 2]
let ys = [2, count]
let m = {name: count, "b": 2}
count = 5
name = "c"
log.info("array", xs[0] + ys[1])
log.info("map", m["a"] + m["b"])
`, "[INFO] array 2\n[INFO] map 3\n")
}

// BUG-27.
func TestEmptyLiteralAsAGenericArgument(t *testing.T) {
	expectOutput(t, `import "log"
import "array"
import "map"
type P struct {
	x Number
}
let count = fn<T>(xs: [T], extra: T) -> Number { return array.len(xs) + array.len([extra]) }
let wrap = fn<T>(x: T) -> [T] { return array.push([], x) }
log.info("len", array.len([]))
log.info("nested", array.len([[], []]))
log.info("keys", array.len(map.keys({})))
log.info("own", count([], 1))
let numbers = array.push([], 1)
log.info("sum", numbers[0] + 1)
let points = array.push([], P { x: 3 })
log.info("field", points[0].x)
let named = array.push::<String>([], "a")
log.info("explicit", named)
log.info("wrap", wrap(2)[0] + 1)
`, `[INFO] len 0
[INFO] nested 2
[INFO] keys 0
[INFO] own 1
[INFO] sum 2
[INFO] field 3
[INFO] explicit [a]
[INFO] wrap 3`)
}

// BUG-28.
func TestBuiltInAsAValueInsideAFunction(t *testing.T) {
	expectOutput(t, `import "log"
import "math"
import "array"
let apply = fn(n: Number) -> Number {
	let g = math.abs
	return g(n)
}
let use = fn(xs: [Number], f: fn([Number]) -> Number) -> Number { return f(xs) }
let total = fn(xs: [Number]) -> Number { return use(xs, array.len) + use(xs, array.head) }
log.info("abs", apply(-1))
log.info("total", total([5, 6]))
`, "[INFO] abs 1\n[INFO] total 7\n")
}

// BUG-29.
func TestGenericFunctionUsesTheTopLevel(t *testing.T) {
	expectOutputOfFiles(t, map[string]string{
		"lib.caja": "const step = 5\nlet add = fn(n: Number) -> Number { return n + step }\nlet twice = fn<T>(v: T, n: Number) -> Number { return add(add(n)) }\n",
	}, `import "log"
import "array"
import "./lib"
import { add } from "./lib"
define Even constraints Number with: fn(n: Number) -> Boolean { return n % 2 == 0 }
const base = 10
const names = ["a", "b"]
let half = fn(n: Even?) -> String {
	if (n == nil) { return "odd" }
	return "even"
}
let inc = fn(n: Number) -> Number { return n + base }
let down = fn(n: Number) -> Number {
	if (n == 0) { return 0 }
	return 1 + down(n - 1)
}
let slow = memo fn(n: Number) -> Number { return n * 2 }
let same = fn<T>(v: T) -> T { return v }
let all = fn<T>(v: T) -> [Number] {
	return [inc(1), same(2), down(3), slow(4), lib.add(1), add(2), base.inc()]
}
let texts = fn<T>(v: T) -> [String] { return [half(3), half(4), names[1]] }
log.info("all", all("a"))
log.info("texts", texts(1))
log.info("module", lib.twice("a", 1))
log.info("outside", inc(1) + array.len(names))
`, `[INFO] all [11, 2, 3, 8, 6, 7, 20]
[INFO] texts [odd, even, b]
[INFO] module 11
[INFO] outside 13`)
}

// BUG-30.
func TestGenericFunctionInsideAFunction(t *testing.T) {
	expectOutput(t, `import "log"
import "array"
let same = fn<T>(v: T) -> T { return v }
let first = fn(n: Number) -> Number {
	let same = fn<T>(v: T) -> T { return v }
	let pair = fn<T>(v: T) -> [T] { return [same(v), v] }
	return array.len(pair("a")) + same(n)
}
let second = fn(n: Number) -> Number {
	let same = fn<T>(v: T) -> Number { return 100 }
	return same(n)
}
if (first(1) > 0) {
	let seven = fn<T>(v: T) -> Number { return 7 }
	log.info("if", seven("a"))
}
log.info("first", first(1))
log.info("second", second(1))
log.info("same", same(1))
`, "[INFO] if 7\n[INFO] first 3\n[INFO] second 100\n[INFO] same 1\n")
}

// BUG-31.
func TestGenericFunctionUnderAnotherName(t *testing.T) {
	expectOutputOfFiles(t, map[string]string{
		"lib.caja": "import \"array\"\nlet wrap = fn<T>(v: T) -> [T] { return [v] }\nlet size = array.len\n",
	}, `import "log"
import "array"
import "./lib"
let size = array.len
const last = array.last
let same = fn<T>(v: T) -> T { return v }
let other = same
let again = other
let wrap = lib.wrap
let use = fn(xs: [Number], f: fn([Number]) -> Number) -> Number { return f(xs) }
let inside = fn(xs: [String]) -> Number {
	let size = array.len
	return size(xs)
}
log.info("built-in", size([1, 2, 3]) + size(["a"]))
log.info("const", last([1, 2, 3]))
log.info("as an argument", use([1, 2], size))
log.info("in a function", inside(["a", "b"]))
log.info("own", again("a"))
log.info("module", wrap(1))
log.info("module", lib.size([1]))
`, `[INFO] built-in 4
[INFO] const 3
[INFO] as an argument 2
[INFO] in a function 2
[INFO] own a
[INFO] module [1]
[INFO] module 1`)
	expectFailure(t, `import "array"
let pick = array.head
pick = array.last
`, "line 3: 'pick' is a generic function, so it can't be replaced by another")
}

// BUG-32.
func TestGenericFunctionWithAGenericStruct(t *testing.T) {
	expectOutputOfFiles(t, map[string]string{
		"lib.caja": "type Box<T> struct {\n\tvalue T\n}\nlet wrap = fn<T>(v: T) -> Box<T> { return Box::<T> { value: v } }\n",
	}, `import "log"
import "./lib"
import { Box } from "./lib"
type Point struct {
	x Number
}
type Node<T> struct {
	value T
	next Node<T>?
	size Number
}
let open = fn<T>(b: Box<T>) -> T { return b.value }
let second = fn<A, B>(a: Box<A>, b: Box<B>) -> Box<B> { return b }
let first = fn<T>(bs: [Box<T>]) -> T { return bs[0].value }
let twice = fn<T>(v: T) -> [T] { return [v, v] }
let number = Box::<Number> { value: 3 }
log.info("open", open(number) + 1)
log.info("module", lib.wrap("a").value)
log.info("struct", open(lib.wrap(Point { x: 4 })).x)
log.info("second", second(number, lib.wrap("b")).value)
log.info("array", first([number]) + 1)
log.info("nested", lib.wrap(lib.wrap(5)).value.value + 1)
let last = Node::<Number> { value: 3, next: nil, size: 1 }
let list = Node::<Number> { value: 1, next: Node::<Number> { value: 2, next: last, size: 2 }, size: 3 }
log.info("recursive", list.next?.next?.size)
let point = Point { x: 1 }
let box = lib.wrap(point)
let copy = open(box)
copy.x = 9
log.info("copies", point.x + box.value.x)
let points = twice(Point { x: 1 })
points[0].x = 5
log.info("copies", points[1].x)
`, `[INFO] open 4
[INFO] module a
[INFO] struct 4
[INFO] second b
[INFO] array 4
[INFO] nested 6
[INFO] recursive 1
[INFO] copies 2
[INFO] copies 1`)
}

func TestGenericStructsWithOtherTypeArgumentsDiffer(t *testing.T) {
	dir := t.TempDir()
	if _, _, _, err := script.ParseWithDir(`type Box<T> struct {
	value T
}
let open = fn(b: Box<String>) -> String { return b.value }
open(Box::<Number> { value: 1 })
`, dir, filepath.Join(dir, "main.caja")); err == nil {
		t.Error("a Box<Number> was accepted as a Box<String>")
	}
}

// BUG-33.
func TestNullableOfATypeParameter(t *testing.T) {
	expectOutput(t, `import "log"
import "array"
type Point struct {
	x Number
}
type Opt<T> struct {
	value T?
}
let orElse = fn<T>(o: Opt<T>, other: T) -> T {
	if (o.value == nil) { return other }
	return other
}
let some = fn<T>(v: T) -> Opt<T> { return Opt::<T> { value: v } }
let none = fn<T>() -> Opt<T> { return Opt::<T> { value: nil } }
let get = fn<T>(o: Opt<T>) -> T? { return o.value }
let maybe = fn<T>(v: T?, use: Boolean) -> T? {
	if (use) { return v }
	return nil
}
let n = 5
let number = Opt::<Number> { value: n }
log.info("literal", Opt::<Number> { value: 5 }.value)
log.info("number", number.value)
number.value = 6
log.info("written", number.value)
number.value = nil
log.info("nil", number.value)
let point = Opt::<Point> { value: Point { x: 1 } }
log.info("struct", point.value?.x)
let copy = point
copy.value?.x = 7
log.info("copies", point.value?.x)
log.info("copies", copy.value?.x)
copy.value = nil
copy.value?.x = 8
log.info("struct nil", copy.value == nil)
log.info("struct", point.value == nil)
log.info("some", some(Point { x: 2 }).value?.x)
log.info("some", some("a").value)
log.info("none", none::<Point>().value?.x)
log.info("none", none::<Number>().value)
log.info("get", get(point)?.x)
log.info("get", get(some(3)))
log.info("argument", maybe(4, true))
log.info("argument", maybe(Point { x: 4 }, true)?.x)
log.info("argument", maybe(Point { x: 4 }, false)?.x)
log.info("or", orElse(point, Point { x: 9 }).x)
let list = some([1, 2])
let other = list
other.value = [3]
log.info("array", other.value)
log.info("array", list.value)
`, `[INFO] literal 5
[INFO] number 5
[INFO] written 6
[INFO] nil nil
[INFO] struct 1
[INFO] copies 1
[INFO] copies 7
[INFO] struct nil true
[INFO] struct false
[INFO] some 2
[INFO] some a
[INFO] none nil
[INFO] none nil
[INFO] get 1
[INFO] get 3
[INFO] argument 4
[INFO] argument 4
[INFO] argument nil
[INFO] or 9
[INFO] array [3]
[INFO] array [1, 2]`)
}

// BUG-34.
func TestEmptyLiteralInAnotherValue(t *testing.T) {
	expectOutput(t, `import "log"
import "array"
type List [Number]
define Few constraints List with: fn(xs: List) -> Boolean { return array.len(xs) < 3 }
type Point struct {
	tags [String]
	scores map[String]Number
	rows [[Number]]
}
let take = fn(scores: map[String]Number, rows: [[Number]]) -> Number { return array.len(rows) }
let few = fn(xs: Few?) -> Boolean { return xs != nil }
let p = Point { tags: [], scores: {}, rows: [[], [1]] }
log.info("struct", p)
p.tags = []
p.scores = {}
p.rows = [[]]
p.rows[0] = []
log.info("written", p)
log.info("argument", take({}, [[]]))
log.info("argument", take({}, []))
log.info("constraint", few([]))
log.info("first", [[], [1]])
log.info("last", [[1], []])
log.info("map", {"a": [], "b": [1]})
`, `[INFO] struct Point { Tags: [], Scores: {}, Rows: [[], [1]] }
[INFO] written Point { Tags: [], Scores: {}, Rows: [[]] }
[INFO] argument 1
[INFO] argument 0
[INFO] constraint true
[INFO] first [[], [1]]
[INFO] last [[1], []]
[INFO] map {a: [], b: [1]}`)
}

// BUG-35.
func TestEqualityByContent(t *testing.T) {
	expectOutput(t, `import "log"
import "date"
type Point struct {
	x Number
	tags [String]
	next Point?
}
type Other struct {
	x Number
}
union Shape = Point | Other
let point = fn(x: Number) -> Point { return Point { x: x, tags: ["a"], next: Point { x: 2, tags: [], next: nil } } }
let same = fn<T>(a: T, b: T) -> Boolean { return a == b }
let isNil = fn<T>(a: T) -> Boolean { return a == nil }
let a = [1, 2]
log.info("arrays", a == [1, 2])
log.info("arrays", a == [1, 3])
log.info("arrays", a != [1, 3])
log.info("arrays", a == [1])
log.info("empty", [] == [])
log.info("structs", point(1) == point(1))
log.info("structs", point(1) == point(2))
log.info("structs", point(1) != point(2))
log.info("maps", {"a": [1], "b": [2]} == {"b": [2], "a": [1]})
log.info("maps", {"a": 1} == {"b": 1})
log.info("maps", {"a": 1} == {"a": 2})
log.info("nested", [[point(1)]] == [[point(1)]])
log.info("generic", same(point(1), point(1)))
log.info("generic", same("a", "b"))
log.info("generic", isNil(1))
let maybe: Point? = point(1)
let none: Point? = nil
log.info("nullable", maybe == point(1))
log.info("nullable", maybe?.x == 1)
log.info("nullable", none?.x == 1)
log.info("nullable", none == nil)
log.info("nullable", maybe != nil)
log.info("dates", '2026-12-28' == '2026-12-28')
let shape: Shape = point(1)
let round: Shape = Other { x: 1 }
log.info("unions", shape == round)
let active list = [1]
log.info("active", list == [1])
let copy = a
copy[0] = 5
log.info("copies", a == copy)
`, `[INFO] arrays true
[INFO] arrays false
[INFO] arrays true
[INFO] arrays false
[INFO] empty true
[INFO] structs true
[INFO] structs false
[INFO] structs true
[INFO] maps true
[INFO] maps false
[INFO] maps false
[INFO] nested true
[INFO] generic true
[INFO] generic false
[INFO] generic false
[INFO] nullable true
[INFO] nullable true
[INFO] nullable false
[INFO] nullable true
[INFO] nullable true
[INFO] dates true
[INFO] unions false
[INFO] active true
[INFO] copies false`)
}

// BUG-36.
func TestEqualityOfFunctions(t *testing.T) {
	expectOutput(t, `import "log"
import "math"
type Button struct {
	click fn() -> Number
}
let one = fn(n: Number) -> Number { return n }
let two = fn(n: Number) -> Number { return n + 1 }
let adder = fn(k: Number) -> fn(Number) -> Number {
	return fn(n: Number) -> Number { return n + k }
}
let alias = one
let add = adder(1)
let again = add
log.info("same", one == alias)
log.info("other", one == two)
log.info("not", one != two)
log.info("closure", add == again)
log.info("closures", adder(1) == adder(1))
log.info("built-in", math.abs == math.abs)
let click = fn() -> Number { return 1 }
log.info("field", Button { click: click } == Button { click: click })
log.info("field", Button { click: click } == Button { click: fn() -> Number { return 1 } })
log.info("array", [one] == [one])
`, `[INFO] same true
[INFO] other false
[INFO] not true
[INFO] closure true
[INFO] closures false
[INFO] built-in true
[INFO] field true
[INFO] field false
[INFO] array true`)
}

// BUG-37.
func TestMemoSeesChangesOfWhatItCaptures(t *testing.T) {
	expectOutput(t, `import "log"
type Rate struct {
	by Number
}
let run = fn(k: Number) -> [Number] {
	let rate = k
	let table = [1, 2]
	let box = Rate { by: 1 }
	let pick = fn(n: Number) -> Number { return n }
	let calls = "same"
	let scale = memo fn(n: Number) -> Number {
		log.info(calls, n)
		return pick(n * rate) + table[0] + box.by
	}
	let a = scale(5)
	let again = scale(5)
	rate = 3
	let b = scale(5)
	table[0] = 10
	let c = scale(5)
	box.by = 100
	let d = scale(5)
	pick = fn(n: Number) -> Number { return 0 - n }
	let e = scale(5)
	return [a, again, b, c, d, e]
}
log.info("run", run(2))
`, `[INFO] same 5
[INFO] same 5
[INFO] same 5
[INFO] same 5
[INFO] same 5
[INFO] run [12, 12, 17, 26, 125, 95]`)
}

// BUG-38.
func TestMemoTellsArgumentsApart(t *testing.T) {
	expectOutput(t, `import "log"
type User struct {
	id Number
	key fn() -> String
}
let named = fn(id: Number, name: String) -> User {
	return User { id: id, key: fn() -> String { return name } }
}
let idOf = memo fn(u: User) -> Number { return u.id }
let keyOf = memo fn(u: User) -> String { return u.key() }
let join = memo fn(xs: [String], more: [String]) -> String { return "${xs} ${more}" }
let total = memo fn(m: map[String]Number) -> Number {
	log.info("computing", m)
	return m["a"] + m["b"]
}
let ana = named(1, "ana")
log.info("id", idOf(ana))
log.info("id", idOf(named(2, "bob")))
log.info("key", keyOf(ana))
log.info("key", keyOf(named(1, "bob")))
log.info("join", join(["a", "b"], []))
log.info("join", join(["a"], ["b"]))
log.info("total", total({"a": 1, "b": 2}))
log.info("total", total({"b": 2, "a": 1}))
`, `[INFO] id 1
[INFO] id 2
[INFO] key ana
[INFO] key bob
[INFO] join [a, b] []
[INFO] join [a] [b]
[INFO] computing {a: 1, b: 2}
[INFO] total 3
[INFO] total 3`)
}

// BUG-39.
func TestMemoKeepsTheResultsOfItsTailCalls(t *testing.T) {
	expectOutput(t, `import "log"
let down = memo fn(n: Number) -> Number {
	log.info("computing", n)
	if (n == 0) {
		return 7
	}
	return down(n - 1)
}
log.info("two", down(2))
log.info("one", down(1))
`, `[INFO] computing 2
[INFO] computing 1
[INFO] computing 0
[INFO] two 7
[INFO] one 7`)
}

// BUG-40.
func TestOperatorsOnAValueThatCanBeNil(t *testing.T) {
	program := `import "log"
type Point struct {
	x Number
	name String
	seen Boolean
}
let p: Point? = Point { x: 1, name: "a", seen: true }
let none: Point? = nil
let xs = [5, 6]
`
	expectOutput(t, program+`let x = p?.x
if (x != nil) {
	log.info("sum", x + 1)
}
log.info("numbers", [2 - x, x * 3, x / 2, x % 2, x ^ 2, -x])
log.info("compared", [x < 2, x >= 2])
log.info("text", p?.name + "b")
log.info("booleans", [!p?.seen, p?.seen and false, p?.seen xor true, false and none?.seen])
log.info("item", xs[p?.x])
xs[x] = 8
log.info("item", xs[1])
if (p?.seen) {
	log.info("if", 2)
}
`, `[INFO] sum 2
[INFO] numbers [1, 3, 0.5, 1, 1, -1]
[INFO] compared [true, false]
[INFO] text ab
[INFO] booleans [false, false, false, false]
[INFO] item 6
[INFO] item 8
[INFO] if 2`)
	expectFailure(t, program+"log.info(\"sum\", none?.x + 1)\n", "value is nil\n    at")
}

// BUG-41.
func TestFunctionAsATypeArgument(t *testing.T) {
	expectOutput(t, `import "log"
import "map"
import "array"
type Bag<K> struct {
	items map[K]Number
}
let same = fn<T>(v: T) -> T { return v }
let equal = fn<T>(a: T, b: T) -> Boolean { return a == b }
let both = fn<T>(a: T, b: T) -> [T] { return [a, b] }
let one = fn(n: Number) -> Number { return n + 1 }
let two = fn(n: Number) -> Number { return n + 2 }
log.info("same", same(one)(1))
log.info("both", both(one, two)[1](1))
log.info("equal", [equal(one, one), equal(one, two), equal(1, 1), equal([1], [1])])

let count = fn<K, V>(m: map[K]V) -> Number { return m |> map.keys |> array.len }
let countAgain = fn<K, V>(m: map[K]V) -> Number { return count(m) }
let items = fn<K>(b: Bag<K>) -> Number { return countAgain(b.items) }
log.info("keys", items(Bag::<String> { items: {"a": 1} }))
`, `[INFO] same 2
[INFO] both 3
[INFO] equal [true, false, true, true]
[INFO] keys 1`)
}

// BUG-42.
func TestGenericFunctionWithTypeArgumentsAsAValue(t *testing.T) {
	expectOutput(t, `import "log"
import "array"
type Point struct {
	x Number
}
let same = fn<T>(v: T) -> T { return v }
let isNil = fn<T>(v: T?) -> Boolean { return v == nil }
let use = fn(f: fn(Number) -> Number) -> Number { return f(4) }
let size = array.len
let g = same::<Number>
let sizeOf = size::<Number>
let noPoint = isNil::<Point>
log.info("g", [g(3), use(same::<Number>), sizeOf([1, 2])])
log.info("nil", [noPoint(nil), noPoint(Point { x: 1 })])
`, `[INFO] g [3, 4, 2]
[INFO] nil [true, false]`)
}

// BUG-43.
func TestGenericFunctionUsesTheVariablesAroundIt(t *testing.T) {
	expectOutput(t, `import "log"
let changes = fn(n: Number) -> [Number] {
	let k = n
	let get = fn<T>(v: T) -> Number { return k }
	let before = get("x")
	k = k + 1
	let again = fn<T>(v: T) -> Number { return get(v) }
	let other = get
	let value = get::<String>
	return [before, get(1), again(true), other(1), value("z")]
}
log.info("changes", changes(1))
let pair = fn<T>(v: T) -> [T] {
	let make = fn<U>(u: U) -> [T] { return [v, v] }
	return make(1)
}
log.info("pair", pair("s"))
let deep = fn(n: Number) -> Number {
	let a = fn<T>(v: T) -> Number {
		let b = fn<U>(u: U) -> Number { return n }
		return b(v) + 1
	}
	return a("q")
}
log.info("deep", deep(5))
let calls = fn(n: Number) -> Number {
	let down = fn<T>(v: T, i: Number) -> Number {
		if (i == 0) {
			return n
		}
		return down(v, i - 1)
	}
	return down("a", 3)
}
log.info("calls", [calls(9), calls(8)])
let inMemo = fn(n: Number) -> [Number] {
	let k = n
	let get = fn<T>(v: T) -> Number { return k }
	let cached = memo fn(i: Number) -> Number { return get(i) + i }
	let a = cached(1)
	k = 5
	return [a, cached(1)]
}
log.info("memo", inMemo(1))
`, `[INFO] changes [1, 2, 2, 2, 2]
[INFO] pair [s, s]
[INFO] deep 6
[INFO] calls [9, 8]
[INFO] memo [2, 6]`)
	expectFailure(t, `let outer = fn<T>(v: T) -> T {
	let inner = fn<T>(u: T) -> Boolean { return v == nil }
	inner(1)
	return v
}
outer(2)
`, "the type parameter 'T' of 'inner' has the name of one around it")
}
