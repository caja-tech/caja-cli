// Package il models Caja IL and generates it from an analyzed program. The
// language itself is specified in docs/runtime/IL.md.
package il

import (
	"fmt"
	"strings"
	"unicode"

	"caja-cli/internal/pipeline/analyzer/symbol"
)

// Version is the IL version this package writes.
const Version = 1

// Type is an IL type. Two types are the same if == says so.
type Type interface{ String() string }

type Basic string

const (
	Number   Basic = "Number"
	String   Basic = "String"
	Boolean  Basic = "Boolean"
	Date     Basic = "Date"
	Instant  Basic = "Instant"
	Duration Basic = "Duration"
	Any      Basic = "Any"
	Nothing  Basic = "Nothing"
	Router   Basic = "Router"
	Client   Basic = "Client"
	Limiter  Basic = "Limiter"
	Tools    Basic = "Tools"
	Pass     Basic = "Pass"
)

// Shared is shared memory with a value. Like the type of a variable, it is
// never a part of another type.
type Shared struct{ Value Type }

type Array struct{ Item Type }

type Map struct{ Key, Value Type }

// Nullable is made by OrNil, so that it never holds Any or another Nullable.
type Nullable struct{ Value Type }

// Named is a struct or a union.
type Named string

// Callable is the type of a function. Its parameters are a linked list instead
// of a slice, so that == works.
type Callable struct {
	parameters parameterList
	Result     Type
}

type parameterList struct {
	first Type
	// rest is another parameterList, or nil after the last parameter.
	rest any
}

// Cell is the type of a register whose variable is shared with closures, and
// Active of one with a reactive variable. They are never a part of another
// type.
type Cell struct{ Value Type }
type Active struct{ Value Type }

// Task is what async gives. Its Result can be Nothing.
type Task struct{ Result Type }

func NewCallable(parameters []Type, result Type) Callable {
	var list parameterList
	for i := len(parameters) - 1; i >= 0; i-- {
		list = parameterList{parameters[i], list}
	}
	return Callable{list, result}
}

func (t Callable) Parameters() []Type {
	var parameters []Type
	for list := t.parameters; list.first != nil; list = list.rest.(parameterList) {
		parameters = append(parameters, list.first)
	}
	return parameters
}

func (t Basic) String() string { return string(t) }
func (t Named) String() string { return string(t) }
func (t Array) String() string { return "[" + t.Item.String() + "]" }
func (t Map) String() string   { return "map[" + t.Key.String() + "]" + t.Value.String() }

func (t Task) String() string   { return "Task<" + t.Result.String() + ">" }
func (t Cell) String() string   { return "Cell<" + t.Value.String() + ">" }
func (t Active) String() string { return "Active<" + t.Value.String() + ">" }
func (t Shared) String() string { return "Shared<" + t.Value.String() + ">" }

func (t Callable) String() string {
	var parameters []string
	for _, parameter := range t.Parameters() {
		parameters = append(parameters, parameter.String())
	}
	return "fn(" + strings.Join(parameters, ", ") + ") -> " + t.Result.String()
}

func (t Nullable) String() string {
	switch t.Value.(type) {
	case Map, Callable:
		// Otherwise the ? would belong to the map's values, or the result.
		return "(" + t.Value.String() + ")?"
	}
	return t.Value.String() + "?"
}

// OrNil returns the type that also allows nil.
func OrNil(t Type) Type {
	if _, ok := t.(Nullable); ok || t == Any {
		return t
	}
	return Nullable{t}
}

// NotNil returns the type without nil.
func NotNil(t Type) Type {
	if nullable, ok := t.(Nullable); ok {
		return nullable.Value
	}
	return t
}

// Module is a whole program.
type Module struct {
	Files []string
	Needs []string
	Entry string
	// Oracle is the function that answers questions about the program's
	// domains, or empty if it has none. Refusals are the lines because of which
	// nobody can ask it.
	Oracle   string
	Refusals []Use
	// Options are the files that whoever starts the program can name.
	Options   []string
	Types     []TypeDeclaration
	Globals   []Variable
	Functions []*Function
}

// Variable is a register, a parameter or a global. Its name has no sigil.
type Variable struct {
	Name string
	Type Type
}

// TypeDeclaration is a struct, or a union if it has variants.
type TypeDeclaration struct {
	Name   Named
	Fields []Variable
	// Hidden is a field that the text form and JSON leave out, if any.
	Hidden   *Variable
	Variants []Named
}

type Function struct {
	Name   string
	IsMemo bool
	// Captures are the values a closure of this function holds.
	Captures   []Variable
	Parameters []Variable
	Result     Type
	Registers  []Variable
	Body       []Line
	// source is the Caja function this one comes from, if any.
	source *symbol.FunctionSymbol
}

// Type is the type of a closure of this function.
func (f *Function) Type() Callable {
	parameters := make([]Type, len(f.Parameters))
	for i, parameter := range f.Parameters {
		parameters[i] = parameter.Type
	}
	return NewCallable(parameters, f.Result)
}

// Line is a Label, a Location or an Instruction.
type Line interface{ write(b *strings.Builder) }

type Label string

// Location says which source line the instructions after it come from.
type Location struct{ File, Line int }

type Instruction struct {
	Name     string
	Operands []Operand
	// Comment is for the reader only.
	Comment string
}

// Operand is one operand, already in its written form.
type Operand string

// Discard stands for the missing result of a callee that returns nothing.
const Discard Operand = "_"

func Register(name string) Operand { return Operand("%" + name) }
func Global(name string) Operand   { return Operand("@" + name) }
func Target(label string) Operand  { return Operand(label) }

// Text is a string literal.
func Text(value string) Operand {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range value {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if unicode.IsPrint(r) {
				b.WriteRune(r)
			} else {
				fmt.Fprintf(&b, `\u{%X}`, r)
			}
		}
	}
	b.WriteByte('"')
	return Operand(b.String())
}

// Call is a call operand. A function's name starts with "@"; a built-in's
// doesn't. Arguments are register names.
func Call(target string, arguments []string) Operand {
	return Operand(target) + "(" + registerList(arguments) + ")"
}

func registerList(names []string) Operand {
	registers := make([]string, len(names))
	for i, name := range names {
		registers[i] = "%" + name
	}
	return Operand(strings.Join(registers, ", "))
}

// Path is the place get reads and set writes. A step is ".field" or "[%index]".
func Path(root string, steps []string) Operand {
	return Register(root) + Operand(strings.Join(steps, ""))
}

// Capturing is what closure and react take: a function, and what it is given.
func Capturing(function Operand, given []Operand) Operand {
	return function + " [" + operandList(given) + "]"
}

func operandList(operands []Operand) Operand {
	list := make([]string, len(operands))
	for i, operand := range operands {
		list[i] = string(operand)
	}
	return Operand(strings.Join(list, ", "))
}

// stage is a function in a stream. A safe one drops nil.
type stage struct {
	function string
	safe     bool
}

// Stages is what the elements of a stream go through.
func Stages(stages []stage) Operand {
	list := make([]string, len(stages))
	for i, stage := range stages {
		list[i] = "%" + stage.function
		if stage.safe {
			list[i] = "safe " + list[i]
		}
	}
	return Operand("[" + strings.Join(list, ", ") + "]")
}

// List is the items of a new array.
func List(registers []string) Operand {
	return "[" + registerList(registers) + "]"
}

// Pairs is the content of a new map or struct: keys and values in turn.
func Pairs(keysAndValues []string) Operand {
	if len(keysAndValues) == 0 {
		return "{}"
	}
	var b strings.Builder
	for i := 0; i < len(keysAndValues); i += 2 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(" " + keysAndValues[i] + ": %" + keysAndValues[i+1])
	}
	return Operand("{" + b.String() + " }")
}

// String returns the module as the text of a .cajail file.
func (m *Module) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, ".il %d\n", Version)
	for i, name := range m.Files {
		fmt.Fprintf(&b, ".file %d %s\n", i, Text(name))
	}
	if len(m.Needs) > 0 {
		fmt.Fprintf(&b, ".needs %s\n", strings.Join(m.Needs, ", "))
	}
	fmt.Fprintf(&b, ".entry @%s\n", m.Entry)
	if m.Oracle != "" {
		fmt.Fprintf(&b, ".oracle @%s\n", m.Oracle)
	}
	for _, use := range m.Refusals {
		fmt.Fprintf(&b, ".refuse %s %d %d\n", use.Effect, use.File, use.Line)
	}
	for _, name := range m.Options {
		fmt.Fprintf(&b, ".option %s\n", Text(name))
	}
	if len(m.Types) > 0 {
		b.WriteByte('\n')
	}
	for _, declaration := range m.Types {
		declaration.write(&b)
	}
	if len(m.Globals) > 0 {
		b.WriteByte('\n')
	}
	for _, global := range m.Globals {
		fmt.Fprintf(&b, ".global @%s: %s\n", global.Name, global.Type)
	}
	for _, function := range m.Functions {
		b.WriteByte('\n')
		function.write(&b)
	}
	return b.String()
}

func (d TypeDeclaration) write(b *strings.Builder) {
	if len(d.Variants) > 0 {
		variants := make([]string, len(d.Variants))
		for i, variant := range d.Variants {
			variants[i] = string(variant)
		}
		fmt.Fprintf(b, ".type union %s = %s\n", d.Name, strings.Join(variants, " | "))
		return
	}
	fields := make([]string, len(d.Fields))
	for i, field := range d.Fields {
		fields[i] = fmt.Sprintf("%s: %s", field.Name, field.Type)
	}
	if d.Hidden != nil {
		fields = append(fields, fmt.Sprintf("hidden %s: %s", d.Hidden.Name, d.Hidden.Type))
	}
	fmt.Fprintf(b, ".type struct %s { %s }\n", d.Name, strings.Join(fields, ", "))
}

func (f *Function) write(b *strings.Builder) {
	b.WriteString(".func ")
	if f.IsMemo {
		b.WriteString("memo ")
	}
	b.WriteString("@" + f.Name)
	if len(f.Captures) > 0 {
		b.WriteString(" [" + variableList(f.Captures) + "] ")
	}
	fmt.Fprintf(b, "(%s) -> %s\n", variableList(f.Parameters), f.Result)
	for _, register := range f.Registers {
		fmt.Fprintf(b, "  .reg %%%s: %s\n", register.Name, register.Type)
	}
	for _, line := range f.Body {
		line.write(b)
	}
	b.WriteString(".end\n")
}

func variableList(variables []Variable) string {
	list := make([]string, len(variables))
	for i, variable := range variables {
		list[i] = fmt.Sprintf("%%%s: %s", variable.Name, variable.Type)
	}
	return strings.Join(list, ", ")
}

func (l Label) write(b *strings.Builder) { fmt.Fprintf(b, "%s:\n", string(l)) }

func (l Location) write(b *strings.Builder) { fmt.Fprintf(b, "  .loc %d %d\n", l.File, l.Line) }

func (i Instruction) write(b *strings.Builder) {
	b.WriteString("  " + i.Name)
	for index, operand := range i.Operands {
		if index > 0 {
			b.WriteByte(',')
		}
		b.WriteString(" " + string(operand))
	}
	if i.Comment != "" {
		b.WriteString(" ; " + i.Comment)
	}
	b.WriteByte('\n')
}
