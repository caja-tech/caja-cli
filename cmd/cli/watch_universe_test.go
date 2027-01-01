//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// keptShop is a shop whose rules a test changes.
type keptShop struct {
	name, customer         string
	youngest, highest      int
	revision               int
	isAnyCustomer, isAlone bool
}

func (s keptShop) source(calls string) string {
	known := "known(orders, customers)"
	if s.isAnyCustomer {
		known = "true"
	}
	if s.isAlone {
		known = "array.len(customers) < 2"
	}
	return fmt.Sprintf(`import "array"
import { description, domain, concepts, concept, rules, rule, laws, law, exposeHTTP, exposeMCP } from "@caja/domain"
type Customer struct {
	id Number
	age Number%s
}
type Order struct {
	number Number
	customer Number
}
@description("Revision %d")
const isOldEnough = fn(customer: Customer) -> Boolean { return customer.age >= %d }
const isSmall = fn(order: Order) -> Boolean { return order.number <= %d }
const has = fn(customers: [Customer], id: Number) -> Boolean {
	if (array.len(customers) == 0) { return false }
	if (customers[0].id == id) { return true }
	return has(array.tail(customers), id)
}
const known = fn(orders: [Order], customers: [Customer]) -> Boolean {
	if (array.len(orders) == 0) { return true }
	if (!has(customers, orders[0].customer)) { return false }
	return known(array.tail(orders), customers)
}
const isIn = fn(orders: [Order], number: Number) -> Boolean {
	if (array.len(orders) == 0) { return false }
	if (orders[0].number == number) { return true }
	return isIn(array.tail(orders), number)
}
const customersExist = fn(orders: [Order], customers: [Customer]) -> Boolean { return %s }
const areUnique = fn(orders: [Order]) -> Boolean {
	if (array.len(orders) == 0) { return true }
	if (isIn(array.tail(orders), orders[0].number)) { return false }
	return areUnique(array.tail(orders))
}
const shop = domain("%s") {
	concepts {
		concept(::Customer)
		concept(::Order)
	}
	rules {
		rule(::isOldEnough)
		rule(::isSmall)
	}
	laws {
		law(::customersExist)
		law(::areUnique)
	}
}
%s
`, s.customer, s.revision, s.youngest, s.highest, known, s.name, calls)
}

func (a *liveAgent) use(id int, tool, arguments, want string) {
	a.t.Helper()
	a.send(id, "tools/call", fmt.Sprintf(`{"name":%q,"arguments":%s}`, tool, arguments))
	a.expect(id, want)
}

// TestWatchKeepsUniverse changes the code in every way that matters while an
// agent is connected.
func TestWatchKeepsUniverse(t *testing.T) {
	t.Parallel()
	shop := keptShop{name: "Shop", highest: 100}
	a := connect(t, true, map[string]string{"main.caja": shop.source("exposeMCP(shop)")})
	change := func(change func()) {
		change()
		shop.revision++
		a.write("main.caja", shop.source("exposeMCP(shop)"))
	}
	const both = "{\n  \"Shop.Customer\": [\n    {\"age\":5,\"id\":1},\n    {\"age\":50,\"id\":2}\n  ],\n  \"Shop.Order\": [\n    {\"customer\":2,\"number\":1},\n    {\"customer\":2,\"number\":9}\n  ]\n}"
	a.use(1, "add", `{"Shop.Customer": [{"id": 1, "age": 5}, {"id": 2, "age": 50}]}`, "Added:")
	a.use(2, "add", `{"Shop.Order": [{"number": 1, "customer": 2}, {"number": 9, "customer": 2}]}`, "Added:")
	a.use(3, "universe", "{}", both)

	// A change that has nothing to do with it, and code that is broken.
	change(func() {})
	a.use(4, "universe", "{}", both)
	a.write("main.caja", "nonsense(")
	a.use(5, "universe", "{}", "nothing can be asked until this is fixed")
	change(func() {})
	a.use(6, "universe", "{}", both)

	// A rule refuses two.
	const left = "Left out since the code changed, and not in the universe any more:\n"
	change(func() { shop.youngest, shop.highest = 18, 5 })
	a.use(7, "universe", "{}", "{\n  \"Shop.Customer\": [\n    {\"age\":50,\"id\":2}\n  ],\n  \"Shop.Order\": [\n    {\"customer\":2,\"number\":1}\n  ]\n}\n\n"+left+
		"  Shop.Customer {\"age\":5,\"id\":1}: breaks isOldEnough: Revision 3\n  Shop.Order {\"customer\":2,\"number\":9}: breaks isSmall")
	a.watched.expect("[watch] The changed code refuses 2 instances of the universe. Left out:\n  Shop.Customer {\"age\":5,\"id\":1}: breaks isOldEnough: Revision 3\n  Shop.Order {\"customer\":2,\"number\":9}: breaks isSmall\n")
	// It says so as long as it's true.
	change(func() {})
	a.use(8, "universe", "{}", left+"  Shop.Customer")
	// One of them is valid again.
	change(func() { shop.highest = 100 })
	a.use(9, "universe", "{}", left+"  Shop.Customer {\"age\":5,\"id\":1}: breaks isOldEnough: Revision 5")
	a.watched.expect("[watch] The changed code accepts 1 instance again. Back in the universe.\n")
	change(func() { shop.youngest = 0 })
	a.watched.expect("[watch] The changed code accepts 1 instance again. Back in the universe.\n")

	// The orders need their customers, so without them nothing is left.
	change(func() { shop.youngest = 60 })
	a.use(10, "universe", "{}", "{\n  \"Shop.Customer\": [],\n  \"Shop.Order\": []\n}\n\nThe universe is empty since the code changed, because what is still valid breaks the law customersExist\n\n"+left)
	a.watched.expect("[watch] The changed code refuses 2 instances of the universe. Left out:", "[watch] The universe is empty since the code changed, because what is still valid breaks the law customersExist\nIt comes back if a change makes it valid again.\n")
	change(func() { shop.youngest = 0 })
	a.watched.expect("[watch] The changed code accepts 4 instances again")

	// Another field, so none of the customers fits any more.
	change(func() { shop.customer, shop.isAnyCustomer = "\n\tname String", true })
	a.use(11, "universe", `{"name": "Customer"}`, "  Shop.Customer {\"age\":50,\"id\":2}: name is missing")
	change(func() { shop.customer = "" })
	a.use(12, "universe", "{}", "\"id\":2")

	// What is left out and what came instead can contradict each other.
	change(func() { shop.isAnyCustomer, shop.highest = false, 5 })
	a.use(13, "add", `{"Shop.Order": [{"number": 2, "customer": 1}]}`, "Added:")
	change(func() { shop.isAlone = true })
	a.use(14, "universe", "{}", "The universe is empty since the code changed")
	change(func() { shop.isAlone, shop.highest = false, 100 })
	a.use(15, "universe", `{"name": "Order"}`, "\"number\":9")

	// With another name, it's another universe.
	change(func() { shop.name = "Store" })
	const gone = "The universe of Shop isn't used, because there is no domain with this name any more. It comes back with the name."
	a.use(16, "universe", "{}", "{\n  \"Store.Customer\": [],\n  \"Store.Order\": []\n}\n\n"+gone)
	a.watched.expect("[watch] " + gone)
	change(func() { shop.name = "Shop" })
	a.use(17, "universe", `{"name": "Order"}`, "\"number\":9")

	// A program that somebody kills loses nothing that it has confirmed.
	a.use(18, "add", `{"Shop.Order": [{"number": 77, "customer": 1}]}`, "Added:")
	a.killProgram()
	a.watched.expect("[watch] the program failed")
	a.use(19, "universe", "{}", "It starts again when its source changes")
	change(func() {})
	a.use(20, "universe", `{"name": "Order"}`, "\"number\":77")
	a.hangUp()
}

// killProgram kills the program that caja runs, and not caja.
func (w *watched) killProgram() {
	w.t.Helper()
	output, err := exec.Command("pgrep", "-P", strconv.Itoa(w.command.Process.Pid)).Output()
	if err != nil {
		w.t.Fatal(err)
	}
	for _, field := range strings.Fields(string(output)) {
		id, _ := strconv.Atoi(field)
		if err := syscall.Kill(id, syscall.SIGKILL); err != nil {
			w.t.Fatal(err)
		}
	}
}

type thing struct {
	Concept     string
	ID, Age     int
	Number, For int
}

func (x thing) String() string {
	if x.Concept == "Customer" {
		return fmt.Sprintf(`{"age":%d,"id":%d}`, x.Age, x.ID)
	}
	return fmt.Sprintf(`{"customer":%d,"number":%d}`, x.For, x.Number)
}

// follow says whether these are valid together, without the rules.
func (s keptShop) follow(things []thing) bool {
	ids, numbers := map[int]bool{}, map[int]bool{}
	for _, x := range things {
		if x.Concept == "Customer" {
			ids[x.ID] = true
		}
	}
	for _, x := range things {
		if x.Concept == "Order" {
			if numbers[x.Number] || !ids[x.For] {
				return false
			}
			numbers[x.Number] = true
		}
	}
	return true
}

func (s keptShop) accepts(x thing) bool {
	if x.Concept == "Customer" {
		return x.Age >= s.youngest
	}
	return x.Number <= s.highest
}

// TestWatchRandomChanges changes the rules at random, and adds things in
// between. What is there has to be what a model in Go says.
func TestWatchRandomChanges(t *testing.T) {
	t.Parallel()
	library, err := os.ReadFile(filepath.Join("..", "..", "domain", "index.caja"))
	if err != nil {
		t.Fatal(err)
	}
	address, port := freeAddress(t)
	call := "exposeHTTP(shop, port: " + port + ")"
	shop := keptShop{name: "Shop", highest: 100}
	w := startWatching(t, map[string]string{
		"main.caja":                            shop.source(call),
		"node_modules/@caja/domain/index.caja": string(library),
	}, "run")
	ask := func(path, body string) string {
		t.Helper()
		var last error
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			var response *http.Response
			if body == "" {
				response, last = http.Get("http://" + address + path)
			} else {
				response, last = http.Post("http://"+address+path, "application/json", strings.NewReader(body))
			}
			if last == nil {
				text, _ := io.ReadAll(response.Body)
				response.Body.Close()
				return string(text)
			}
		}
		output, _ := os.ReadFile(w.output)
		t.Fatalf("no answer: %v\n%s", last, output)
		return ""
	}
	random := rand.New(rand.NewSource(3))
	var here, left []thing
	seenLeft, seenEmpty, seenBack := 0, 0, 0
	for round := range 25 {
		for range random.Intn(5) {
			given := []thing{{Concept: "Customer", ID: random.Intn(4), Age: random.Intn(100)}}
			if random.Intn(3) > 0 {
				given = append(given, thing{Concept: "Order", Number: random.Intn(100), For: random.Intn(4)})
			}
			lists := map[string][]json.RawMessage{}
			next, isValid := slices.Clone(here), true
			for _, x := range given {
				lists["Shop."+x.Concept] = append(lists["Shop."+x.Concept], json.RawMessage(x.String()))
				isValid = isValid && shop.accepts(x)
				if !slices.Contains(next, x) {
					next = append(next, x)
				}
			}
			body, _ := json.Marshal(lists)
			isValid = isValid && shop.follow(next)
			if got := ask("/add", string(body)); strings.HasPrefix(got, `{"valid":true`) != isValid {
				t.Fatalf("round %d: adding %s gives %s", round, body, got)
			}
			if isValid {
				here = next
				left = slices.DeleteFunc(left, func(x thing) bool { return slices.Contains(here, x) })
			}
		}
		if random.Intn(5) == 0 {
			w.write("main.caja", "broken(")
			time.Sleep(300 * time.Millisecond)
		}
		shop.youngest, shop.highest = random.Intn(3)*30, 100-random.Intn(3)*30
		shop.revision++
		w.write("main.caja", shop.source(call))
		for deadline := time.Now().Add(20 * time.Second); !strings.Contains(ask("/describe", ""), fmt.Sprintf(`"Revision %d"`, shop.revision)); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the change isn't there")
			}
		}
		sort := func(things []thing) (good, bad []thing) {
			for _, x := range things {
				if shop.accepts(x) {
					good = append(good, x)
				} else {
					bad = append(bad, x)
				}
			}
			return good, bad
		}
		good, bad := sort(here)
		again, still := sort(left)
		switch {
		case shop.follow(slices.Concat(good, again)):
			here, left = slices.Concat(good, again), slices.Concat(bad, still)
			seenBack += len(again)
		case shop.follow(good):
			here, left = good, slices.Concat(bad, still, again)
		default:
			here, left = nil, slices.Concat(bad, still, good, again)
			seenEmpty++
		}
		seenLeft += len(bad)
		var universe map[string][]json.RawMessage
		if err := json.Unmarshal([]byte(ask("/universe", "")), &universe); err != nil {
			t.Fatal(err)
		}
		var got, want []string
		for name, items := range universe {
			for _, item := range items {
				got = append(got, name+string(item))
			}
		}
		for _, x := range here {
			want = append(want, "Shop."+x.Concept+x.String())
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			output, _ := os.ReadFile(w.output)
			t.Fatalf("round %d: there is\n%s\nnot\n%s\n%s", round, strings.Join(got, "\n"), strings.Join(want, "\n"), output)
		}
	}
	if seenLeft < 10 || seenEmpty < 1 || seenBack < 5 {
		t.Errorf("%d left out, %d times empty and %d back, so this tests little", seenLeft, seenEmpty, seenBack)
	}
	_ = w.command.Process.Signal(syscall.SIGTERM)
	_ = w.command.Wait()
}

// TestWatchUniverseFile starts with a file, and exposes the shop in two ways.
func TestWatchUniverseFile(t *testing.T) {
	library, err := os.ReadFile(filepath.Join("..", "..", "domain", "index.caja"))
	if err != nil {
		t.Fatal(err)
	}
	temporary := t.TempDir()
	t.Setenv("TMPDIR", temporary)
	address, port := freeAddress(t)
	calls := "exposeHTTP(shop, port: " + port + ")"
	shop := keptShop{name: "Shop", highest: 100, youngest: 50}
	w := watchQuestion(t, map[string]string{
		"main.caja":                            shop.source(calls),
		"data.json":                            `{"Shop.Customer": [{"id": 1, "age": 20}, {"id": 2, "age": 70}]}`,
		"node_modules/@caja/domain/index.caja": string(library),
	}, []string{"--", "--universe", "data.json"}, "run")
	expect := func(want string) {
		t.Helper()
		var got string
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			response, err := http.Get("http://" + address + "/universe/Customer")
			if err != nil {
				continue
			}
			text, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if got = string(text); got == want {
				return
			}
		}
		output, _ := os.ReadFile(w.output)
		t.Fatalf("got %s, want %s\n%s", got, want, output)
	}
	// Nothing was there yet, so a wrong file is only wrong.
	w.expect("error: --universe data.json: this universe isn't valid:\n  Shop.Customer[0] breaks isOldEnough", "[watch] the program failed")
	calls = "async exposeMCP(shop)\n" + calls
	shop.youngest = 0
	w.write("main.caja", shop.source(calls))
	expect(`{"Shop.Customer":[{"age":20,"id":1},{"age":70,"id":2}]}`)
	// From now on, the universe counts and not the file.
	shop.youngest = 50
	w.write("main.caja", shop.source(calls))
	expect(`{"Shop.Customer":[{"age":70,"id":2}]}`)
	// Both ways share it, so it's only said once.
	w.expect("[watch] The changed code refuses 1 instance of the universe. Left out:")
	w.stop(syscall.SIGTERM)
	if found, _ := filepath.Glob(filepath.Join(temporary, "caja-*")); len(found) > 0 {
		t.Errorf("these are left behind: %v", found)
	}
}
