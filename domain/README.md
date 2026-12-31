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

Several questions can run at the same time. The tools are `describe`, `verify`, `generate`, and one for each action, such as `run_pricePerDay`. An agent doesn't see the source. `@description` is what it has to understand your domain by, so describe what a name alone doesn't say.

- **While you write a model,** let the agent start `caja run --watch -f travel.caja`. It stays connected, and always gets answers from the current code. If that has errors, every question gets them as its answer.
- **A question may take 10 seconds.** `exposeMCP(travel, timeoutSeconds: 60)` changes that.
- **`log` writes to standard error** in such a program.

## Over HTTP

This is for other programs. Agents use `exposeMCP`.

`./travel serve` answers on `http://127.0.0.1:8080`, or on another `--port`:

```bash
curl localhost:8080/describe
curl localhost:8080/verify/Trip -d '{"days": 0, "price": 10}'
curl localhost:8080/run/pricePerDay -d '{"trip": {"days": 2, "price": 10}}'
curl localhost:8080/generate/Trip -d '{"count": 3, "invalid": true}'
```

The answers are what `--json` gives. The status is 200 also for data that breaks a rule, 400 for a question that can't be answered, and 500 for a failure.

**For others,** such as from outside of a container, open it and give them a token:

```bash
CAJA_ORACLE_TOKEN=<at least 16 characters> ./travel serve --host 0.0.0.0
curl http://<address>:8080/describe -H 'Authorization: Bearer <token>'
```

The server has no HTTPS. In a public network, put a proxy with HTTPS in front of it, or somebody could read the token on the way. `--no-token` lets everybody ask. Requests from other websites are always refused.

## The four sections

| Section | Holds | What for |
|---|---|---|
| `concepts` | Types | What the domain is about |
| `rules` | Functions that return a `Boolean` | When data is valid |
| `actions` | Functions that calculate something | What can be done |
| `generators` | Functions that make a concept from a number, the seed | Examples |

All are ordinary types and functions, and can be used without the domain. A section can be left out. `subdomain("Hotels", travel) { ... }` makes the domain `Travel.Hotels`.

**Which domains count.** Every constant with a domain, in the main file and in the files of the project that it imports. Not those in packages, and not `private` ones.

## Questions

- **`verify` with a concept** runs every rule that takes only this concept, in whichever domain the rule is. Rules that need something else are listed as not checked: those that also take other data, and those about a part, such as the lines of an order. To check one, use the rule's name and an object with all of its parameters. If no rule could be checked, `valid` is `null` in the JSON.
- **`generate`** gives valid samples. `--invalid` gives samples that break some rule, and `--breaks isReal` those that break this one. It tries one seed after the other, up to 1,000 for each sample. The rules decide which sample is valid, not the generator.
- **Names** can be short, `Trip`, or full, `Travel.Trip`. A short name that stands for several things is refused.
- **Rules, actions and generators only calculate.** One that logs, reads or writes files, or uses the network is a compile error. The clock and random numbers are fine, and `describe` shows which rules and actions depend on them.
- **The rest of the program** can do more. But then it can't be asked from the command line, since each question there runs the top level again. A line with `exposeMCP` is fine.

| Exit code | Meaning |
|---|---|
| 0 | Answered, and the data breaks no rule |
| 1 | The program failed, or no sample was found |
| 2 | The question can't be answered: wrong usage, unreadable data, an unknown name |
| 4 | The data breaks a rule |

## Examples

Three complete models are in [examples](examples), each with questions and answers: [trips](examples/trips/trips.caja), [accounting](examples/accounting/accounting.caja) in several files, and [orders](examples/orders/orders.caja) with a union for their state.
