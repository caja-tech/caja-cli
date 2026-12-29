# BUG-3: writing through `?.` crashes when the value is nil

- **Fixed in:** `d9afb26` (fix(compiler): skip writes through ?. when the value is nil)
- **Where:** `internal/pipeline/compiler/transpiler.go`
- **Test:** `TestSafeWritesToNilDoNothing`

## The bug

`a?.b` means "if `a` is nil, stop here". Reading worked. The analyzer also requires `?.` to write to a field of a nullable value, but the compiler ignored it and generated a plain write. When the value was nil, the program crashed with:

```
error: runtime error: invalid memory address or nil pointer dereference
```

So the language made you write the safe form, and the safe form was not safe.

## When it happens

**1. A write to a field of a nil value:**

```caja
type Node struct {
	value Number
	next Node?
	tags [String]
}
let node: Node? = nil
node?.value = 5 // crashed, should do nothing
```

**2. A nil further along the path:**

```caja
let node: Node? = Node { value: 1, next: nil, tags: [] }
node?.next?.value = 5 // crashed, because next is nil
```

**3. A write to an element reached through `?.`:**

```caja
let node: Node? = nil
node?.tags[0] = "x" // crashed
```

It worked when every value on the path was present, so tests that only covered that case passed.

## The solution

The write is now wrapped in a check of everything that comes before a `?.`, from the outside in (`safeObjects` and `guardSafeWrite`). `node?.next?.value = 5` becomes, in the generated Go:

```go
if node != nil && node.Next != nil {
	node.Next.Value = 5.0
}
```

When the write is skipped, **the new value isn't evaluated either**. In `node?.value = compute()`, `compute` is not called if `node` is nil.
