//go:build unix

package conformance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"testing"
)

// newExample compiles one of the models that come with @caja/domain.
func newExample(t *testing.T, name string) *oracle {
	t.Helper()
	return newOracle(t, exampleFiles(t, name))
}

func exampleFiles(t *testing.T, name string) map[string]string {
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
	return files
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
	const unchecked = "checked, because it needs something else:\n  nobodyIsInTwoPlaces(trips: [Trip]): Nobody is on two trips at the same time, or twice on one. Coming home and leaving again on the same day is fine"
	o.expect(0, "Valid. It follows 6 rules.\n\nBut not "+unchecked, "verify", "Trip", family)
	o.expect(0, "Valid. It follows 6 rules.\n\nBut not "+unchecked, "verify", "Trip", trip("2026-07-16", `{"name":"Dan","birthday":"2008-07-15"}`))
	o.expect(4, "Not valid. It breaks 1 rule:\n  hasAdult: Children don't travel alone: somebody is at least 18 on the day of departure\n\nNot "+unchecked, "verify", "Trip", trip("2026-07-22", ben))
	o.expect(4, "Not valid. It breaks 1 rule:\n  lastsANight: The way back is after the departure, at least one night later\n\nNot "+unchecked, "verify", "Trip", trip("2026-07-15", ana))
	o.expect(4, "Not valid. It breaks 1 rule:\n  everybodyIsBorn: Everybody is born before the trip starts, or on that day\n\nNot "+unchecked, "verify", "Trip", trip("2026-07-22", ana+`,{"name":"Eve","birthday":"2026-07-16"}`))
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
	o.expect(0, "18.99", "run", "openAmount", bill+`,"payments":[{"reference":"A1","invoice":"7","day":"2026-01-10","amount":100}]}`)
	for day, fee := range map[string]string{"2026-01-15": "0", "2026-01-16": "1.19", "2026-01-30": "3.57", "2027-01-15": "11.9"} {
		o.expect(0, fee, "run", "lateFee", bill+`,"paidOn":"`+day+`"}`)
	}
	const booked = `{"day":"2026-01-01","lines":[{"account":"receivables","credit":0,"debit":118.99},{"account":"sales","credit":99.99,"debit":0},{"account":"tax","credit":19,"debit":0}],"text":"Invoice 7"}`
	const paid = `{"day":"2026-01-10","lines":[{"account":"bank","credit":0,"debit":100},{"account":"receivables","credit":100,"debit":0}],"text":"Smith"}`
	o.expect(0, booked, "run", "book", bill+`}`)
	o.expect(0, "18.99", "run", "balanceOf", `{"account":"receivables","entries":[`+booked+`,`+paid+`]}`)
	const aboutLines = "checked, because they need something else:\n  hasOneSide(line: Line): A line has either a debit or a credit, and it's more than 0\n  invoicesAreBooked(invoices: [Invoice], entries: [Entry]): The ledger has an entry for every invoice, exactly as the action book makes it"
	o.expect(0, "Valid. It follows 2 rules.\n\nBut not "+aboutLines, "verify", "Entry", booked)
	o.expect(4, "Not valid. It breaks 1 rule:\n  hasOneSide: A line has either a debit or a credit, and it's more than 0", "verify", "Line", `{"account":"bank","debit":5,"credit":5}`)
	o.expect(4, "Not valid. It breaks 1 rule:\n  hasTimeToPay: A customer has at least 14 days to pay", "verify", "hasTimeToPay", `{"invoice":`+invoice("2026-01-14", work)+`}`)
	o.expect(4, "Not valid. It breaks 1 rule:\n  nothingIsOverpaid: All payments for an invoice together aren't more than its total", "verify", "nothingIsOverpaid", `{"invoices":[`+invoice("2026-01-15", work)+`],"payments":[{"reference":"A1","invoice":"7","day":"2026-01-10","amount":120}]}`)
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
	const unchecked = "checked, because they need something else:\n  isItemPossible(item: Item): Between 1 and 100 of a product, for more than 0 euros\n  isNotFuture(state: State): Nothing was delivered on a day that is still to come" +
		"\n  numbersAreUnique(orders: [Order]): No two orders have the same number\n  itemsAreProducts(orders: [Order], products: [Product]): Every item is of a product that we have" +
		"\n  isInStock(orders: [Order], products: [Product]): All orders together need no more of a product than its stock. Drafts and cancelled orders don't count"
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

// exposure is a line of an example that exposes its domain.
var exposure = regexp.MustCompile(`(?m)^(async )?expose(MCP|HTTP)\(.*\n`)

// living is an example as a server, with the universe that comes with it.
type living struct {
	*site
	o *oracle
	// The number of instances that it should have.
	count int
}

func newLiving(t *testing.T, name, domain string) *living {
	t.Helper()
	folder := filepath.Join("..", "domain", "examples", name)
	files := exampleFiles(t, name)
	files["main.caja"] = "import \"@caja/domain\" as offering\n" + exposure.ReplaceAllString(files["main.caja"], "") + "\noffering.exposeHTTP(" + domain + ")\n"
	o := newOracle(t, files)
	l := &living{o: o, site: newSiteWith(o, []string{"--universe", filepath.Join(folder, "universe.json")})}
	l.count = l.instances()
	return l
}

func (l *living) instances() int {
	l.t.Helper()
	_, text, _ := l.request("GET", "/universe", "")
	count := 0
	for _, list := range decoded(l.t, text).(map[string]any) {
		count += len(list.([]any))
	}
	return count
}

// add adds instances, and expects that exactly these laws and rules are broken.
func (l *living) add(given string, broken ...string) {
	l.t.Helper()
	_, text, _ := l.request("POST", "/add", given)
	var answer struct {
		Valid  *bool
		Added  map[string]int
		Broken []struct{ Name string }
	}
	if err := json.Unmarshal([]byte(text), &answer); err != nil || answer.Valid == nil {
		l.t.Fatalf("%s gives %s", given, text)
	}
	var got []string
	for _, one := range answer.Broken {
		got = append(got, one.Name)
	}
	slices.Sort(got)
	slices.Sort(broken)
	if *answer.Valid != (len(broken) == 0) || !reflect.DeepEqual(got, broken) {
		l.t.Errorf("%s gives %s, but should break %v", given, text, broken)
	}
	for _, added := range answer.Added {
		l.count += added
	}
	if count := l.instances(); count != l.count {
		l.t.Errorf("after %s, there are %d instances, not %d", given, count, l.count)
	}
	// What a server confirms has to be a valid file too.
	_, saved, _ := l.request("GET", "/universe", "")
	if got, code := l.o.askUniverse(saved); code != 0 {
		l.t.Errorf("after %s, the universe isn't valid: %s", given, got)
	}
}

func TestTripsUniverse(t *testing.T) {
	l := newLiving(t, "trips", "trips")
	const ana, cleo, dan = `{"name":"Ana","birthday":"1990-06-15"}`, `{"name":"Cleo","birthday":"2024-07-20"}`, `{"name":"Dan","birthday":"1985-02-03"}`
	trip := func(from, to, travelers string) string {
		return fmt.Sprintf(`{"Trips.Trip":[{"destination":"Rome","bookedOn":"2026-05-01","departure":%q,"homecoming":%q,"travelers":[%s],"adultPrice":300}]}`, from, to, travelers)
	}
	l.add(trip("2026-07-20", "2026-07-24", ana), "nobodyIsInTwoPlaces")
	l.add(trip("2026-07-22", "2026-07-24", ana))
	l.add(trip("2026-09-01", "2026-09-05", cleo), "hasAdult")
	l.add(trip("2026-08-04", "2026-08-10", ana+","+dan), "nobodyIsInTwoPlaces")
	l.add(trip("2026-07-10", "2026-07-15", ana))
	l.add(trip("2026-07-01", "2026-12-24", dan), "nobodyIsInTwoPlaces")
	l.add(trip("2026-12-01", "2026-12-24", dan+","+dan), "nobodyIsInTwoPlaces")
	// Somebody else with the same name.
	l.add(trip("2026-08-04", "2026-08-10", `{"name":"Dan","birthday":"1985-02-04"}`))
}

func TestAccountingUniverse(t *testing.T) {
	l := newLiving(t, "accounting", "finance")
	payment := func(reference, invoice, amount string) string {
		return fmt.Sprintf(`"Finance.Invoicing.Payment":[{"reference":%q,"invoice":%q,"day":"2026-01-20","amount":%s}]`, reference, invoice, amount)
	}
	invoice := func(number string) string {
		return fmt.Sprintf(`{"number":%q,"customer":"Miller","issuedOn":"2026-03-01","dueOn":"2026-03-31","items":[{"text":"Work","quantity":2,"price":50}],"tax":0.19}`, number)
	}
	booked := func(number string) string {
		_, text, _ := l.request("POST", "/run/book", `{"invoice":`+invoice(number)+`}`)
		var answer struct{ Result json.RawMessage }
		if err := json.Unmarshal([]byte(text), &answer); err != nil {
			t.Fatal(err)
		}
		return `"Finance.Ledger.Entry":[` + string(answer.Result) + `]`
	}
	l.add(`{`+payment("A2", "7", "20")+`}`, "nothingIsOverpaid")
	l.add(`{`+payment("A1", "7", "18.99")+`}`, "referencesAreUnique")
	l.add(`{` + payment("A2", "7", "18.99") + `}`)
	l.add(`{`+payment("A3", "7", "0.01")+`}`, "nothingIsOverpaid")
	l.add(`{`+payment("A3", "12", "50")+`}`, "paymentsHaveInvoices")
	l.add(`{"Finance.Invoicing.Invoice":[`+invoice("9")+`]}`, "invoicesAreBooked")
	l.add(`{"Finance.Invoicing.Invoice":[`+invoice("9")+`],`+booked("10")+`}`, "invoicesAreBooked")
	l.add(`{"Finance.Invoicing.Invoice":[` + invoice("9") + `],` + booked("9") + `}`)
	l.add(`{"Finance.Invoicing.Invoice":[`+invoice("8")+`],`+booked("8")+`}`, "numbersAreUnique")
	l.add(`{` + payment("A3", "9", "119") + `}`)
}

func TestOrdersUniverse(t *testing.T) {
	l := newLiving(t, "orders", "orders")
	order := func(number int, product string, quantity int, state string) string {
		return fmt.Sprintf(`"Orders.Order":[{"number":%d,"items":[{"product":%q,"quantity":%d,"price":12.50}],"state":%s}]`, number, product, quantity, state)
	}
	const placed, draft, cancelled = `{"placedOn":"2026-05-10"}`, `{"startedOn":"2026-05-10"}`, `{"cancelledOn":"2026-05-10","reason":"customer"}`
	const pencils = `"Orders.Product":[{"name":"Pencil","stock":10}]`
	l.add(`{`+order(4, "Book", 4, placed)+`}`, "isInStock")
	l.add(`{` + order(4, "Book", 3, placed) + `}`)
	l.add(`{`+order(5, "Pencil", 2, placed)+`}`, "itemsAreProducts")
	l.add(`{` + order(5, "Pencil", 2, placed) + `,` + pencils + `}`)
	l.add(`{`+order(2, "Pen", 1, placed)+`}`, "numbersAreUnique")
	l.add(`{`+order(3, "Lamp", 2, placed)+`}`, "isInStock", "numbersAreUnique")
	l.add(`{"Orders.Product":[{"name":"Lamp","stock":9}]}`, "productsAreUnique")
	l.add(`{"Orders.Product":[{"name":"Cup","stock":1.5}]}`, "isProductPossible")
	l.add(`{` + order(6, "Book", 100, draft) + `}`)
	l.add(`{` + order(7, "Book", 100, cancelled) + `}`)
	l.add(`{`+order(8, "Book", 1, placed)+`}`, "isInStock")
}
