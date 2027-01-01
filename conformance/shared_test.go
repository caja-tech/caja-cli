package conformance

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// bookingServer lets many book the same seats, and count how often they did.
const bookingServer = `import "shared"
import "http"
import "array"
import "cast"
type Seat struct {
	number String
	person String
}
type Hall struct {
	seats [Seat]
	requests Number
}
const hall = shared.new(Hall { seats: [Seat { number: "0", person: "nobody" }], requests: 0 })
const isTaken = fn(seats: [Seat], number: String, from: Number) -> Boolean {
	if (from == array.len(seats)) { return false }
	if (seats[from].number == number) { return true }
	return isTaken(seats, number, from + 1)
}
const count = fn(n: Number) -> Number {
	if (n == 0) { return 0 }
	return count(n - 1)
}
const router = http.newRouter()
router.use(http.reportErrors(0.3))
router.post("/book/:number/:person", fn(req: http.Request) -> http.Response {
	const seat = Seat { number: req.pathParams["number"], person: req.pathParams["person"] }
	const now = shared.update(hall, fn(old: Hall) -> Hall {
		let next = old
		next.requests = next.requests + 1
		if (!isTaken(old.seats, seat.number, 0)) {
			next.seats = array.push(old.seats, seat)
		}
		return next
	})
	return http.ok("${array.len(now.seats) > 0}")
})
router.post("/fail", fn(req: http.Request) -> http.Response {
	const none: [Number] = []
	shared.update(hall, fn(old: Hall) -> Hall { return Hall { seats: [], requests: none[0] } })
	return http.ok("")
})
router.post("/slow", fn(req: http.Request) -> http.Response {
	shared.update(hall, fn(old: Hall) -> Hall { return Hall { seats: [], requests: count(1000000000) } })
	return http.ok("")
})
router.get("/hall", fn(req: http.Request) -> http.Response { return http.json(200, shared.read(hall)) })
http.listen(router, 8080)
`

// TestSharedByThreads changes one value from all threads of a server at the same
// time. No change may get lost, and none may see a value that isn't the last.
func TestSharedByThreads(t *testing.T) {
	const seats, persons = 100, 8
	for _, threads := range []string{"1", "4", "16"} {
		t.Run(threads+" threads", func(t *testing.T) {
			s := start(t, t.TempDir(), bookingServer, "CAJA_THREADS="+threads)
			want := map[string]int{"200 true": seats * persons}
			got := map[string]int{}
			// Not all at once, since each has a time limit.
			for person := range persons {
				for answer, count := range askManyWith(s, "POST", seats, func(i int) string {
					return fmt.Sprintf("/book/%d/%d", 1+(i+person*seats/2)%seats, person)
				}) {
					got[answer] += count
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("got %v, want %v", got, want)
			}
			checkHall(t, s, seats+1, seats*persons)
		})
	}
}

// TestFailedUpdates checks that an update that fails or takes too long changes
// nothing, and that others get their turn.
func TestFailedUpdates(t *testing.T) {
	for _, threads := range []string{"1", "4"} {
		t.Run(threads+" threads", func(t *testing.T) {
			t.Parallel()
			s := start(t, t.TempDir(), bookingServer, "CAJA_THREADS="+threads)
			for range 3 {
				answers := askManyWith(s, "POST", 6, func(i int) string {
					return []string{"/fail", "/slow"}[i%2]
				})
				for answer := range answers {
					if !strings.Contains(answer, "index out of range") && !strings.Contains(answer, "it took longer than") {
						t.Errorf("got %q", answer)
					}
				}
			}
			s.expect("POST", "/book/1/ada", 200, "true")
			checkHall(t, s, 2, 1)
		})
	}
}

func checkHall(t *testing.T, s *server, seats, requests int) {
	t.Helper()
	_, body := s.ask("GET", "/hall")
	var hall struct {
		Seats    []struct{ Number, Person string }
		Requests int
	}
	if err := json.Unmarshal([]byte(body), &hall); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	different := map[string]bool{}
	for _, seat := range hall.Seats {
		different[seat.Number] = true
	}
	if len(hall.Seats) != seats || len(different) != seats || hall.Requests != requests {
		t.Errorf("got %d seats, %d of them different, and %d requests; want %d and %d", len(hall.Seats), len(different), hall.Requests, seats, requests)
	}
}

func TestRefusedShared(t *testing.T) {
	const start = "import \"shared\"\nimport \"log\"\nconst n = shared.new(1)\n"
	const useless = "is a shared value, so only shared.read and shared.update can use it. Suggestion: write shared.read(n) for its value"
	const place = "shared.new only gives the value of a constant at the top level"
	for name, test := range map[string]struct{ source, want string }{
		"in a variable":         {"let m = shared.new(1)", "[Line 4, Column 19] semantic error: " + place},
		"in a function":         {"const f = fn() -> Number {\n\tconst m = shared.new(1)\n\treturn 1\n}", "[Line 5, Column 22] semantic error: " + place},
		"in a block":            {"if (true) { const m = shared.new(1) }", place},
		"in an array":           {"const m = [shared.new(1)]", place},
		"logged":                {"log.info(\"n\", n)", "[Line 4, Column 15] semantic error: 'n' " + useless},
		"in a text":             {"log.info(\"n\", \"${n}\")", useless},
		"another name":          {"const m = n", useless},
		"passed on":             {"const f = fn<T>(v: T) -> T { return v }\nshared.read(f(n))", useless},
		"compared":              {"const m = n == n", useless},
		"a list of nothing":     {"const m = shared.new([])", "type error: the type of a shared value has to be known, but this is [Any]. Suggestion: write the type as in shared.new::<[Number]>([])"},
		"nil":                   {"const m = shared.new(nil)", "the type of a shared value has to be known"},
		"a function":            {"const m = shared.new(fn() -> Number { return 1 })", "a shared value can only be data, and fn() -> Number isn't"},
		"a function inside":     {"type A struct {\n\tf fn() -> Number\n}\nconst m = shared.new([A { f: fn() -> Number { return 1 } }])", "a shared value can only be data, and fn() -> Number isn't"},
		"another type":          {"const m = shared.new::<[Number]>([\"a\"])", "type error: cannot assign [String] to [Number]"},
		"an unknown type":       {"const m = shared.new::<Zebra>(1)", "cannot resolve type name for Zebra"},
		"reading a number":      {"shared.read(1)", "first argument to 'read' must be a shared value, got Number"},
		"updating with a value": {"shared.update(n, 2)", "second argument to 'update' must be fn(value: Number) -> Number, got Number"},
		"a function of texts":   {"shared.update(n, fn(s: String) -> String { return s })", "second argument to 'update' must be fn(value: Number) -> Number, got fn(s: String) -> String"},
		"an update of another":  {"shared.update(n, fn(old: Number) -> String { return \"\" })", "second argument to 'update' must be"},
		"without a function":    {"shared.update(n)", "arity error: expected 2 arguments for 'update', got 1"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := refusal(t, map[string]string{"main.caja": start + test.source}); !strings.Contains(got, test.want) {
				t.Errorf("got\n%s\nwant\n%s", got, test.want)
			}
		})
	}
}

// TestUpdatesOnlyCompute gives shared.update functions that do more, directly
// and through others.
func TestUpdatesOnlyCompute(t *testing.T) {
	const start = "import \"shared\"\nimport \"time\"\nimport \"log\"\nconst n = shared.new(1)\nconst noisy = fn(old: Number) -> Number {\n\tlog.info(\"old\", old)\n\treturn old\n}\nconst plain = fn(old: Number) -> Number { return old }\n"
	const message = "the function of shared.update can only compute, because others wait for it, but it needs "
	for name, test := range map[string]struct{ source, want string }{
		"log":           {"shared.update(n, noisy)", message + "'log' at main.caja:6 (main.caja:10)"},
		"log elsewhere": {"shared.update(n, fn(old: Number) -> Number { return noisy(old) })", message + "'log' at main.caja:6 (main.caja:10)"},
		"another value": {"const m = shared.new(1)\nshared.update(n, fn(old: Number) -> Number { return shared.read(m) })", message + "'shared' at main.caja:11 (main.caja:11)"},
		"an update":     {"shared.update(n, fn(old: Number) -> Number { return shared.update(n, plain) })", message + "'shared' at main.caja:10 (main.caja:10)"},
		"in a task":     {"shared.update(n, fn(old: Number) -> Number {\n\tconst t = async noisy(old)\n\tconst r = unwrap t\n\treturn r\n})", message + "'log' at main.caja:6 (main.caja:10)"},
		"sleeping":      {"shared.update(n, fn(old: Number) -> Number {\n\ttime.sleep(time.seconds(1))\n\treturn old\n})", message + "time.sleep at main.caja:11 (main.caja:10)"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := compileWithDomains(t, t.TempDir(), map[string]string{"main.caja": start + test.source})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want %s", err, test.want)
			}
		})
	}
}

// TestSharedInDomains checks that nothing a domain answers with can depend on
// shared memory, and that the rest of the program can still have it.
func TestSharedInDomains(t *testing.T) {
	source := func(limit string) string {
		return domainImports + `import "shared"
type Order struct {
	id Number
}
const limit = shared.new(3)
const isSmall = fn(order: Order) -> Boolean { return order.id < ` + limit + ` }
const shop = domain("Shop") {
	concepts { concept(::Order) }
	rules { rule(::isSmall) }
}
`
	}
	const want = "'isSmall' is a part of a domain, so it must only calculate, but it needs 'shared' at main.caja:7 (main.caja:10)"
	_, err := compileWithDomains(t, t.TempDir(), map[string]string{"main.caja": source("shared.read(limit)")})
	if err == nil || err.Error() != want {
		t.Errorf("got %v, want %s", err, want)
	}
	o := newOracle(t, map[string]string{"main.caja": source("3")})
	o.expect(0, "Valid. It follows 1 rule.", "verify", "Order", `{"id": 1}`)
}
