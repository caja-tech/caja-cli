package conformance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const universeImports = "import \"array\"\nimport { description, domain, subdomain, concepts, concept, rules, rule, laws, law } from \"@caja/domain\"\n"

// shopWithLaws has rules about instances, about parts of them, and about more
// than that, and laws in two domains.
const shopWithLaws = universeImports + `type Customer struct {
	id Number
	age Number
}
type Item struct {
	product String
	amount Number
}
type Order struct {
	number Number
	customer Number
	items [Item]
	gift Item?
	named map[String]Item
}
const isBorn = fn(customer: Customer) -> Boolean { return customer.age >= 0 }
const isOldEnough = fn(customer: Customer, order: Order) -> Boolean { return customer.age >= 18 }
@description("Nobody orders more than 100 of a product")
const isSmall = fn(item: Item) -> Boolean { return item.amount <= 100 }
const hasItems = fn(order: Order) -> Boolean { return array.len(order.items) > 0 }

const count = fn(orders: [Order], number: Number) -> Number {
	if (array.len(orders) == 0) { return 0 }
	return count(array.tail(orders), number) + if (orders[0].number == number) { 1 } else { 0 }
}
const isKnown = fn(customers: [Customer], id: Number) -> Boolean {
	if (array.len(customers) == 0) { return false }
	return customers[0].id == id or isKnown(array.tail(customers), id)
}
const areUnique = fn(orders: [Order], all: [Order]) -> Boolean {
	if (array.len(orders) == 0) { return true }
	return count(all, orders[0].number) == 1 and areUnique(array.tail(orders), all)
}
@description("No two orders have the same number")
const ordersAreUnique = fn(orders: [Order]) -> Boolean { return areUnique(orders, orders) }
@description("Each order is by a customer that exists")
const customersExist = fn(orders: [Order], customers: [Customer]) -> Boolean {
	if (array.len(orders) == 0) { return true }
	return isKnown(customers, orders[0].customer) and customersExist(array.tail(orders), customers)
}

const shop = domain("Shop") {
	concepts { concept(::Customer) }
	rules {
		rule(::isBorn)
		rule(::isOldEnough)
	}
	laws { law(::customersExist) }
}
const sales = subdomain("Sales", shop) {
	concepts { concept(::Order) }
	rules {
		rule(::isSmall)
		rule(::hasItems)
	}
	laws { law(::ordersAreUnique) }
}
`

func (o *oracle) askUniverse(universe string, arguments ...string) (string, int) {
	o.t.Helper()
	return o.ask(universe, append([]string{"--universe", "-", "universe"}, arguments...)...)
}

func (o *oracle) expectUniverse(code int, universe, want string, arguments ...string) {
	o.t.Helper()
	if got, gotCode := o.askUniverse(universe, arguments...); got != want+"\n" || gotCode != code {
		o.t.Errorf("%s gives code %d and\n%s\nnot %d and\n%s", universe, gotCode, got, code, want)
	}
}

func TestUniverse(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": shopWithLaws})
	const ana = `{"age":20,"id":1}`
	const pens = `{"amount":5,"product":"pen"}`
	const order = `{"customer":1,"gift":null,"items":[` + pens + `],"named":{},"number":7}`
	const notes = "Not checked, because it needs something else:\n  isOldEnough(customer: Customer, order: Order)"
	const unchecked = `{"description":null,"domain":"Shop","name":"isOldEnough","needs":"customer: Customer, order: Order"}`

	const empty = "{\n  \"Shop.Customer\": [],\n  \"Shop.Sales.Order\": []\n}\n" + notes
	o.expect(0, empty, "universe")
	o.expectUniverse(0, "{}", empty)

	// In another order, with other spaces, and with one customer twice.
	const given = `{"Shop.Sales.Order": [{"number": 7, "customer": 1, "gift": null, "named": {}, "items": [{"product": "pen", "amount": 5.0}]}], "Shop.Customer": [{"id": 1, "age": 20}, {"age": 20, "id": 1.0}]}`
	const file = "{\n  \"Shop.Customer\": [\n    " + ana + "\n  ],\n  \"Shop.Sales.Order\": [\n    " + order + "\n  ]\n}\n"
	o.expectUniverse(0, given, file+"1 duplicate left out.\n\n"+notes)
	// The answer is a file for the same question.
	o.expectUniverse(0, file, file+notes)
	o.expectUniverse(0, given, `{"valid":true,"universe":{"Shop.Customer":[`+ana+`],"Shop.Sales.Order":[`+order+`]},"duplicates":1,"unchecked":[`+unchecked+`]}`, "--json")
	o.expectUniverse(0, file, "{\n  \"Shop.Customer\": [\n    "+ana+"\n  ]\n}\n"+notes, "Customer")
	o.expectUniverse(2, file, "error: there is no concept called 'Item'. There is: Customer, Order", "Item")

	// Parts can be anywhere in an instance.
	const broken = `{"Shop.Customer": [{"id": 1, "age": -1}], "Shop.Sales.Order": [` + order + `,
		{"number": 7, "customer": 2, "items": [], "gift": {"product": "pen", "amount": 101}, "named": {"a b": {"product": "pen", "amount": 102}}},
		{"number": 8, "customer": 2, "items": [` + pens + `, {"product": "pen", "amount": 103}], "gift": null, "named": {}}]}`
	o.expectUniverse(4, broken, `This universe isn't valid:
  Shop.Customer[0] breaks isBorn
  Shop.Sales.Order[1] breaks hasItems
  Shop.Sales.Order[1].gift breaks isSmall: Nobody orders more than 100 of a product
  Shop.Sales.Order[1].named["a b"] breaks isSmall: Nobody orders more than 100 of a product
  Shop.Sales.Order[2].items[1] breaks isSmall: Nobody orders more than 100 of a product

The laws weren't checked, because they may rely on the rules.

`+notes)
	const laws = `{"description":"Each order is by a customer that exists","domain":"Shop","name":"customersExist","needs":"orders: [Order], customers: [Customer]"},{"description":"No two orders have the same number","domain":"Shop.Sales","name":"ordersAreUnique","needs":"orders: [Order]"}`
	o.expectUniverse(4, `{"Shop.Customer": [{"id": 1, "age": -1}]}`, `{"valid":false,"broken":[{"description":null,"domain":"Shop","name":"isBorn","where":"Shop.Customer[0]"}],"unchecked":[`+unchecked+`,`+laws+`]}`, "--json")

	const twice = `{"Shop.Customer": [], "Shop.Sales.Order": [` + order + `, {"number": 7, "customer": 1, "items": [` + pens + `, ` + pens + `], "gift": null, "named": {}}]}`
	o.expectUniverse(4, twice, `This universe isn't valid:
  It breaks the law customersExist: Each order is by a customer that exists
  It breaks the law ordersAreUnique: No two orders have the same number

`+notes)
	o.expectUniverse(4, strings.Replace(twice, "[]", "["+ana+"]", 1), `{"valid":false,"broken":[{"description":"No two orders have the same number","domain":"Shop.Sales","name":"ordersAreUnique","where":null}],"unchecked":[`+unchecked+`]}`, "--json")

	// Everything that doesn't fit is listed at once.
	o.expectUniverse(2, `{"Shop.Customer": [{"id": "1", "age": 2}, `+ana+`, 5], "Shop.Sales.Order": [{"number": 1}]}`, `error: this universe has data that doesn't fit:
  Shop.Customer[0]: id: expected a Number, got a String
  Shop.Customer[2]: expected an object for Customer, got a Number
  Shop.Sales.Order[0]: customer is missing`)
	many := `{"Shop.Customer": [` + strings.Repeat("0,", 51) + `0]}`
	if got, _ := o.askUniverse(many); !strings.HasSuffix(got, "Shop.Customer[49]: expected an object for Customer, got a Number\n  and 2 more\n") {
		t.Errorf("many problems give\n%s", got)
	}
	o.expectUniverse(2, `{"Shop.Customer": `+ana+`}`, `error: this universe can't be read: universe["Shop.Customer"]: expected an array, got an object`)
	o.expectUniverse(2, `{"Order": []}`, "error: this universe has instances of 'Order', but there is no concept with this full name. There is: Shop.Customer, Shop.Sales.Order")
	o.expectUniverse(2, `[]`, "error: this universe can't be read: universe: expected an object, got an array")
	o.expectUniverse(2, `{"Shop.Customer": [], "Shop.Customer": []}`, "error: this universe can't be read: invalid JSON: 'Shop.Customer' appears a second time at line 1, column 23")
	// It can't get out of the place where the library puts it.
	o.expectUniverse(2, `{}, "a": {}`, "error: this universe can't be read: invalid JSON: expected the end of the text at line 1, column 3")

	path := filepath.Join(t.TempDir(), "universe.json")
	if err := os.WriteFile(path, []byte(file), 0644); err != nil {
		t.Fatal(err)
	}
	o.expect(0, file+notes, "universe", "--universe", path)
	o.expect(2, "error: --universe needs a question, such as 'universe'", "--universe", path)

	// A single instance can't be checked against a law, but a law alone can.
	o.expect(0, `Valid. It follows 1 rule.

But not checked, because they need something else:
  isOldEnough(customer: Customer, order: Order)
  customersExist(orders: [Order], customers: [Customer]): Each order is by a customer that exists`, "verify", "Customer", ana)
	o.expect(4, "Not valid. It breaks 1 rule:\n  customersExist: Each order is by a customer that exists", "verify", "customersExist", `{"orders": [`+order+`], "customers": []}`)
	got, _ := o.ask("", "describe")
	if want := "  Laws\n    customersExist(orders: [Order], customers: [Customer]): Each order is by a customer that exists\n\nShop.Sales\n"; !strings.Contains(got, want) {
		t.Errorf("describe doesn't list the laws:\n%s", got)
	}
	got, _ = o.ask("", "describe", "--json")
	if want := `"laws":[{"name":"ordersAreUnique","description":"No two orders have the same number","dependsOn":[],"schema":{`; !strings.Contains(got, want) {
		t.Errorf("describe --json doesn't list the laws:\n%s", got)
	}
}

// TestUniverseOfUnions checks rules about a union and about one of its types.
func TestUniverseOfUnions(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": universeImports + `type Paid struct { days Number }
type Open struct { days Number }
type Late struct { weeks Number }
union State = Paid | Open | Late
type Invoice struct { state State }
type Tree struct {
	name String
	children [Tree]
}
const isLate = fn(late: Late) -> Boolean { return late.weeks > 0 }
const isNotTooLate = fn(state: State) -> Boolean {
	let late = state is Late
	return late == nil or late.weeks < 10
}
const hasName = fn(tree: Tree) -> Boolean { return tree.name != "" }
const own = domain("Own") {
	concepts {
		concept(::State)
		concept(::Paid)
		concept(::Late)
		concept(::Invoice)
		concept(::Tree)
	}
	rules {
		rule(::isLate)
		rule(::isNotTooLate)
		rule(::hasName)
	}
}
`})
	o.expectUniverse(4, `{
		"Own.State": [{"weeks": 11}, {"weeks": 0}],
		"Own.Late": [{"weeks": 11}, {"weeks": 0}, {"weeks": 1}],
		"Own.Invoice": [{"state": {"weeks": 0}}, {"state": {"weeks": 12}}],
		"Own.Tree": [{"name": "a", "children": [{"name": "b", "children": [{"name": "", "children": []}]}]}]
	}`, `This universe isn't valid:
  Own.State[0] breaks isNotTooLate
  Own.State[1] breaks isLate
  Own.Late[0] breaks isNotTooLate
  Own.Late[1] breaks isLate
  Own.Invoice[0].state breaks isLate
  Own.Invoice[1].state breaks isNotTooLate
  Own.Tree[0].children[0].children[0] breaks hasName`)
	// Its JSON could be one that is open too, so nobody can say which rule
	// about the union counts.
	got, code := o.askUniverse(`{"Own.Paid": [{"days": 1}, {"days": 2}]}`)
	if want := "}\nNot checked, because it needs something else:\n  isNotTooLate(state: State)\n"; code != 0 || !strings.HasSuffix(got, want) {
		t.Errorf("got code %d and\n%s", code, got)
	}
}

func TestLawMistakes(t *testing.T) {
	const start = universeImports + "type A struct { n Number }\ntype B struct { n Number }\n"
	const end = "const other = domain(\"Other\") { concepts { concept(::A) } }\n"
	for name, test := range map[string]struct{ source, want string }{
		"other lists": {`const noNumbers = fn(ones: [A], b: [B], n: Number, a: A) -> Boolean { return true }
const nothing = fn() -> Boolean { return true }
const own = domain("Own") {
	laws {
		law(::noNumbers)
		law(::nothing)
	}
}
`, `error: the domains have mistakes:
  Own.noNumbers is a law, so it can only take lists of concepts that are exposed with it, but it takes b: [B]. There is: [A]
  Own.noNumbers is a law, so it can only take lists of concepts that are exposed with it, but it takes n: Number. There is: [A]
  Own.noNumbers is a law, so it can only take lists of concepts that are exposed with it, but it takes a: A. There is: [A]
  Own.nothing is a law, so it has to take a list of a concept`},
		"empty": {`const some = fn(all: [A]) -> Boolean { return array.len(all) > 0 }
const own = domain("Own") { laws { law(::some) } }
`, "error: the domains have mistakes:\n  Own.some is a law, so it has to be true for an empty universe"},
		"twice": {`const same = fn(all: [A]) -> Boolean { return true }
const own = domain("Own") {
	laws { law(::same) }
	laws { law(::same) }
}
`, "error: the domains have mistakes:\n  Own has two parts called same"},
	} {
		t.Run(name, func(t *testing.T) {
			newOracle(t, map[string]string{"main.caja": start + test.source + end}).expect(1, test.want, "describe")
		})
	}
	// The compiler refuses one that does more than calculate.
	source := "import \"log\"\n" + start + "const loud = fn(all: [A]) -> Boolean {\n\tlog.info(\"a\", 1)\n\treturn true\n}\nconst own = domain(\"Own\") { laws { law(::loud) } }\n"
	_, err := compileWithDomains(t, t.TempDir(), map[string]string{"main.caja": source})
	if want := "'loud' is a part of a domain, so it must only calculate, but it needs 'log' at main.caja:7 (main.caja:10)"; err == nil || err.Error() != want {
		t.Errorf("got %v", err)
	}
}
