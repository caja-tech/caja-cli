# BUG-4: constraints are only checked in `let` and `const`

- **Fixed in:** `461b62e` (fix(compiler): check constraints wherever a value gets a constrained type)
- **Where:** `internal/pipeline/compiler/transpiler.go` and `internal/pipeline/compiler/builtins.go`
- **Test:** `TestConstraintsAreCheckedEverywhere`, `TestConstrainedValuesAreCopies`, `TestUncheckedArrayIsNotAnArrayOfAConstrainedType`

## The bug

A constraint turns a value into nil if it doesn't pass a test. The analyzer accepts a plain value wherever the constrained type is expected, and relies on the compiler to run the test there. The compiler only did that for `let` and `const`. Everywhere else the program passed the analysis and then failed in `go build`, with an error about generated code the user never wrote:

```
cannot use p (variable of type *Person) as *Adult value in return statement
```

Three more problems had the same root:

- A constraint on `Number`, `String` or `Boolean` never built (`cannot convert val (variable of type float64) to type *Positive`).
- A constraint that was declared but not used never built (`validate_Adult declared and not used`).
- Each constrained type was a new Go type, without the methods that sharing and copying need. Returning an `Adult` as a `Person`, or passing it to a function while still using it, didn't build.

## When it happens

All examples use:

```caja
type Person struct {
	age Number
}
define Adult constraints Person with: fn(p: Person) -> Boolean { return p.age >= 18 }
define Positive constraints Number with: fn(n: Number) -> Boolean { return n > 0 }
let bob = Person { age: 10 }
```

None of these built:

```caja
// 1. An argument
let isAdult = fn(a: Adult?) -> Boolean { return a != nil }
isAdult(bob) // should be false

// 2. A result
let check = fn(p: Person) -> Adult? { return p }
check(bob) // should be nil

// 3. An assignment
let someone: Adult? = Person { age: 20 }
someone = bob // should become nil

// 4. A field, in a literal or an assignment
type Team struct {
	lead Adult?
}
let team = Team { lead: bob } // lead should be nil

// 5. The elements of an array
let list: [Adult?] = [bob] // should be [nil]

// 6. A constraint on a Number
let debt: Positive? = -5 // should be nil
```

## The solution

- One function, `transpileValue`, now handles every place where a value is stored, passed or returned. It knows the expected type and adds the check when the value hasn't been checked yet. It covers variables, assignments, arguments (including named arguments, dot calls and tail calls), results, fields, elements, map values and `array.push`.
- A constrained type is now an alias of its base type (`type Adult = Person`), so its values are shared, copied and returned like any other.
- The check works for basic types, treats nil as not passing, and counts as used even if the program never needs it.

## What is still not supported

An existing array can't be used as an array of a constrained type, because its elements were never checked:

```caja
let everyone = [bob]
let adults: [Adult?] = everyone
```

This used to fail in `go build`. It is still an error, but now a clear one: `line 2: [Person] can't be used as [Adult?], because its items were not checked`. The analyzer should report it in the future, so that the editor can show it too.
