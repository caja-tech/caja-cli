package conformance

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// newExample compiles one of the models that come with @caja/domain.
func newExample(t *testing.T, name string) *oracle {
	t.Helper()
	folder := filepath.Join("..", "domain", "examples", name)
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, entry := range entries {
		source, err := os.ReadFile(filepath.Join(folder, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = string(source)
	}
	files["main.caja"] = files[name+".caja"]
	return newOracle(t, files)
}

// The answers are those of the questions.md next to each model.

func TestTripsExample(t *testing.T) {
	o := newExample(t, "trips")
	const ana, ben, cleo = `{"name":"Ana","birthday":"1990-06-15"}`, `{"name":"Ben","birthday":"2014-07-10"}`, `{"name":"Cleo","birthday":"2024-07-20"}`
	trip := func(homecoming, travelers string) string {
		return fmt.Sprintf(`{"destination":"Lisbon","bookedOn":"2026-03-01","departure":"2026-07-15","homecoming":%q,"travelers":[%s],"adultPrice":800}`, homecoming, travelers)
	}
	family := trip("2026-07-22", ana+","+ben+","+cleo)
	o.expect(0, "1600", "run", "totalPrice", `{"trip":`+family+`}`)
	o.expect(0, "7", "run", "nights", `{"trip":`+family+`}`)
	for day, back := range map[string]string{
		"2026-06-15": "1600", "2026-06-16": "800", "2026-07-01": "800", "2026-07-02": "400", "2026-07-08": "400", "2026-07-09": "0",
	} {
		o.expect(0, back, "run", "refund", `{"trip":`+family+`,"cancelledOn":"`+day+`"}`)
	}
	const unchecked = "checked, because it needs something else:\n  isBorn(traveler: Traveler, trip: Trip): A traveler is born before the trip starts"
	o.expect(0, "Valid. It follows 5 rules.\n\nBut not "+unchecked, "verify", "Trip", family)
	o.expect(0, "Valid. It follows 5 rules.\n\nBut not "+unchecked, "verify", "Trip", trip("2026-07-16", `{"name":"Dan","birthday":"2008-07-15"}`))
	o.expect(4, "Not valid. It breaks 1 rule:\n  hasAdult: Children don't travel alone: somebody is at least 18 on the day of departure\n\nNot "+unchecked, "verify", "Trip", trip("2026-07-22", ben))
	o.expect(4, "Not valid. It breaks 1 rule:\n  lastsANight: The way back is after the departure, at least one night later\n\nNot "+unchecked, "verify", "Trip", trip("2026-07-15", ana))
	if got, code := o.ask("", "generate", "Trip", "--breaks", "hasAdult"); code != 0 {
		t.Errorf("no trip without an adult: %s", got)
	}
}

func TestAccountingExample(t *testing.T) {
	o := newExample(t, "accounting")
	invoice := func(due, items string) string {
		return fmt.Sprintf(`{"number":"7","customer":"Smith","issuedOn":"2026-01-01","dueOn":%q,"items":[%s],"tax":0.19}`, due, items)
	}
	const work = `{"text":"Work","quantity":3,"price":33.33}`
	bill := `{"invoice":` + invoice("2026-01-15", work)
	o.expect(0, "118.99", "run", "grossTotal", bill+`}`)
	o.expect(0, "18.99", "run", "openAmount", bill+`,"payments":[{"invoice":"7","day":"2026-01-10","amount":100}]}`)
	for day, fee := range map[string]string{"2026-01-15": "0", "2026-01-16": "1.19", "2026-01-30": "3.57", "2027-01-15": "11.9"} {
		o.expect(0, fee, "run", "lateFee", bill+`,"paidOn":"`+day+`"}`)
	}
	const booked = `{"day":"2026-01-01","lines":[{"account":"receivables","credit":0,"debit":118.99},{"account":"sales","credit":99.99,"debit":0},{"account":"tax","credit":19,"debit":0}],"text":"Invoice 7"}`
	const paid = `{"day":"2026-01-10","lines":[{"account":"bank","credit":0,"debit":100},{"account":"receivables","credit":100,"debit":0}],"text":"Smith"}`
	o.expect(0, booked, "run", "book", bill+`}`)
	o.expect(0, "18.99", "run", "balanceOf", `{"account":"receivables","entries":[`+booked+`,`+paid+`]}`)
	const aboutLines = "checked, because it needs something else:\n  hasOneSide(line: Line): A line has either a debit or a credit, and it's more than 0"
	o.expect(0, "Valid. It follows 2 rules.\n\nBut not "+aboutLines, "verify", "Entry", booked)
	o.expect(4, "Not valid. It breaks 1 rule:\n  hasOneSide: A line has either a debit or a credit, and it's more than 0", "verify", "Line", `{"account":"bank","debit":5,"credit":5}`)
	o.expect(4, "Not valid. It breaks 1 rule:\n  hasTimeToPay: A customer has at least 14 days to pay", "verify", "hasTimeToPay", `{"invoice":`+invoice("2026-01-14", work)+`}`)
	o.expect(4, "Not valid. It breaks 1 rule:\n  isNotOverpaid: Customers don't pay more than the total", "verify", "isNotOverpaid", bill+`,"payments":[{"invoice":"7","day":"2026-01-10","amount":120}]}`)
	o.expect(2, "error: this doesn't fit Rate: 19 isn't a valid Rate", "verify", "Rate", "19")
}

func TestOrdersExample(t *testing.T) {
	o := newExample(t, "orders")
	order := func(items, state string) string {
		return fmt.Sprintf(`{"number":1,"items":[%s],"state":%s}`, items, state)
	}
	const books, placed = `{"product":"Book","quantity":2,"price":12.50},{"product":"Pen","quantity":1,"price":3}`, `{"placedOn":"2026-05-01"}`
	ask := func(want, action, items, state string) {
		t.Helper()
		o.expect(0, want, "run", action, `{"order":`+order(items, state)+`}`)
	}
	ask("32.9", "total", books, placed)
	ask("0", "shippingCost", `{"product":"Lamp","quantity":1,"price":50}`, placed)
	ask("4.9", "shippingCost", `{"product":"Lamp","quantity":1,"price":49.99}`, placed)
	ask(`["place","cancel"]`, "nextSteps", books, `{"startedOn":"2026-05-01"}`)
	ask(`["pay","cancel"]`, "nextSteps", books, placed)
	ask(`["deliver"]`, "nextSteps", books, `{"shippedOn":"2026-05-02","carrier":"post"}`)
	ask(`"2026-06-03"`, "returnUntil", books, `{"deliveredOn":"2026-05-20"}`)
	ask(`null`, "returnUntil", books, placed)
	o.expect(0, "false", "run", "canDo", `{"order":`+order(books, `{"shippedOn":"2026-05-02","carrier":"post"}`)+`,"step":"cancel"}`)

	// Rules about an item and about the state belong to an order too.
	const unchecked = "checked, because they need something else:\n  isItemPossible(item: Item): Between 1 and 100 of a product, for more than 0 euros\n  isNotFuture(state: State): Nothing was delivered on a day that is still to come"
	verify := func(rule, items, state string) {
		t.Helper()
		if rule == "" {
			o.expect(0, "Valid. It follows 3 rules.\n\nBut not "+unchecked, "verify", "Order", order(items, state))
			return
		}
		o.expect(4, "Not valid. It breaks 1 rule:\n  "+rule+"\n\nNot "+unchecked, "verify", "Order", order(items, state))
	}
	verify("", books, `{"paidOn":"2026-05-02","amount":32.9}`)
	verify("isPaidInFull: A paid order was paid in full, with shipping", books, `{"paidOn":"2026-05-02","amount":28}`)
	verify("isWorthACourier: A courier only comes for orders from 20 euros on", `{"product":"Pen","quantity":5,"price":3}`, `{"shippedOn":"2026-05-02","carrier":"courier"}`)
	verify("hasItems: Only a draft or a cancelled order can be empty", "", placed)
	verify("", "", `{"cancelledOn":"2026-05-02","reason":"customer"}`)

	const aboutItems = "isItemPossible: Between 1 and 100 of a product, for more than 0 euros"
	for _, item := range []string{`{"product":"Pen","quantity":101,"price":3}`, `{"product":"Pen","quantity":1,"price":0}`} {
		o.expect(4, "Not valid. It breaks 1 rule:\n  "+aboutItems, "verify", "Item", item)
	}
	// Each of them is a State, but not the other way around.
	o.expect(0, "This fits Delivered, but no rule says when one is valid.\n\nNot checked, because it needs something else:\n  isNotFuture(state: State): Nothing was delivered on a day that is still to come", "verify", "Delivered", `{"deliveredOn":"2026-05-20"}`)
	o.expect(4, "Not valid. It breaks 1 rule:\n  isNotFuture: Nothing was delivered on a day that is still to come", "verify", "State", `{"deliveredOn":"9999-01-01"}`)
}
