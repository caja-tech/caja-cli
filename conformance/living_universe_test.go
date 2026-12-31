//go:build unix

package conformance

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// livingShop is the shop of universe_test.go, which others can add to.
func livingShop(calls string) map[string]string {
	return map[string]string{"main.caja": exposing(shopWithLaws, calls)}
}

func customer(id, age int) string { return fmt.Sprintf(`{"age":%d,"id":%d}`, age, id) }

func order(number, customer int, amounts ...int) string {
	items := make([]string, len(amounts))
	for i, amount := range amounts {
		items[i] = fmt.Sprintf(`{"amount":%d,"product":"pen"}`, amount)
	}
	return fmt.Sprintf(`{"customer":%d,"gift":null,"items":[%s],"named":{},"number":%d}`, customer, strings.Join(items, ","), number)
}

func addition(customers, orders []string) string {
	return fmt.Sprintf(`{"Shop.Customer":[%s],"Shop.Sales.Order":[%s]}`, strings.Join(customers, ","), strings.Join(orders, ","))
}

// shopModel does what the shop should do, in Go.
type shopModel struct{ customers, orders []string }

// add returns whether the shop has to accept it, and what is new.
func (m *shopModel) add(customers, orders []string) (isValid bool, newCustomers, newOrders int) {
	next := *m
	extend := func(to, items []string) []string {
		to = to[:len(to):len(to)]
		for _, item := range items {
			isThere := false
			for _, other := range to {
				isThere = isThere || other == item
			}
			if !isThere {
				to = append(to, item)
			}
		}
		return to
	}
	next.customers, next.orders = extend(m.customers, customers), extend(m.orders, orders)
	ids, numbers := map[int]bool{}, map[int]bool{}
	for _, text := range next.customers {
		var c struct{ ID, Age int }
		_ = json.Unmarshal([]byte(text), &c)
		if c.Age < 0 {
			return false, 0, 0
		}
		ids[c.ID] = true
	}
	for _, text := range next.orders {
		var o struct {
			Number, Customer int
			Items            []struct{ Amount int }
		}
		_ = json.Unmarshal([]byte(text), &o)
		if len(o.Items) == 0 || numbers[o.Number] || !ids[o.Customer] {
			return false, 0, 0
		}
		for _, item := range o.Items {
			if item.Amount > 100 {
				return false, 0, 0
			}
		}
		numbers[o.Number] = true
	}
	newCustomers, newOrders = len(next.customers)-len(m.customers), len(next.orders)-len(m.orders)
	*m = next
	return true, newCustomers, newOrders
}

// TestSameUniverse makes the same random additions in all three ways, and
// compares each answer with what the shop should do.
func TestSameUniverse(t *testing.T) {
	folder := t.TempDir()
	o := newOracle(t, livingShop("exposeMCP(shop)"))
	served := newOracle(t, livingShop("exposeHTTP(shop)"))
	a, plain, overMCP := newAgent(o, true), newSite(served), newSite(served)
	random := rand.New(rand.NewSource(5))
	var model shopModel
	accepted := 0
	for i := range 80 {
		var customers, orders []string
		for range random.Intn(3) {
			customers = append(customers, customer(random.Intn(6), random.Intn(12)-1))
		}
		for range random.Intn(3) {
			amounts := make([]int, min(random.Intn(6), 2))
			for i := range amounts {
				amounts[i] = 1 + random.Intn(110)
			}
			orders = append(orders, order(i/2+random.Intn(3), random.Intn(6), amounts...))
		}
		given := addition(customers, orders)
		isValid, newCustomers, newOrders := model.add(customers, orders)
		_, text, _ := plain.request("POST", "/add", given)
		answer := decoded(t, text).(map[string]any)
		if answer["valid"] != isValid {
			t.Fatalf("addition %d: %s gives %s", i, given, text)
		}
		if isValid {
			accepted++
			want := map[string]any{}
			if newCustomers > 0 {
				want["Shop.Customer"] = float64(newCustomers)
			}
			if newOrders > 0 {
				want["Shop.Sales.Order"] = float64(newOrders)
			}
			if !reflect.DeepEqual(answer["added"], want) {
				t.Fatalf("addition %d: %s gives %s", i, given, text)
			}
		}
		if _, _, got := overMCP.useTool("add", given); !reflect.DeepEqual(got, any(answer)) {
			t.Fatalf("addition %d: /mcp gives %v, and /add gives %s", i, got, text)
		}
		result := a.ask("tools/call", fmt.Sprintf(`{"name":"add","arguments":%s}`, given)).Result
		if got := result["structuredContent"]; !reflect.DeepEqual(got, any(answer)) {
			t.Fatalf("addition %d: the agent gets %v, and /add gives %s", i, got, text)
		}
	}
	if accepted < 15 || accepted > 65 || len(model.orders) < 5 {
		t.Errorf("%d of 80 were valid, with %d orders, so this tests little", accepted, len(model.orders))
	}

	want := addition(model.customers, model.orders)
	plain.expect(200, want, "GET", "/universe", "")
	overMCP.expect(200, want, "GET", "/universe", "")
	plain.expect(200, `{"Shop.Customer":[`+strings.Join(model.customers, ",")+`]}`, "GET", "/universe/Customer", "")
	shown := a.ask("tools/call", `{"name":"universe","arguments":{"count":1000}}`).Result["structuredContent"].(map[string]any)
	if !reflect.DeepEqual(shown["universe"], decoded(t, want)) {
		t.Errorf("the agent sees %v, not %s", shown["universe"], want)
	}

	// What was saved is a start for others, with or without its spaces.
	file := filepath.Join(folder, "saved.json")
	saved, _ := o.askUniverse(want)
	saved, _, _ = strings.Cut(saved, "\nNot checked")
	for _, text := range []string{want, saved} {
		if err := os.WriteFile(file, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
		newSiteWith(served, []string{"--universe", file}).expect(200, want, "GET", "/universe", "")
	}
}

// TestUniverseOfMany lets many agents add at the same time what contradicts each
// other. Every state in between has to be valid.
func TestUniverseOfMany(t *testing.T) {
	o := newOracle(t, livingShop("async exposeMCP(shop)\nexposeHTTP(shop)"))
	const agents, rounds = 8, 12
	s := newSite(o, "CAJA_THREADS=8")
	s.expect(200, `{"valid":true,"added":{"Shop.Customer":2},"repeated":[],"unchecked":[{"description":null,"domain":"Shop","name":"isOldEnough","needs":"customer: Customer, order: Order"}]}`,
		"POST", "/add", addition([]string{customer(1, 20), customer(2, 30)}, nil))
	accepted := make([]int, rounds)
	var mutex sync.Mutex
	var group sync.WaitGroup
	for agent := range agents {
		group.Go(func() {
			for round := range rounds {
				// The same number, and something else in each.
				given := addition(nil, []string{order(round, 1+agent%2, 1+agent)})
				var answer map[string]any
				if agent%2 == 0 {
					_, text, _ := s.request("POST", "/add", given)
					answer, _ = decoded(t, text).(map[string]any)
				} else {
					_, _, data := s.useTool("add", given)
					answer, _ = data.(map[string]any)
				}
				if answer["valid"] == true {
					mutex.Lock()
					accepted[round]++
					mutex.Unlock()
				}
				if _, text, _ := s.request("GET", "/universe", ""); agent == 0 {
					if got, code := o.askUniverse(text); code != 0 {
						t.Errorf("a universe in between isn't valid: %s", got)
					}
				}
			}
		})
	}
	group.Wait()
	for round, count := range accepted {
		if count != 1 {
			t.Errorf("%d agents could add order %d", count, round)
		}
	}
	_, text, _ := s.request("GET", "/universe/Order", "")
	if got := decoded(t, text).(map[string]any)["Shop.Sales.Order"].([]any); len(got) != rounds {
		t.Errorf("there are %d orders, not %d", len(got), rounds)
	}
}

// TestUniverseTools checks what agents read.
func TestUniverseTools(t *testing.T) {
	a := newAgent(newOracle(t, livingShop("exposeMCP(shop)")), false)
	const unchecked = "\n\nNot checked, because it needs something else:\n  isOldEnough(customer: Customer, order: Order)"
	a.call("universe", "{}", "{\n  \"Shop.Customer\": [],\n  \"Shop.Sales.Order\": []\n}", false)
	a.call("add", "{}", "Nothing is new."+unchecked, false)
	a.call("add", addition([]string{customer(1, 20), customer(2, 20), customer(1, 20), customer(3, 20)}, []string{order(1, 3, 5)}),
		"Added:\n  3 of Shop.Customer\n  1 of Shop.Sales.Order\n\nThere already:\n  Shop.Customer[2]"+unchecked, false)
	a.call("add", addition([]string{customer(2, 20)}, []string{order(1, 3, 5)}),
		"Nothing is new.\n\nThere already:\n  Shop.Customer[0]\n  Shop.Sales.Order[0]"+unchecked, false)
	a.call("add", addition([]string{customer(4, 20)}, []string{order(1, 9, 5)}), `Nothing was added, because this isn't valid:
  It breaks the law customersExist: Each order is by a customer that exists
  It breaks the law ordersAreUnique: No two orders have the same number`+unchecked, false)
	a.call("add", addition([]string{customer(4, 20)}, []string{order(1, 9, 101)}), `Nothing was added, because this isn't valid:
  Shop.Sales.Order[0].items[0] breaks isSmall: Nobody orders more than 100 of a product

The laws weren't checked, because they may rely on the rules.`+unchecked, false)
	a.call("add", `{"Customer": []}`, "error: this universe has instances of 'Customer', but there is no concept with this full name. There is: Shop.Customer, Shop.Sales.Order", true)
	a.call("add", `{"Shop.Customer": [{"id": 5}]}`, "error: this universe has data that doesn't fit:\n  Shop.Customer[0]: age is missing", true)

	const first = "{\n  \"Shop.Customer\": [\n    "
	a.call("universe", `{"name": "Customer", "count": 2}`, first+customer(1, 20)+",\n    "+customer(2, 20)+"\n  ]\n}\nShop.Customer has 3, and this shows 0 to 1. For more, ask with name: \"Shop.Customer\" and from: 2.", false)
	data := a.call("universe", `{"name": "Shop.Customer", "from": 2}`, first+customer(3, 20)+"\n  ]\n}\nShop.Customer has 3, and this shows 2 to 2.", false)
	if want := decoded(t, `{"universe":{"Shop.Customer":[`+customer(3, 20)+`]},"from":2,"total":{"Shop.Customer":3}}`); !reflect.DeepEqual(data, want) {
		t.Errorf("got the data %v", data)
	}
	a.call("universe", `{"name": "Order", "from": 9}`, "{\n  \"Shop.Sales.Order\": []\n}\nShop.Sales.Order has 1, and this shows none of them.", false)
	a.call("universe", `{"name": "Bill"}`, "error: there is no concept called 'Bill'. There is: Customer, Order", true)
	a.call("universe", `{"from": -1}`, "error: from: -1 isn't a valid Position", true)
}

// TestStartWithUniverse gives programs files that they have to refuse.
func TestStartWithUniverse(t *testing.T) {
	folder := t.TempDir()
	served := newOracle(t, livingShop("exposeHTTP(shop)"))
	file := filepath.Join(folder, "data.json")
	const unchecked = "\n\nNot checked, because it needs something else:\n  isOldEnough(customer: Customer, order: Order)\n"
	for given, want := range map[string]string{
		addition([]string{customer(1, -1)}, nil): "this universe isn't valid:\n  Shop.Customer[0] breaks isBorn\n\nThe laws weren't checked, because they may rely on the rules." + unchecked,
		addition(nil, []string{order(1, 1, 5)}):  "this universe isn't valid:\n  It breaks the law customersExist: Each order is by a customer that exists" + unchecked,
		`{"Shop.Customer": [{"id": 1}]}`:         "this universe has data that doesn't fit:\n  Shop.Customer[0]: age is missing\n",
		"":                                       "this universe can't be read: invalid JSON: expected a value at line 1, column 1\n",
		addition(manyCustomers(100001), nil):     "a universe can have 100000 instances, but with these it would have 100001\n",
	} {
		if err := os.WriteFile(file, []byte(given), 0644); err != nil {
			t.Fatal(err)
		}
		if got, code := served.ask("", "--universe", file); code != 1 || got != "error: --universe "+file+": "+want {
			t.Errorf("%.100s gives code %d and\n%s\nnot\n%s", given, code, got, want)
		}
	}
	silent := newOracle(t, map[string]string{"main.caja": shopWithLaws})
	silent.expect(2, "error: this program has no option '--universe'. It takes none", "--universe", file)
}

func manyCustomers(count int) []string {
	customers := make([]string, count)
	for i := range customers {
		customers[i] = customer(i, 20)
	}
	return customers
}

// TestLawsInTurn has laws that start tasks, use the clock, fail or take too
// long. None of that may keep others from adding.
func TestLawsInTurn(t *testing.T) {
	source := universeImports + `import "date"
type A struct { n Number }
type B struct { n Number }
type C struct { n Number }
const numberOf = fn(a: A) -> Number { return a.n }
const areSmall = fn(numbers: [Number]) -> Boolean { return array.len(numbers) == 0 or (numbers[0] < 100 and areSmall(array.tail(numbers))) }
const allSmall = fn(all: [A]) -> Boolean { return areSmall(all |>> numberOf) and date.year(date.today()) > 2000 }
const divides = fn(all: [B]) -> Boolean { return array.len(all) == 0 or 1 / all[0].n > 0 }
const count = fn(n: Number) -> Number {
	if (n == 0) { return 0 }
	return count(n - 1)
}
const endless = fn(all: [C]) -> Boolean { return array.len(all) == 0 or count(1000000000) == 0 }
const d = domain("D") {
	concepts {
		concept(::A)
		concept(::B)
		concept(::C)
	}
	laws {
		law(::allSmall)
		law(::divides)
		law(::endless)
	}
}
`
	s := newSite(newOracle(t, map[string]string{"main.caja": exposing(source, "exposeHTTP(d, timeoutSeconds: 0.3)")}))
	for range 2 {
		for path, want := range map[string]string{`{"D.A":[{"n":1}],"D.B":[{"n":0}]}`: "division by zero", `{"D.A":[{"n":1}],"D.C":[{"n":0}]}`: "it took longer than the time limit of 0.3 seconds"} {
			if status, text, _ := s.request("POST", "/add", path); status != 500 || !strings.Contains(text, want) {
				t.Errorf("%s gives %d %s", path, status, text)
			}
		}
	}
	s.fails = true
	s.expect(200, `{"D.A":[],"D.B":[],"D.C":[]}`, "GET", "/universe", "")
	s.expect(200, `{"valid":true,"added":{"D.A":1,"D.B":1},"repeated":[],"unchecked":[]}`, "POST", "/add", `{"D.A":[{"n":1}],"D.B":[{"n":2}]}`)
	s.expect(200, `{"valid":false,"broken":[{"description":null,"domain":"D","name":"allSmall","where":null}],"unchecked":[]}`, "POST", "/add", `{"D.A":[{"n":100}]}`)
	s.expect(200, `{"D.A":[{"n":1}],"D.B":[{"n":2}],"D.C":[]}`, "GET", "/universe", "")
}
