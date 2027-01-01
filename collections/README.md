# @caja/collections

Sets, dictionaries, stacks, queues and priority queues for [Caja](https://www.cajalang.com), and functions to search, sort and group lists. It's written in ordinary Caja.

```
import "log"
import { Set, setOf, has, add, indexBy, get } from "@caja/collections"

type Customer struct {
	id Number
	name String
}
const idOf = fn(customer: Customer) -> Number { return customer.id }

const customers = [Customer { id: 1, name: "Ana" }, Customer { id: 2, name: "Ben" }]

const known = setOf(customers |>> idOf)
log.info("is 3 known?", has(known, 3))
log.info("and now?", known.add(3).has(3))

const byId = indexBy(customers, idOf)
log.info("customer 2", get(byId, 2)?.name)
```

This package isn't on npm yet, so link this folder into `node_modules/@caja/collections` by hand.

**All of them are values,** like everything in Caja. `add(set, 3)` gives a new set, and the old one is the same as before.

**Equal means equal in Caja.** `1.0` is `1`, and two structs are the same value if all their fields are equal. Any value that can be JSON can be in a set or be a key, but no functions.

**Nothing there is `nil`,** not an error: `find`, `get`, `top`, `front` and `first`.

## Lists

| Function | Gives | Time |
|---|---|---|
| `all(items, isTrue)`, `any(items, isTrue)` | Whether a test is true for all, or for at least one | n |
| `find(items, isTrue)` | The first item that a test is true for | n |
| `filter(items, isTrue)`, `count(items, isTrue)` | All of them, or how many there are | n |
| `contains(items, item)` | Whether an item is there. To ask often, make a set | n |
| `reversed(items)` | The last one first | n |
| `sortedBy(items, comesBefore)` | Sorted by a function that says whether its first item comes before its second. Items without an order between them stay as they were | n log n |
| `distinct(items)` | Without duplicates, in the same order | n log n |
| `allDifferent(items)` | Whether nothing is there twice | n log n |
| `groupBy(items, keyOf)` | A dictionary with a list for each key | n log n |
| `indexBy(items, keyOf)` | A dictionary with the item for each key. The last one counts | n log n |

"n" means that twice as many items take twice as long. "n log n" is only a little more than that.

## `Set<T>`

| Function | Gives | Time |
|---|---|---|
| `setOf(items)` | A set of a list | n log n |
| `add(set, value)`, `remove(set, value)`, `has(set, value)` | | log n |
| `set.size` | How many there are | 1 |
| `items(set)` | A list. Its order only depends on the values, not on when they came | n |
| `unionOf(a, b)`, `intersectionOf(a, b)`, `differenceOf(a, b)` | What is in one or both, in both, or only in `a` | n log n |
| `isSubsetOf(a, b)` | Whether `b` has all of `a` | n log n |

Two sets are equal if they have the same values.

## `Dictionary<K, V>`

A map in Caja only takes numbers and texts as keys. A dictionary takes any value, such as a date or a struct.

| Function | Gives | Time |
|---|---|---|
| `dictionaryOf(entries)` | From a list of `Entry::<K, V> { key: ..., value: ... }` | n log n |
| `put(dictionary, key, value)`, `removeKey(dictionary, key)` | | log n |
| `get(dictionary, key)` | The value, or `nil` | log n |
| `hasKey(dictionary, key)` | Also tells it for a value that is `nil` | log n |
| `dictionary.size` | How many keys there are | 1 |
| `keysOf(dictionary)`, `valuesOf(dictionary)`, `entriesOf(dictionary)` | Lists, all in the same order | n |

## Stacks and queues

| | Make | Look | Add | Remove | Time |
|---|---|---|---|---|---|
| `Stack<T>`: last in, first out | `stackOf(items)` | `top` | `push` | `pop` | 1 |
| `Queue<T>`: first in, first out | `queueOf(items)` | `front` | `enqueue` | `dequeue` | 1 |
| `PriorityQueue<T>`: the one that comes before all others | `priorityQueueOf(items, comesBefore)` | `first` | `insert` | `removeFirst` | log n |

Removing gives the rest, so look first. The items of a stack or a queue are in its field `items`.

## Good to know

- **The times hold while you go on with the new value.** If you keep the old one too, the first change of the new one copies it.
- **Texts are sorted by their Unicode code points,** so `"Zoe"` comes before `"ana"`, and `"Élan"` after both. To ignore capital letters, compare `string.toLower(a) < string.toLower(b)`.

## Tests

The programs in [tests](tests) write what the `.stdout` file next to them has. `random.caja` compares sets, dictionaries and priority queues with slow versions of them.
