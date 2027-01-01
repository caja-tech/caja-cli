package conformance

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"caja-cli/internal/bundle"
	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/script"
)

// oracle is a program with domains, which a test can ask.
type oracle struct {
	t       *testing.T
	program []byte
	path    string
}

// newOracle compiles main.caja of these files, next to the domain library.
func newOracle(t *testing.T, files map[string]string) *oracle {
	t.Helper()
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
	folder := t.TempDir()
	module, err := compileWithDomains(t, folder, files)
	if err != nil {
		t.Fatal(err)
	}
	o := &oracle{t, []byte(module.String()), filepath.Join(folder, "main"+file.IL_EXTENSION)}
	if err := os.WriteFile(o.path, o.program, 0644); err != nil {
		t.Fatal(err)
	}
	return o
}

func compileWithDomains(t *testing.T, folder string, files map[string]string) (*il.Module, error) {
	t.Helper()
	copyFolder(t, filepath.Join("..", "domain"), filepath.Join(folder, "node_modules", "@caja", "domain"))
	for name, source := range files {
		path := filepath.Join(folder, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	program, _, analyzed, err := script.ParseWithDir(files["main.caja"], folder, filepath.Join(folder, "main.caja"))
	if err != nil {
		t.Fatal(err)
	}
	return il.Generate(program, analyzed)
}

// ask returns everything that the program prints, and its exit code.
func (o *oracle) ask(input string, arguments ...string) (string, int) {
	o.t.Helper()
	var output bytes.Buffer
	err := ilruntime.Run(o.t.Context(), o.path, ilruntime.Options{Args: arguments, Stdin: strings.NewReader(input), Stdout: &output, Stderr: &output})
	var exit *ilruntime.ExitError
	switch {
	case err == nil:
		return output.String(), 0
	case errors.As(err, &exit):
		return output.String(), exit.Code
	}
	o.t.Fatal(err)
	return "", 0
}

func (o *oracle) expect(code int, want string, arguments ...string) {
	o.t.Helper()
	if got, gotCode := o.ask("", arguments...); got != want+"\n" || gotCode != code {
		o.t.Errorf("%q: got code %d and\n%s\nwant code %d and\n%s", arguments, gotCode, got, code, want)
	}
}

// designExample is the program in the design document.
func designExample(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "docs", "domains", "DESIGN.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, found := strings.Cut(string(text), "## An example\n\n```\n")
	example, _, ends := strings.Cut(after, "\n```\n")
	if !found || !ends {
		t.Fatal("the design has no example")
	}
	return example
}

// draft ends every description of a program that isn't a release.
const draft = "\n\nDraft: this wasn't built with 'caja release', so nobody knows whether its tests pass."

const describedExample = `Finance: Everything about the company's money

Finance.Accounting: Balance sheets, invoices and payments
  Concepts
    BalanceSheet: What a company owns and owes on one day
      assets Number: Everything the company owns, in euros
      liabilities Number
      netWorth Number
    Invoice
      total Number
    Payment
      amount Number
  Rules
    balances(sheet: BalanceSheet): Assets must equal liabilities plus net worth
    paymentMatches(payment: Payment, invoice: Invoice): A payment must be for the whole invoice
  Actions
    netWorthOf(sheet: BalanceSheet) -> Number
  Generators
    bsGenerator -> BalanceSheet` + draft

// TestReleasedDomain checks that a program says what it is.
func TestReleasedDomain(t *testing.T) {
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
	folder := t.TempDir()
	source := exposing(designExample(t), "exposeMCP(finance)")
	if _, err := compileWithDomains(t, folder, map[string]string{"main.caja": source}); err != nil {
		t.Fatal(err)
	}
	for files, want := range map[int]string{1: "Release: its test file passed.", 3: "Release: its 3 test files passed."} {
		program, _, analyzed, err := script.ParseWithDir(source, folder, filepath.Join(folder, "main.caja"))
		if err != nil {
			t.Fatal(err)
		}
		module, err := il.GenerateRelease(program, analyzed, files)
		if err != nil {
			t.Fatal(err)
		}
		o := &oracle{t, []byte(module.String()), filepath.Join(folder, "main"+file.IL_EXTENSION)}
		if err := os.WriteFile(o.path, o.program, 0644); err != nil {
			t.Fatal(err)
		}
		o.expect(0, strings.TrimSuffix(describedExample, draft)+"\n\n"+want, "describe")
		if got, _ := o.ask("", "describe", "--json"); !strings.Contains(got, fmt.Sprintf(`"release":{"testFiles":%d}`, files)) {
			t.Errorf("describe --json doesn't say that it's a release:\n%s", got)
		}
		instructions := newAgent(o, true).ask("server/discover", "{}").Result["instructions"].(string)
		if !strings.Contains(instructions, "\n"+want+"\n") {
			t.Errorf("an agent gets\n%s", instructions)
		}
	}
}

func TestAskTheDesignExample(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": designExample(t)})
	const unchecked = "\n\nNot checked, because it needs something else:\n  paymentMatches(payment: Payment, invoice: Invoice): A payment must be for the whole invoice"
	const broken = "Not valid. It breaks 1 rule:\n  "
	const sheet = `{"assets": 5, "liabilities": 1, "netWorth": 1}`

	o.expect(0, describedExample, "describe")
	o.expect(4, broken+"balances: Assets must equal liabilities plus net worth", "verify", "BalanceSheet", sheet)
	o.expect(4, broken+"balances: Assets must equal liabilities plus net worth", "verify", "Finance.Accounting.balances", `{"sheet": `+sheet+`}`)
	o.expect(0, "Valid. It follows 1 rule.", "verify", "BalanceSheet", `{"assets": 0.3, "liabilities": 0.1, "netWorth": 0.2}`)
	o.expect(0, "This fits Invoice, but no rule says when one is valid."+unchecked, "verify", "Invoice", `{"total": 5}`)
	o.expect(4, broken+"paymentMatches: A payment must be for the whole invoice", "verify", "paymentMatches", `{"payment": {"amount": 5}, "invoice": {"total": 6}}`)
	o.expect(0, "Valid. It follows 1 rule.", "verify", "paymentMatches", `{"payment": {"amount": 5}, "invoice": {"total": 5}}`)
	o.expect(0, "4", "run", "netWorthOf", `{"sheet": `+sheet+`}`)

	// 1000 + 7919 % 5000 is 3919, and 3571 % 3919 is 3571. Then 1000 + 838 is
	// 1838, and 7142 % 1838 is 1628. The third is wrong by 1.
	o.expect(0, `{"assets":3919,"liabilities":3571,"netWorth":348}`+"\n"+`{"assets":1838,"liabilities":1628,"netWorth":210}`, "generate", "BalanceSheet", "--count", "2")
	o.expect(0, `{"assets":4757,"liabilities":1199,"netWorth":3559}`, "generate", "BalanceSheet", "--invalid")
	o.expect(0, `{"assets":4757,"liabilities":1199,"netWorth":3559}`, "generate", "BalanceSheet", "--breaks=balances", "--seed=2")

	// As JSON.
	const label = `{"description":"Assets must equal liabilities plus net worth","domain":"Finance.Accounting","name":"balances"}`
	o.expect(4, `{"valid":false,"broken":[`+label+`],"checked":[`+label+`],"unchecked":[]}`, "verify", "BalanceSheet", sheet, "--json")
	o.expect(0, `{"valid":null,"broken":[],"checked":[],"unchecked":[{"description":"A payment must be for the whole invoice","domain":"Finance.Accounting","name":"paymentMatches","needs":"payment: Payment, invoice: Invoice"}]}`, "verify", "Invoice", `{"total": 5}`, "--json")
	o.expect(0, `{"result":4}`, "run", "--json", "netWorthOf", `{"sheet": `+sheet+`}`)
	o.expect(0, `{"samples":[{"seed":3,"value":{"assets":4757,"liabilities":1199,"netWorth":3559},"broken":[`+label+`]}]}`, "generate", "BalanceSheet", "--invalid", "--json")
	o.expect(2, `{"error":"there is no generator for Invoice"}`, "generate", "Invoice", "--json")
	got, _ := o.ask("", "describe", "--json")
	for _, want := range []string{
		`{"domains":[{"name":"Finance","description":"Everything about the company's money","concepts":[],"rules":[],"laws":[],"actions":[]},{"name":"Finance.Accounting",`,
		`{"name":"BalanceSheet","description":"What a company owns and owes on one day","canGenerate":true,"schema":{"title":"BalanceSheet","description":"What a company owns and owes on one day","type":"object","properties":{"assets":{"description":"Everything the company owns, in euros","type":"number"},`,
		`{"name":"Invoice","description":null,"canGenerate":false,`,
		`{"name":"netWorthOf","description":null,"result":"Number","dependsOn":[],"schema":{"type":"object","properties":{"sheet":{"title":"BalanceSheet",`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("describe --json doesn't have\n%s\nbut\n%s", want, got)
		}
	}

	// What can't be answered.
	o.expect(2, "error: this doesn't fit Invoice: total: expected a Number, got a String", "verify", "Invoice", `{"total": "5"}`)
	o.expect(2, "error: this doesn't fit netWorthOf(sheet: BalanceSheet): sheet is missing", "run", "netWorthOf")
	o.expect(2, "error: there is no action called 'balances'. There is: netWorthOf", "run", "balances", "{}")
	o.expect(2, "error: there is no concept, rule or law called 'Bill'. There is: BalanceSheet, Invoice, Payment, balances, paymentMatches", "verify", "Bill", "{}")
	o.expect(2, "error: there is no rule about BalanceSheet alone called 'paymentMatches'. There is: balances", "generate", "BalanceSheet", "--breaks", "paymentMatches")

	// Where the data comes from.
	if got, code := o.ask(sheet, "verify", "BalanceSheet", "-"); code != 4 {
		t.Errorf("from standard input: %d, %s", code, got)
	}
	data := filepath.Join(t.TempDir(), "data.json")
	if err := os.WriteFile(data, []byte(sheet), 0644); err != nil {
		t.Fatal(err)
	}
	if got, code := o.ask("", "verify", "BalanceSheet", "--file", data); code != 4 {
		t.Errorf("from a file: %d, %s", code, got)
	}

	// Without a question, the program runs, and prints nothing here.
	if got, code := o.ask(""); got != "" || code != 0 {
		t.Errorf("without arguments: %d, %s", code, got)
	}
	if got, code := o.ask("", "delete"); code != 2 || !strings.HasPrefix(got, "error: unknown command 'delete'") {
		t.Errorf("an unknown command: %d, %s", code, got)
	}

	// An executable gives the same answers.
	runtime, err := os.ReadFile(runtimetest.Build(t))
	if err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(t.TempDir(), "accounting.exe")
	if err := bundle.Write(executable, runtime, o.program); err != nil {
		t.Fatal(err)
	}
	for _, arguments := range [][]string{
		{"describe"}, {"help"}, {"verify", "BalanceSheet", sheet}, {"verify", "BalanceSheet", "{}"},
		{"run", "netWorthOf", `{"sheet": ` + sheet + `}`}, {"generate", "BalanceSheet", "--count=5", "--json"},
	} {
		want, code := o.ask("", arguments...)
		command := exec.Command(executable, arguments...)
		got, err := command.CombinedOutput()
		if command.ProcessState == nil {
			t.Fatal(err)
		}
		if string(got) != want || command.ProcessState.ExitCode() != code {
			t.Errorf("%q: the executable gives %d and\n%s", arguments, command.ProcessState.ExitCode(), got)
		}
	}
}

const domainImports = "import { description, domain, subdomain, concepts, concept, rules, rule, actions, action, generators, generator } from \"@caja/domain\"\n"

// TestDomainsOfModules checks which domains count, and that types with the same
// name aren't mixed up.
func TestDomainsOfModules(t *testing.T) {
	o := newOracle(t, map[string]string{
		"main.caja": domainImports + `import "./sales"
import { shipping } from "./lib/shipping"
import { shared, Price } from "./money"
import "pack"
@description("Only here")
const own = domain("Own") { concepts { concept(::Price) } }
const another = shipping
private const secret = domain("Secret")
let changing = domain("Changing")
const list = [domain("In a list")]
const used = pack.travel
`,
		"sales.caja": domainImports + `import { shared, Price } from "./money"
type Order struct { price Price }
const costs = fn(order: Order) -> Boolean { return order.price.euros > 0 }
@description("Selling")
const sales = domain("Sales") {
	concepts { concept(::Order) }
	rules { rule(::costs) }
}
`,
		"lib/shipping.caja": domainImports + `import { Price } from "../money"
type Order struct { price Price }
const isHeavy = fn(order: Order) -> Boolean { return order.price.euros > 100 }
const isCheap = fn(price: Price) -> Boolean { return price.euros < 10 }
const anyCheap = fn(prices: [Price]) -> Boolean { return true }
const maybe = fn(price: Price?) -> Boolean { return price != nil }
const shipping = domain("Shipping") {
	concepts { concept(::Order) }
	rules {
		rule(::isHeavy)
		rule(::isCheap)
		rule(::anyCheap)
		rule(::maybe)
	}
}
`,
		"money.caja":                   domainImports + "type Price struct { euros Number }\nconst shared = domain(\"Money\") { concepts { concept(::Price) } }\n",
		"node_modules/pack/index.caja": domainImports + "const travel = domain(\"Travel\")\n",
	})
	o.expect(0, `Money
  Concepts
    Price
      euros Number

Sales: Selling
  Concepts
    Order
      price Price
  Rules
    costs(order: Order)

Shipping
  Concepts
    Order
      price Price
  Rules
    isHeavy(order: Order)
    isCheap(price: Price)
    anyCheap(prices: [Price])
    maybe(price: Price?)

Own: Only here
  Concepts
    Price
      euros Number`+draft, "describe")
	const order = `{"price":{"euros":50}}`
	o.expect(2, "error: 'Order' can mean different things. Use one of these: Sales.Order, Shipping.Order", "verify", "Order", order)
	// The price is a part of an order, so its rules matter too.
	const aboutPrice = "because they need something else:\n  isCheap(price: Price)\n  anyCheap(prices: [Price])\n  maybe(price: Price?)"
	o.expect(0, "Valid. It follows 1 rule.\n\nBut not checked, "+aboutPrice, "verify", "Sales.Order", order)
	o.expect(4, "Not valid. It breaks 1 rule:\n  isHeavy\n\nNot checked, "+aboutPrice, "verify", "Shipping.Order", order)
	// A rule counts for its type, whichever domain has the two.
	for _, name := range []string{"Own.Price", "Money.Price"} {
		o.expect(4, "Not valid. It breaks 1 rule:\n  isCheap\n\nNot checked, because it needs something else:\n  anyCheap(prices: [Price])", "verify", name, `{"euros":50}`)
	}
}

// TestDomainTypes asks about types that aren't plain structs.
func TestDomainTypes(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": domainImports + `import "date"
import "math"
@description("More than nothing")
define Positive constraints Number with: fn(n: Number) -> Boolean { return n > 0 }
@description("How it is paid")
enum Way { Cash = "cash", Card = "card" }
type Cash struct { coins Number }
type Card struct { @description("16 digits") number String }
@description("What was used")
union Means = Cash | Card
type Tree struct { children [Tree] }
type Paid struct {
	@description("In cents")
	amount Positive
	way Way
	means Means?
}
const small = fn(paid: Paid) -> Boolean { return paid.amount < 10 }
const odd = fn(paid: Paid) -> Boolean { return paid.amount % 2 == 1 }
const fails = fn(tree: Tree) -> Boolean { return 1 / 0 > 1 }
const makePaid = fn(seed: Number) -> Paid {
	let amount: Positive? = seed % 20
	if (amount == nil) { return makePaid(seed + 1) }
	return Paid { amount: amount, way: Way.Cash, means: nil }
}
const makeWay = fn(n: Number) -> Way { return Way.Card }
const double = fn(n: Positive, times: Number = 2) -> Number { return n * times }
const today = fn(add: Number = math.rand()) -> Date { return date.today() }
const nothing = fn() { }
const hello = fn(name: String) -> String { return "Hello, ${name}" }
const shop = domain("Shop") {
	concepts {
		concept(::Paid)
		concept(::Way)
		concept(::Tree)
		concept(::Positive)
		concept(::Means)
	}
	rules {
		rule(::small)
		rule(::odd)
		rule(::fails)
	}
	actions {
		action(::double)
		action(::today)
		action(::nothing)
		action(::hello)
	}
	generators {
		generator(::makePaid)
		generator(::makeWay)
	}
}
`})
	o.expect(4, "Not valid. It breaks 2 rules:\n  small\n  odd", "verify", "Paid", `{"amount":20,"way":"card","means":{"number":"1"}}`)
	o.expect(0, "Valid. It follows 2 rules.", "verify", "Paid", `{"amount":7,"way":"card","means":null}`)
	o.expect(2, "error: this doesn't fit Paid: amount: -7 isn't a valid Positive", "verify", "Paid", `{"amount":-7,"way":"card","means":null}`)
	o.expect(0, "This fits Way, but no rule says when one is valid.", "verify", "Way", `"cash"`)
	o.expect(0, "10", "run", "double", `{"n":5}`)
	o.expect(0, "15", "run", "double", `{"n":5,"times":3}`)
	o.expect(0, "null", "run", "nothing")
	o.expect(0, `"Hello, \"Ana\""`, "run", "hello", `{"name":"\"Ana\""}`)
	o.expect(0, `"card"`, "generate", "Way")
	o.expect(2, "error: there is no rule about Way alone, so no sample can break one", "generate", "Way", "--invalid")
	// 990 % 20 is 10, so that is the first with at least 10.
	o.expect(0, `{"amount":11,"means":null,"way":"cash"}`, "generate", "Paid", "--breaks", "small", "--seed", "991")

	got, code := o.ask("", "verify", "Tree", `{"children":[]}`)
	if want := "error: division by zero\n    at main.fails (main.caja:21)\n"; code != 1 || !strings.HasPrefix(got, want) {
		t.Errorf("a failing rule: %d, %s", code, got)
	}
	text, _ := o.ask("", "describe")
	for _, want := range []string{"\n    Way: How it is paid\n", "today(add: Number) -> Date [depends on: rand, time]\n", "\n    double(n: Positive, times: Number) -> Number\n", "nothing() -> Nothing\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("describe doesn't have %q:\n%s", want, text)
		}
	}
	data, _ := o.ask("", "describe", "--json")
	for _, want := range []string{
		`"amount":{"title":"Positive","description":"In cents","type":"number"}`,
		`"way":{"title":"Way","description":"How it is paid","type":"string","enum":["cash","card"]}`,
		`{"title":"Means","description":"What was used","anyOf":[{"title":"Cash",`,
		`"number":{"description":"16 digits","type":"string"}`,
		`"n":{"title":"Positive","description":"More than nothing","type":"number"}`,
		`"dependsOn":["rand","time"]`,
	} {
		if !strings.Contains(data, want) {
			t.Errorf("describe --json doesn't have\n%s\nbut\n%s", want, data)
		}
	}
}

func TestDomainMistakes(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": domainImports + `type A struct { n Number }
type B struct { n Number }
const good = fn(a: A) -> Boolean { return true }
const makeA = fn() -> A { return A { n: 1 } }
const alsoA = fn(seed: Number) -> A { return A { n: seed } }
const makeB = fn(seed: Number) -> B { return B { n: seed } }
const one = domain("One") {
	concepts { concept(::A) }
	rules { rule(::good) }
	rules { rule(::good) }
	generators {
		generator(::makeA)
		generator(::alsoA)
		generator(::makeB)
	}
}
const two = domain("One")
`})
	o.expect(1, `error: the domains have mistakes:
  there are two domains called One
  One has two parts called good
  One has two generators for A
  One.makeA is a generator, so it has to take one Number, the seed
  One.makeB makes B, which isn't a concept of One`, "describe")
}

// TestGenerateFindsNone checks the limit for seeds.
func TestGenerateFindsNone(t *testing.T) {
	o := newOracle(t, map[string]string{"main.caja": domainImports + `type A struct { n Number }
const small = fn(a: A) -> Boolean { return a.n < 1003 }
const makeA = fn(seed: Number) -> A { return A { n: seed } }
const one = domain("One") {
	concepts { concept(::A) }
	rules { rule(::small) }
	generators { generator(::makeA) }
}
`})
	o.expect(0, `{"n":1003}`, "generate", "A", "--invalid", "--seed", "4")
	o.expect(1, "error: no such A among the 1000 seeds from 3 on.", "generate", "A", "--invalid", "--seed", "3")
	o.expect(1, "error: no such A among the 1000 seeds from 1003 on. There are only 2 before that.", "generate", "A", "--seed", "1001", "--count", "3")
}

func TestRefusedQuestions(t *testing.T) {
	const domains = "type A struct { n Number }\nconst own = domain(\"Own\") { concepts { concept(::A) } }\n"
	for name, test := range map[string]struct{ source, want string }{
		"at the top": {"import \"log\"\n" + domainImports + domains + "log.info(\"a\", 1)\n",
			"this program can't answer questions, because it does more than that:\n  main.caja:5 uses log"},
		"asks others": {"import \"http\"\n" + domainImports + domains + "http.newClient(\"http://localhost\", {}).get(\"/\")\n",
			"this program can't answer questions, because it does more than that:\n  main.caja:5 uses http"},
		"many": {"import \"log\"\n" + domainImports + domains + strings.Repeat("log.info(\"a\", 1)\n", 7),
			"main.caja:9 uses log\n  and 2 more lines"},
		"no domains": {"import \"log\"\nlog.info(\"a\", 1)\n", "this program has no domains, so it can't answer questions"},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOracle(t, map[string]string{"main.caja": test.source})
			got, code := o.ask("", "describe")
			if code != 2 || !strings.HasPrefix(got, "error: this program ") || !strings.HasSuffix(got, test.want+"\n") {
				t.Errorf("got code %d and\n%s", code, got)
			}
		})
	}
}

// TestDomainLibraryVersion checks the message for a library that doesn't have
// what the compiler needs.
func TestDomainLibraryVersion(t *testing.T) {
	manifest, err := os.ReadFile(filepath.Join("..", "domain", "package.json"))
	if err != nil || !strings.Contains(string(manifest), `"version": "0.1.0"`) {
		t.Errorf("the compiler names another version than package.json has: %v", err)
	}
	for name, answer := range map[string]string{
		"no answer":        "",
		"other parameters": "const answer = fn(domains: [reflection.Constant<Domain>]) -> Answer { return Answer { code: 0, text: \"\", data: \"\", notes: nil } }\n",
		"another result":   "const answer = fn(domains: [reflection.Constant<Domain>], question: String) -> String { return \"\" }\n",
		"other domains":    "const answer = fn(domains: [reflection.Constant<Answer>], question: String) -> Answer { return Answer { code: 0, text: \"\", data: \"\", notes: nil } }\n",
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			library := "import \"reflection\"\ntype Domain struct { name String }\ntype Answer struct {\n\tcode Number\n\ttext String\n\tdata String\n\tnotes String?\n}\n" + answer
			files := map[string]string{"main.caja": "import { Domain } from \"@caja/domain\"\nconst a = Domain { name: \"A\" }\n"}
			files["node_modules/@caja/domain/index.caja"] = library
			_, err := compileWithDomains(t, folder, files)
			const want = "the installed version of @caja/domain doesn't fit this version of caja. Suggestion: npm install @caja/domain@0.1.0 (node_modules/@caja/domain/index.caja:1)"
			if err == nil || err.Error() != want {
				t.Errorf("got %v", err)
			}
		})
	}
}

// TestDomainReadme asks the example in the package's README.
func TestDomainReadme(t *testing.T) {
	text, err := os.ReadFile(filepath.Join("..", "domain", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, _ := strings.Cut(string(text), "```\n")
	example, _, _ := strings.Cut(after, "```\n")
	o := newOracle(t, map[string]string{"main.caja": example})
	o.expect(4, "Not valid. It breaks 1 rule:\n  isReal: A trip has at least one day, and isn't free", "verify", "Trip", `{"days": 0, "price": 10}`)
	o.expect(0, "5", "run", "pricePerDay", `{"trip": {"days": 2, "price": 10}}`)
	o.expect(0, `{"days":0,"price":500}`, "generate", "Trip", "--invalid")
}
