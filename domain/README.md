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

`./travel mcp` answers agents over [MCP](https://modelcontextprotocol.io), on standard input and output. For Claude Code:

```bash
claude mcp add travel -- /path/to/travel mcp
```

The tools are `describe`, `verify`, `generate`, and one for each action, such as `run_pricePerDay`. An agent doesn't see the source. `@description` is what it has to understand your domain by, so describe what a name alone doesn't say.

- **While you write a model,** use `caja ask -f travel.caja mcp` instead. It always answers from the current code. If that has errors, every question gets them as its answer.
- **A question may take 10 seconds.** `--timeout 60` after `mcp` changes that.

## Over HTTP

`./travel serve` answers on `http://127.0.0.1:8080`, or on another `--port`:

```bash
curl localhost:8080/describe
curl localhost:8080/verify/Trip -d '{"days": 0, "price": 10}'
curl localhost:8080/run/pricePerDay -d '{"trip": {"days": 2, "price": 10}}'
curl localhost:8080/generate/Trip -d '{"count": 3, "invalid": true}'
```

The answers are what `--json` gives. The status is 200 also for data that breaks a rule, 400 for a question that can't be answered, and 500 for a failure. Agents use `http://127.0.0.1:8080/mcp`.

**MCP without HTTP is enough** for an agent on the same machine. Both answer several questions at a time. HTTP is for agents and programs elsewhere, or for one server with several clients.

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
- **A program that does more than answer** is refused: one that logs, reads or writes files, or uses the network. The clock and random numbers are fine, and `describe` shows which rules and actions depend on them.

| Exit code | Meaning |
|---|---|
| 0 | Answered, and the data breaks no rule |
| 1 | The program failed, or no sample was found |
| 2 | The question can't be answered: wrong usage, unreadable data, an unknown name |
| 4 | The data breaks a rule |

## Examples

Three complete models are in [examples](examples), each with questions and answers: [trips](examples/trips/trips.caja), [accounting](examples/accounting/accounting.caja) in several files, and [orders](examples/orders/orders.caja) with a union for their state.
