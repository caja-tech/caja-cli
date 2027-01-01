# @caja/domain

Says what belongs together in a business, so that people and agents can ask a [Caja](https://www.cajalang.com) program about it: what is there, is this valid, what does this action give, and can I have an example?

```
import { description, domain, concepts, concept, rules, rule, actions, action, generators, generator } from "@caja/domain"

type Trip struct {
	days Number
	@description("For everything, in euros")
	price Number
}

@description("A trip has at least one day, and isn't free")
const isReal = fn(trip: Trip) -> Boolean { return trip.days >= 1 and trip.price > 0 }

const pricePerDay = fn(trip: Trip) -> Number { return trip.price / trip.days }

const makeTrip = fn(seed: Number) -> Trip { return Trip { days: seed % 5, price: seed * 100 } }

@description("Everything that we sell")
const travel = domain("Travel") {
	concepts { concept(::Trip) }
	rules { rule(::isReal) }
	actions { action(::pricePerDay) }
	generators { generator(::makeTrip) }
}
```

```bash
caja ask -f travel.caja describe
caja ask -f travel.caja verify Trip '{"days": 0, "price": 10}'
caja ask -f travel.caja run pricePerDay '{"trip": {"days": 2, "price": 10}}'
caja ask -f travel.caja generate Trip --invalid
```

An executable from `caja build -f travel.caja` answers the same: `./travel describe`. `./travel help` shows all options.

**Draft or release:** `describe` ends with "Draft", unless `caja release` built the program, which needs tests that pass. Then it says how many test files did. Agents hear it when they connect, so they know what they can rely on.

This package isn't on npm yet, so link this folder into `node_modules/@caja/domain` by hand.

## For agents

With one more line, and `exposeMCP` in the import, the program answers agents over [MCP](https://modelcontextprotocol.io), on standard input and output:

```
exposeMCP(travel)
```

For Claude Code:

```bash
claude mcp add travel -- /path/to/travel
```

If the program is in a container image, the command is `docker run -i --rm <image>`. Each agent then has a container of its own.

- **It goes below all domains.** The subdomains of `travel` are offered too, and a subdomain can be offered alone. To offer several domains, put them under a common one.
- **Rules count although their domain isn't offered,** because data that breaks them isn't valid.

Several questions can run at the same time. The tools are `describe`, `verify`, `generate`, `add` and `universe`, and one for each action, such as `run_pricePerDay`. An agent doesn't see the source. `@description` is what it has to understand your domain by, so describe what a name alone doesn't say.

- **While you write a model,** let the agent start `caja run --watch -f travel.caja`. It stays connected, and always gets answers from the current code. If that has errors, every question gets them as its answer.
- **A question may take 10 seconds.** `exposeMCP(travel, timeoutSeconds: 60)` changes that.
- **`log` writes to standard error** in such a program.

## Over HTTP

`exposeHTTP(travel)` answers on `http://127.0.0.1:8080`, until the program is stopped:

```bash
curl localhost:8080/describe
curl localhost:8080/verify/Trip -d '{"days": 0, "price": 10}'
curl localhost:8080/run/pricePerDay -d '{"trip": {"days": 2, "price": 10}}'
curl localhost:8080/generate/Trip -d '{"count": 3, "invalid": true}'
curl localhost:8080/add -d '{"Travel.Trip": [{"days": 2, "price": 10}]}'
curl localhost:8080/universe
```

The answers are what `--json` gives. The status is 200 also for data that breaks a rule, 400 for a question that can't be answered, and 500 for a failure.

**Agents ask at `/mcp`,** with the same tools as over `exposeMCP`. Many can share one server:

```bash
claude mcp add --transport http travel http://127.0.0.1:8080/mcp
```

**For others,** such as from outside of a container, open it:

```
exposeHTTP(travel, port: 8080, host: "0.0.0.0")
```

It then needs a token of at least 16 characters, and only starts if there is one:

```bash
CAJA_ORACLE_TOKEN=<token> ./travel
curl http://<address>:8080/describe -H 'Authorization: Bearer <token>'
```

- **There is no HTTPS.** In a public network, put a proxy with HTTPS in front of it, or somebody could read the token on the way.
- **`isPublic: true`** lets everybody ask without a token. If `CAJA_ORACLE_TOKEN` is set, it's still needed.
- **Other websites are always refused.**
- **`timeoutSeconds`** changes the 10 seconds that a question may take.
- **`caja run --watch`** starts the server again after a change. While the code has errors, it is stopped, because the old rules could mislead. For a moment after a change, an answer can still come from the code before it.

**Both ways at once** need one of them in the background. The server goes on when the agent is gone:

```
async exposeMCP(travel)
exposeHTTP(travel)
```

But if each agent starts a copy of its own, the second one stops, because the port is taken. For several agents, expose only one way.

## The five sections

| Section | Holds | What for |
|---|---|---|
| `concepts` | Types | What the domain is about |
| `rules` | Functions that return a `Boolean` | When data is valid |
| `laws` | Functions that take lists of concepts, and return a `Boolean` | When all data together is valid |
| `actions` | Functions that calculate something | What can be done |
| `generators` | Functions that make a concept from a number, the seed | Examples |

All are ordinary types and functions, and can be used without the domain. A section can be left out. `subdomain("Hotels", travel) { ... }` makes the domain `Travel.Hotels`.

**Which domains count.** Every constant with a domain, in the main file and in the files of the project that it imports. Not those in packages, and not `private` ones.

## Laws and universes

Two trips can be valid, and still not fit together. What has to be true for all data at once is a law:

```
@description("No two trips have the same number")
const numbersAreUnique = fn(trips: [Trip]) -> Boolean { return allDifferent(trips |>> numberOf) }

const travel = domain("Travel") {
	concepts { concept(::Trip) }
	laws { law(::numbersAreUnique) }
}
```

- **It takes lists of concepts,** of any domain that is exposed with it, and gets all instances.
- **It has to be true for empty lists.**
- **It may break for something else at the same time.** All laws run, so one that looks up a customer has to cope with a missing one. Let another law be about that.
- **It gets no duplicates,** because equal instances count as one. If there can be two equal ones, such as two payments of 50 euros on one day, give them a field that tells them apart.
- **It should be fast.** One that compares each trip with each other one takes 100 times as long for 10 times as many. The sets of [@caja/collections](../collections) help, and so does its `allDifferent`.

A universe is a set of valid sample data, for whoever needs an example. It isn't a database. As a file, it has a list for each concept by its full name:

```json
{ "Travel.Trip": [{ "days": 3, "price": 100 }] }
```

```bash
caja ask -f travel.caja universe trips.json
```

First, everything has to fit its concept. Then the rules are checked, also those about something inside of an instance, such as the lines of an order. If no rule is broken, the laws come last, so they can rely on the rules. The answer is the same universe without duplicates, which can be saved as a file again, or everything that is wrong:

```
This universe isn't valid:
  Travel.Trip[2] breaks isReal: A trip has at least one day, and isn't free
```

Positions begin at 0. `universe trips.json Trip` shows only the trips, and `--json` gives what is wrong for a program. Rules that couldn't be checked are listed on standard error.

### While the program runs

A program with `exposeMCP` or `exposeHTTP` keeps a universe in its memory. It's empty at first, and only `add` changes it:

| As a tool | Over HTTP | |
|---|---|---|
| `add` | `POST /add` | Adds instances, in the format of the file |
| `universe` | `GET /universe`, `GET /universe/Trip` | Shows what is there |

- **`add` adds all or nothing.** If something breaks a rule or a law, the answer says what, and nothing changes. What is there already is no error.
- **Add together what belongs together,** and as much as possible at once. Each law runs once for each `add`, if it is about a concept with new instances.
- **As a tool, `universe` shows 100 of each concept,** and says how to get more. Over HTTP, it's all of them.
- **There can be 100,000 instances,** and 100 million characters of JSON. With that many in the [examples](examples), one addition takes 0.3 to 1.4 seconds, and the start 4 to 6.
- **Nothing can be changed or removed,** because these are samples and not the records of a business. For other samples, start with another file.
- **With `exposeHTTP`, everybody shares one universe.** With `exposeMCP`, each agent starts its own program, and so has its own. Agents that work together should use `/mcp`.
- **It's gone when the program ends.** To keep it, save it, and start with it again:

```bash
curl localhost:8080/universe > trips.json
./travel --universe trips.json
caja run -f travel.caja -- --universe trips.json
```

If anything in the file is wrong, the program says what, and doesn't start.

**With `caja run --watch`, the universe stays when you change the code.** Everything in it is checked again. What isn't valid any more is left out, and the terminal and the tool `universe` say what and why. It comes back when a later change makes it valid again. If what is left breaks a law, the universe is empty until that is fixed. This also holds for code with errors, and for a program that fails. Only the end of `caja run` ends it.

## Questions

- **`verify` with a concept** runs every rule that takes only this concept, in whichever domain the rule is. Rules that need something else are listed as not checked: those that also take other data, and those about a part, such as the lines of an order. Laws are listed too. To check one, use its name and an object with all of its parameters. If no rule could be checked, `valid` is `null` in the JSON.
- **`generate`** gives valid samples. `--invalid` gives samples that break some rule, and `--breaks isReal` those that break this one. It tries one seed after the other, up to 1,000 for each sample. The rules decide which sample is valid, not the generator.
- **Names** can be short, `Trip`, or full, `Travel.Trip`. A short name that stands for several things is refused.
- **Rules, laws, actions and generators only calculate.** One that logs, reads or writes files, or uses the network is a compile error. The clock and random numbers are fine, and `describe` shows which rules and actions depend on them.
- **The rest of the program** can do more. But then it can't be asked from the command line, since each question there runs the top level again. Lines with `exposeMCP` and `exposeHTTP` are fine.

| Exit code | Meaning |
|---|---|
| 0 | Answered, and the data breaks no rule |
| 1 | The program failed, or no sample was found |
| 2 | The question can't be answered: wrong usage, unreadable data, an unknown name |
| 4 | The data breaks a rule |

## Examples

Three complete models are in [examples](examples), each with laws, a `universe.json` to start with, and questions and answers: [trips](examples/trips/trips.caja), [accounting](examples/accounting/accounting.caja) in several files, and [orders](examples/orders/orders.caja) with a union for their state. The first is for agents that start it, the second is a server, and the third is both.
