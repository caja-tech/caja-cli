# Domains: a Caja program as an oracle

A Caja program holds business rules. This design lets people and agents ask a program about them: what is a valid balance sheet, is this one valid, and can you give me an example?

**Status:** implemented. It says what we want and why. [PLAN.md](PLAN.md) has the phases, and what turned out differently.

## The goal

Every Caja executable can answer questions about its own rules from the command line, and over MCP and HTTP if its designer exposes them. An agent doesn't need the source code, which may run in a container that the agent can't look into.

There are four questions:

| Question | Example |
|---|---|
| **Describe** | Which concepts, rules and actions are there, and what do they mean? |
| **Verify** | Is this balance sheet valid? If not, which rules does it break? |
| **Run** | What is the net worth for this balance sheet? |
| **Generate** | Give me a valid balance sheet, or an invalid one |

Two limits are part of the design:

- **An oracle only answers what its program contains.** When there's no rule for something, it says so. It doesn't guess.
- **It's only as right as its rules.** Readable rules and samples help people to notice a wrong one.

## An example

```
import { description, domain, subdomain, concepts, concept, rules, rule, actions, action, generators, generator } from "@caja/domain"

@description("What a company owns and owes on one day")
type BalanceSheet struct {
	@description("Everything the company owns, in euros")
	assets Number
	liabilities Number
	netWorth Number
}

type Invoice struct { total Number }

type Payment struct { amount Number }

@description("Assets must equal liabilities plus net worth")
const balances = fn(sheet: BalanceSheet) -> Boolean {
	return sheet.assets == sheet.liabilities + sheet.netWorth
}

@description("A payment must be for the whole invoice")
const paymentMatches = fn(payment: Payment, invoice: Invoice) -> Boolean {
	return payment.amount == invoice.total
}

const netWorthOf = fn(sheet: BalanceSheet) -> Number {
	return sheet.assets - sheet.liabilities
}

# Every third sheet is wrong on purpose, so there are invalid samples too.
const bsGenerator = fn(seed: Number) -> BalanceSheet {
	let assets = 1000 + (seed * 7919) % 5000
	let liabilities = (seed * 3571) % assets
	let mistake = if (seed % 3 == 0) { 1 } else { 0 }
	return BalanceSheet { assets: assets, liabilities: liabilities, netWorth: assets - liabilities + mistake }
}

@description("Everything about the company's money")
const finance = domain("Finance")

@description("Balance sheets, invoices and payments")
const accounting = subdomain("Accounting", finance) {
	concepts {
		concept(::BalanceSheet)
		concept(::Invoice)
		concept(::Payment)
	}
	rules {
		rule(::balances)
		rule(::paymentMatches)
	}
	actions { action(::netWorthOf) }
	generators { generator(::bsGenerator) }
}
```

## Domains

A domain only says what belongs together. Its parts stay ordinary types and functions, which can be tested, imported and used without it.

| Section | Holds | Answers |
|---|---|---|
| `concepts` | Types | Describe |
| `rules` | Functions that return a `Boolean` | Verify |
| `actions` | Functions that calculate something | Run |
| `generators` | Functions that make a concept from a seed | Generate |

- **Rules run only when someone verifies.** Invalid data can exist, so it can be explained and generated.
- **Domains are a library written in Caja,** the package `@caja/domain`. `domain`, `rules`, `rule` and the others are ordinary functions, and the language knows nothing about domains. So `domain` isn't a keyword.
- **Domains are exposed automatically.** The program offers every constant that holds a domain, because domains have no other use.
- **The designer writes the generators.** Caja doesn't invent samples. A concept without a generator gets the answer that there is none.
- **The rules decide whether a sample is valid,** not its generator. The same seed always gives the same sample.

## What the language needs

These four features are general. Any library can use them.

### 1. Shapes: `::`

`::` before the name of a type or function gives its shape: what the compiler knows about it, as a value.

```
::BalanceSheet     # Shape<BalanceSheet>
::balances         # FunctionShape<Boolean>
```

The types are in a new built-in module, `reflection`. `::` works without importing it.

```
type Field struct {
	name String
	kind String
	id String                   # tells types with the same name apart
}

type Shape<T> struct {
	name String
	id String
	parts [String]              # the types inside of it, at any depth
	fields [Field]
	schema String               # a JSON Schema
	read fn(String) -> Reading<T>  # from JSON
	inside fn(T) -> [Part]      # the values in one that have a type of their own
}

type Reading<T> struct {
	value T?
	problem String?             # why there is no value
}

type FunctionShape<R> struct {
	name String
	parameters [Field]
	result String               # the name of the type it returns
	resultId String
	effects [String]            # what it does outside of the program
	schema String               # a JSON Schema of the arguments
	call fn(String) -> Reading<R>  # with the arguments as a JSON object
}
```

**Why it's needed.** A generic function can't find out what `T` is called or which fields it has, so a library can't read a `BalanceSheet` from JSON by itself. A function also doesn't know its own name, and an oracle has to say which rule was broken.

**Why functions have shapes.** A rule can then take any number of concepts, and rules about different concepts fit in one list.

**Limits:**

- Only for declared names, such as `::balances` or `::shop.Product`. Not for functions without a name, parameters, or variables that hold a function.
- Not for a type parameter: `::T` is an error. A generic function takes the shape as a parameter.
- `::<` stays the turbofish, which gives type arguments: `box::<Number>(1)`. The next character tells the two apart.
- A line in a block may start with `::`. Today the parser joins such a line to the one above it.

### 2. Annotations: `@`

An annotation is metadata about something in the code. **It never changes how code runs.** Something happens only when other code reads it.

`@name(...)` calls an ordinary function and attaches its result, so anyone can create annotations. `description` isn't built into the language either:

```
type Description struct { text String }

const description = fn(text: String) -> Description {
	return Description { text: text }
}
```

Code reads an annotation by its type, and gets `nil` if there is none:

```
let found = reflection.annotation::<Description>(::balances)
```

- **Where:** above types, fields, functions and top-level constants.
- **Arguments** are fixed values: text, numbers, booleans, dates, enum values, `nil`, and arrays of these. So an editor can show them without running the program.
- **The function** must be pure, and return a struct without type parameters.
- **It runs** only when code looks for an annotation of that item.
- **No repeats:** at most one annotation of each type per item.
- Unknown names and wrong arguments are compile errors, as in any call.

Descriptions are annotations and not comments, because comments are written for developers and may contain internal notes. An annotation is a deliberate choice of what others see.

### 3. Default values for parameters

```
let greet = fn(name: String, greeting: String = "Hello") -> String { ... }

greet("Ana")
```

A default is worked out where the function is called. The domain library uses one so that `domain("Finance")` needs no sections.

### 4. Blocks without parentheses

`rules { ... }` means `rules() { ... }`. Today it's read as a struct literal. Type names must start with a capital letter, so a lowercase name before `{` can only be a function.

## The domain library

A sketch of the main part. The other sections follow the same pattern.

```
type Rule struct {
	name String
	parameters [reflection.Field]
	holds fn(String) -> Boolean?
}

let rule = fn(check: reflection.FunctionShape<Boolean>) -> Rule {
	return Rule { name: check.name, parameters: check.parameters, holds: check.call }
}

union Section = Concepts | Rules | Actions | Generators

let rules = fn(items: [Rule]) -> Section { return Rules { items: items } }
```

`FunctionShape<Boolean>` accepts every function that returns a `Boolean`, so a rule that returns something else is a compile error.

## Asking a program

| Command | What it does |
|---|---|
| `./accounting describe` | Lists the domains with their concepts, rules, actions and descriptions |
| `./accounting verify BalanceSheet '{...}'` | Checks data against the rules |
| `./accounting run netWorthOf '{...}'` | Runs an action and returns its result |
| `./accounting generate BalanceSheet --invalid` | Creates sample data |

These four exist once, and MCP and HTTP only pass questions on to them. So all three give the same answers. `./accounting` alone runs the program as it does today.

### Programs that do more than answer

Finding the domains means running the program's top-level code. If that code also logged something, a question would do so too, and printed text would break MCP over standard output.

So these commands **refuse a program that can log or ask others over the network**, with a message that names the line. `caja check` already finds these lines. `./accounting` alone still runs any program. A server, or tools for agents, are no reason to refuse, and a question doesn't start them.

Rules, actions and generators may never do these things. That is a compile error, with the line.

### Exposing a domain

At first, every executable with domains had an MCP and an HTTP server. But opening a connection is a decision about the product, so the designer makes it, in the code:

```
exposeMCP(finance)
```

```
exposeHTTP(finance, port: 8080)
```

`./accounting` then starts it, without another word on the command line. Without such a line, nothing is exposed. A domain brings its subdomains along, and a subdomain can be exposed alone. The line goes below all domains.

| | `exposeMCP` | `exposeHTTP` |
|---|---|---|
| Way | Standard input and output | A port |
| For | An agent that starts its own copy, such as with `docker run -i` | Apps, websites, and agents that share one server |
| Offers | The MCP tools | `/describe`, `/verify`, `/run`, `/generate`, and the MCP tools at `/mcp` |

**`/mcp` comes with HTTP.** The other addresses are for programs whose authors know them. `/mcp` is how an agent finds out by itself what there is. It has the same messages as standard input and output.

**Each question is a task,** as each request of `http.serve` is. Questions take turns, on several threads, so slow ones don't keep the others waiting. Standard input is a single channel, but each message has an id, and an answer names the id of its question. So answers can come in any order.

**The program runs once,** and not for each question. That's faster, but `const today = date.today()` at the top level then stays the day on which the server started. Inside of a function, it is right.

**Only the domain has to be free of effects.** A program that exposes something uses the network, so it can't be refused for that any more. Rules, actions and generators may still not log or use the network, and that's checked before the program runs. While `exposeMCP` uses standard output, `log` writes to standard error.

**Protection:** only this machine by default. `host: "0.0.0.0"` needs the token in `CAJA_ORACLE_TOKEN`, or `isPublic: true`. Other websites are refused. These are options of `http.listen`, so any program can have them. The token itself never is a value in the program, only the name of its variable.

**`caja ask` only answers single questions,** for trying a model while writing it. It never starts what the program exposes. What was `caja ask ... mcp` and `serve` is `caja run --watch`: it runs the program with whatever it exposes, always from the current code, and keeps agents connected while the code changes.

`exposeMCP` and `exposeHTTP` are functions of `@caja/domain`. The compiler doesn't know them. Below them is a built-in module `mcp`, which offers any functions as tools, also without domains. It exists already.

### MCP tools

- `describe`, `verify` and `generate` are one tool each.
- Every action is a tool of its own, such as `run_netWorthOf`, so agents see its description and parameters directly.

### Verify

```
$ ./accounting verify BalanceSheet '{"assets": 5, "liabilities": 1, "netWorth": 1}'

Not valid. It breaks 1 rule:
  balances: Assets must equal liabilities plus net worth
```

This checks data, not the program. `caja check` is for the program.

- **A concept's name** runs every rule that takes only that concept.
- **A rule's name** runs that rule, which is how to check one that takes several concepts:
  `./accounting verify paymentMatches '{"payment": {...}, "invoice": {...}}'`
- **Rules that didn't run are reported.** Verifying an invoice says that `paymentMatches` wasn't checked. Otherwise "valid" would claim more than we know.
- **Invalid data gives an error code,** so that a script can stop there.

### Reading JSON

Reading is strict, because an oracle shouldn't guess what someone meant. A missing field, an unknown field or a wrong type is refused, with a message that names the field. Data that can't be read is neither valid nor invalid: it isn't a balance sheet.

## The universe

Without a universe, every question stands alone: `generate` makes an invoice and forgets it. A universe is the memory of a domain: a set of instances of its concepts that are valid, each alone and all together. Agents can fill it, and get consistent data from it at any time.

It lives in memory while the program runs, and is empty at first, unless the program starts with one.

### Asking and adding

| Question | What it does to the universe |
|---|---|
| `verify` | Nothing, as today |
| `generate` | Nothing. Whoever wants to keep the samples passes them to `add` |
| `add` | Verifies instances and adds them, or says which rules they break |
| `universe` | Nothing. It returns all instances, or those of one concept |

**Adding is always explicit.** Agents verify data to try something out. If that alone added it, ten variants of one invoice would all stay, and asking would change the next answer. `add` is the only question that changes something. So agents can still use all others without asking their user.

**`add` takes one instance or several, of any concepts.** It adds all or none. A payment and its invoice may only be valid together, so they have to be able to come together.

**It says what it didn't check,** as `verify` does. A rule that takes several concepts, such as `paymentMatches(payment, invoice)`, can't be checked here, because nobody says which payment belongs to which invoice. Laws are for that.

**It also checks the parts of an instance.** A rule about an item runs for each item of an order, wherever it is in there. `verify` only lists such a rule as not checked. For a universe that isn't enough: an order with 500 of a product would get in.

### Laws: rules for the whole universe

Valid instances can still contradict each other. What has to be true for all of them together is a law, in a section of its own:

```
@description("No two orders have the same number")
const ordersAreUnique = fn(orders: [Order]) -> Boolean { ... }

@description("Only adults buy products for adults")
const adultsOnly = fn(orders: [Order], customers: [Customer], products: [Product]) -> Boolean { ... }

const sales = subdomain("Sales", shop) {
	concepts { concept(::Order) }
	rules { rule(::hasItems) }
	laws {
		law(::ordersAreUnique)
		law(::adultsOnly)
	}
}
```

| | Takes | Is about |
|---|---|---|
| Rule | An order | One order, alone |
| Law | All orders, customers and products | How they fit together |

- Each parameter is a list of a concept, and gets all instances of it, with the new ones.
- They run before something is added. If one is broken, nothing is added.
- An empty universe has to satisfy them.
- They run only if no rule is broken, so they can rely on the rules: a law about the first item of each order may expect that there is one.
- They're not in `rules`, because a rule there can take a list too, such as the payments of a single invoice. Only the designer knows which of the two is meant.

**A law can use a rule.** `isOldEnough(customer, product, day)` can't be checked alone, since nobody says who bought what. `adultsOnly` finds the customer and the products of each order, and calls it for them.

**The universe belongs to everything that is exposed together.** So a law can connect concepts of several domains, and its place says nothing about when it runs. One that connects subdomains fits best into the domain above them. If they are in several files, their types need a file without a domain, because the subdomains import the one above, and files can't import each other.

### A set, without duplicates

The instances of a concept are a set: the same value is there once. Adding it again is no error, and the answer says that it was there already.

- **Same means equal in Caja:** every field is equal. The order of the fields in the JSON doesn't matter, and `1.0` is `1`.
- **A hash set finds a value quickly,** however many there are. Different values can have the same hash. Then the set compares the values themselves, and keeps both. The hash never leaves the runtime: it isn't in the JSON, and nobody can use it as an id.
- **It doesn't know which things are the same.** Two invoices with the number 7 and different totals are different values. `numbersAreUnique` is what refuses the second one.
- The instances keep the order in which they were added, so the same steps give the same JSON.

### Starting with a universe

```
./accounting --universe data.json
```

```json
{
	"Finance.Accounting.Invoice": [{ "number": "7", "total": 100 }],
	"Finance.Accounting.Payment": [{ "invoice": "7", "amount": 100 }]
}
```

The file has a list for each concept, by its full name. It's read strictly, and checked like one large `add`.

**If anything in it is wrong, the program doesn't start.** It lists each instance with the rule that it breaks, and where it is: `Shop.Order[2].items[1]`. Positions begin at 0, as in all messages about JSON. With an empty universe instead, an agent would conclude that there are no invoices.

**The domain writes no file.** `universe` answers in the same format, so whoever asks can save it and start with it again.

### Who shares it

- **`exposeHTTP`:** all who ask share one universe, on all threads. Additions happen one after the other, so two that contradict each other can't both get in.
- **`exposeMCP`:** each agent starts its own copy of the program, and so has its own universe. A program that exposes both ways has one.
- **`caja ask`** runs the program for each question, so nothing stays. It can only ask about a file.
- **`caja run --watch`** passes the universe on to the changed program, which checks it again. It keeps the instances that are still valid, and lists the others: "this change makes 3 invoices invalid". If the rest then breaks a law, it starts empty and says why. What was left out comes back when a later change makes it valid again.

**Agents that need the same universe connect to the same server,** at `/mcp`. There is no way to share it between programs that agents start for themselves: each is a process of its own, and a universe that belongs to one of them would be gone with its agent. So the designer decides with the line in the code: `exposeMCP` is for trying things out alone, and `exposeHTTP` for working on the same data.

Each domain that a program exposes has its own universe, with its subdomains.

The library keeps it in a value of the built-in module `shared`, as any program can do.

**Rules, actions and generators don't see the universe.** Only laws get it, as arguments. So all answers still depend only on what they're given.

### Still open for the universe

1. **Changing and removing.** Both need a way to say which invoice is meant, such as a field that identifies a concept. Not in the first version. The model with orders shows what is missing: a placed order can't be marked as paid.
2. **Rules that use the clock.** What was valid when it was added may not be tomorrow. Checking again when someone asks would be exact, but slow.
3. **A limit.** Every addition runs the laws that it can break for the whole universe, and with HTTP others can fill the memory. Laws that look things up in a set are fast enough for 100,000 instances. Those that compare every pair aren't for 10,000. So a universe can have 100,000 instances and 100 million characters of JSON. In the three models, an addition then takes 0.3 to 1.4 seconds.
4. **A smaller sample of it.** Some orders without their customers would break the laws. What was there after an earlier addition is always consistent, since the laws were checked then. But a file is a single addition.
5. **Generators that build on it,** such as one that makes a payment for an invoice that is there.
6. **Questions about all of it,** such as "what is left of each product?". An action only gets what it's given, so agents read the universe and add it up themselves. That works for a few instances, and not for 10,000.

## Decisions, and what we didn't choose

| Decision | Instead of | Why |
|---|---|---|
| A library | `domain ... at ...` as syntax | General features help every library |
| `::name` | `shapeof`, `@name` | Short, and it leaves `@` for annotations |
| One operator for types and functions | `shapeof` and `nameof` | The name is part of the shape |
| The designer exposes a domain | Automatic exposure, which we had first | What a program offers, and to whom, is part of its design |
| `exposeMCP` in the library | `mcp.expose` as a built-in | A built-in would have to know what a domain is |
| `/mcp` as a part of `exposeHTTP` | Only the other addresses | Agents find the tools by themselves |
| `caja run --watch` for agents, too | `caja ask ... mcp` and `serve` | One way to expose a domain, and it's in the code |
| A task for each question | A thread for each | Slow questions can't use up all threads |
| `@description` | Comments, or a line in the block | Deliberate, and the same everywhere |
| Annotations are functions | A fixed list of annotations | Users can create their own |
| Refusing programs with effects | Running them anyway | A question must only answer |
| One MCP tool for each action | A single `run` tool | Agents see its description and parameters |
| Adding to the universe only with `add` | Adding whatever was verified or generated, or an option of `generate` | Asking changes nothing, and `generate` stays read-only for agents |
| Not starting with a universe that isn't valid | Starting with an empty one | Nobody mistakes "refused" for "nothing there" |
| Sharing a universe over HTTP only | A command that connects standard input to a server, or a shared file | There is one owner, and MCP over HTTP exists already |
| `laws { law(...) }` | `universe { rule(...) }`, or finding them by their parameters | "Universe" only means the data. A rule about one invoice can take a list too |
| Written generators | Samples made by Caja | The designer knows what is realistic |

## What we tried

A version of the library runs on today's Caja, with names and shapes written by hand. It found the broken rules, refused an invoice as a balance sheet, ran an action, and found valid and invalid samples by trying one seed after another. `::`, annotations, default values and blocks without parentheses didn't exist at that time, so it says nothing about what depends on them.

## Still open

These came up while writing this down, or were mentioned but never decided. [PLAN.md](PLAN.md) proposes an answer to each.

1. **Which domains count.** Only those of the main file, or also those of the modules it imports? `private` could hide one.
2. **`call` and `read` give `nil`** when the JSON doesn't fit, but a strict message needs the reason. They need a result that carries it.
3. **More about shapes.** A generator's shape needs the name of its result type, to know which concept it makes. Annotations of a field need a way to be read. Enums, unions and nested structs need a description too.
4. **Constrained types.** Data that breaks a `define ... constraints` can't exist, so it should fail while reading, not as a broken rule.
5. **Protection.** `serve` can be reached by others. Who may ask, and what stops an action that never ends?
6. **Before building.** Should `caja` have the same commands for a `.caja` file?
7. **Dates and random values.** An action that uses today's date gives another answer tomorrow. Is that allowed, or refused like logging?

## Later

- **Annotations that Caja itself reads,** such as another name in JSON or a field hidden from logs. They'd have to come from a built-in module.
- **Searching for a counterexample,** such as a valid trip with a negative price. Finding one shows a mistake in the rules. Finding none proves nothing.
- **An MCP server in `caja` itself,** which helps agents to write programs. The one in this design is for using them.
