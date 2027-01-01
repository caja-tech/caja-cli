package conformance

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// readingTypes has every kind of type that JSON can have, and constraints
// inside of everything that can hold them.
const readingTypes = `import "log"
import "http"
import "time"
import "array"
define Positive constraints Number with: fn(n: Number) -> Boolean { return n > 0 }
define Small constraints Positive with: fn(n: Number) -> Boolean { return n < 1000 }
enum Size { Tiny = "tiny", Big = "a \"big\" one", Huge = "huge" }
define Usual constraints Size with: fn(s: Size) -> Boolean { return s != Size.Huge }
type Leaf struct {
	id Small
	day Date
	size Usual
}
define Good constraints Leaf with: fn(l: Leaf) -> Boolean { return l.id != 13 }
type Circle struct { radius Positive }
type Square struct {
	side Positive
	tags [Usual]
}
union Form = Circle | Square
type Box<T> struct { item T }
type Node struct {
	leaves [Good]
	stock map[Usual]Small
	numbered map[Small]Good
	forms map[String]Form
	form Form?
	nested [[Positive?]]
	box Box<Good>
	children [Node]
	note String?
	yes Boolean
	at time.Instant
	wait time.Duration
}
const each = fn(texts: [String], i: Number) -> Number {
	if (i == array.len(texts)) { return 0 }
	let read = (::Node).read(texts[i])
	if (read.problem != nil) {
		log.info("problem", read.problem)
	} else {
		log.info("value", http.toJSON(read.value))
	}
	return each(texts, i + 1)
}
`

// example makes random JSON for the types above. If it reaches the part with
// the number broken, that gets a value that doesn't fit, and problem says how
// the message about it must start.
type example struct {
	*rand.Rand
	parts, broken int
	problem       string
}

func (e *example) isBroken(problem string) bool {
	e.parts++
	if e.parts != e.broken {
		return false
	}
	e.problem = strings.TrimPrefix(problem, ".")
	return true
}

func (e *example) list(at string, item func(at string) any) []any {
	items := []any{}
	for i := range e.IntN(3) {
		items = append(items, item(fmt.Sprintf("%s[%d]", at, i)))
	}
	return items
}

func (e *example) text() string {
	letters := []rune("ab \"\\\n\t<&é漢😀\u2028\x01")
	var b strings.Builder
	for range e.IntN(6) {
		b.WriteRune(letters[e.IntN(len(letters))])
	}
	return b.String()
}

// number has up to 34 digits, without zeros at the end.
func (e *example) number(digits int) json.Number {
	var b strings.Builder
	for range digits {
		b.WriteByte(byte('1' + e.IntN(9)))
	}
	text := b.String()
	if point := e.IntN(digits); point > 0 {
		text = text[:point] + "." + text[point:]
	}
	return json.Number(text)
}

func (e *example) positive(at string) any {
	if e.isBroken(at + ": 0 isn't a valid Positive") {
		return 0
	}
	if e.isBroken(at + ": expected a Number, got a String") {
		return "1"
	}
	return e.number(1 + e.IntN(34))
}

func (e *example) small(at string) any {
	if e.isBroken(at + ": 1000.5 isn't a valid Small") {
		return json.Number("1000.5")
	}
	if e.isBroken(at + ": -1 isn't a valid Positive") {
		return -1
	}
	return json.Number(fmt.Sprintf("%d.%d", 100+e.IntN(900), 1+e.IntN(9)))
}

func (e *example) size(at string) any {
	if e.isBroken(at + `: "huge" isn't a valid Usual`) {
		return "huge"
	}
	if e.isBroken(at + `: "other" isn't a Size. It can be "tiny", "a "big" one", "huge"`) {
		return "other"
	}
	return []string{"tiny", `a "big" one`}[e.IntN(2)]
}

func (e *example) leaf(at string) any {
	if e.isBroken(at + ": an object isn't a valid Good") {
		return map[string]any{"id": 13, "day": "2026-12-28", "size": "tiny"}
	}
	if e.isBroken(at + ": id is missing") {
		return map[string]any{"day": "2026-12-28", "size": "tiny"}
	}
	day := "2024-02-29"
	if e.isBroken(at + `.day: "2026-02-29" isn't a Date.`) {
		day = "2026-02-29"
	}
	return map[string]any{"id": e.small(at + ".id"), "day": day, "size": e.size(at + ".size")}
}

func (e *example) form(at string) any {
	if e.isBroken(at + ": it isn't a Form: as a Circle, ") {
		return map[string]any{"radius": 1, "side": 2, "tags": []any{}}
	}
	// What is wrong inside is a reason for not being a Form.
	inside, earlier := at+": it isn't a Form: ", e.problem
	var form map[string]any
	if e.IntN(2) == 0 {
		form = map[string]any{"radius": e.positive("")}
	} else {
		form = map[string]any{"side": e.positive(""), "tags": e.list("", e.size)}
	}
	if e.problem != earlier {
		e.problem = strings.TrimPrefix(inside, ".")
	}
	return form
}

func (e *example) maybe(value func(at string) any, at string) any {
	if e.IntN(3) == 0 {
		return nil
	}
	return value(at)
}

func (e *example) node(at string, depth int) any {
	node := map[string]any{
		"leaves":   e.list(at+".leaves", e.leaf),
		"stock":    map[string]any{},
		"numbered": map[string]any{},
		"forms":    map[string]any{},
		"form":     e.maybe(e.form, at+".form"),
		"nested": e.list(at+".nested", func(at string) any {
			return e.list(at, func(at string) any { return e.maybe(e.positive, at) })
		}),
		"box":      map[string]any{"item": e.leaf(at + ".box.item")},
		"children": []any{},
		"note":     e.maybe(func(string) any { return e.text() }, at),
		"yes":      e.IntN(2) == 0,
		"at":       "2026-12-28T13:40:00.000000001Z",
		"wait":     e.IntN(1e9),
	}
	if e.IntN(2) == 0 {
		size := e.size(at + ".stock").(string)
		if isKey := size == "huge" || size == "other"; isKey {
			// The step before the problem has the key.
			e.problem = strings.Replace(e.problem, "stock:", fmt.Sprintf(`stock["%s"]:`, size), 1)
			node["stock"] = map[string]any{size: 1}
		} else {
			node["stock"] = map[string]any{size: e.small(at + `.stock["` + size + `"]`)}
		}
	}
	if e.IntN(2) == 0 {
		key := strconv.Itoa(1 + e.IntN(999))
		if e.isBroken(at + `.numbered["1.0"]: this key isn't a Number`) {
			key = "1.0"
		} else if e.isBroken(at + `.numbered["1000"]: 1000 isn't a valid Small`) {
			key = "1000"
		}
		value := any(map[string]any{"id": 1, "day": "2026-12-28", "size": "tiny"})
		if key != "1.0" && key != "1000" {
			value = e.leaf(at + `.numbered["` + key + `"]`)
		}
		node["numbered"] = map[string]any{key: value}
	}
	for i := range e.IntN(3) {
		key := fmt.Sprint("key", i)
		node["forms"].(map[string]any)[key] = e.form(at + `.forms["` + key + `"]`)
	}
	if e.isBroken(before(at) + "Node has no 'extra'") {
		node["extra"] = nil
	}
	if e.isBroken(before(at) + "note is missing") {
		delete(node, "note")
	}
	if depth < 2 {
		node["children"] = e.list(at+".children", func(at string) any { return e.node(at, depth+1) })
	}
	return node
}

func before(at string) string {
	if at == "" {
		return ""
	}
	return at + ": "
}

// TestReadingRandomValues checks that every value comes back as it was, and
// that one thing that doesn't fit is found, wherever it is.
func TestReadingRandomValues(t *testing.T) {
	const values, seed = 400, 7
	random := rand.New(rand.NewPCG(seed, seed))
	var texts, wanted []string
	for i := range values {
		first := random.Uint64()
		again := func(broken int) (*example, string) {
			e := &example{Rand: rand.New(rand.NewPCG(first, first)), broken: broken}
			var b strings.Builder
			encoder := json.NewEncoder(&b)
			if err := encoder.Encode(e.node("", 0)); err != nil {
				t.Fatal(err)
			}
			return e, strings.TrimSpace(b.String())
		}
		e, text := again(0)
		if i%2 == 1 {
			// Other values can follow from the broken one, so it may not get there.
			e, text = again(1 + random.IntN(e.parts))
		}
		texts, wanted = append(texts, text), append(wanted, e.problem)
	}
	var source strings.Builder
	source.WriteString(readingTypes + "each([\n")
	for _, text := range texts {
		source.WriteString("\t\"" + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(text) + "\",\n")
	}
	source.WriteString("], 0)\n")

	output, stderr, err := runSource(t, t.TempDir(), source.String())
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != values {
		t.Fatalf("got %d lines, want %d:\n%.3000s", len(lines), values, output)
	}
	broken := 0
	for i, line := range lines {
		if wanted[i] != "" {
			broken++
			problem, ok := strings.CutPrefix(line, "[INFO] problem ")
			if !ok || !strings.HasPrefix(problem, wanted[i]) {
				t.Errorf("reading %s\ngives %s\nwant the problem %s", texts[i], line, wanted[i])
			}
			continue
		}
		value, ok := strings.CutPrefix(line, "[INFO] value ")
		if !ok || !reflect.DeepEqual(decode(t, value), decode(t, texts[i])) {
			t.Errorf("reading %s\ngives %s", texts[i], line)
		}
	}
	if broken < values/3 {
		t.Errorf("only %d values were broken", broken)
	}
}

func decode(t *testing.T, text string) (value any) {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("%v in %s", err, text)
	}
	return value
}
