// Package il models Caja IL and generates it from an analyzed program. The
// language itself is specified in docs/runtime/IL.md.
package il

import (
	"fmt"
	"strings"
	"unicode"
)

// Version is the IL version this package writes.
const Version = 1

// Type is an IL type as written in the file.
type Type string

const (
	Number  Type = "Number"
	String  Type = "String"
	Boolean Type = "Boolean"
	Any     Type = "Any"
	Nothing Type = "Nothing"
)

// Module is a whole program.
type Module struct {
	Files     []string
	Needs     []string
	Entry     string
	Globals   []Variable
	Functions []*Function
}

// Variable is a register, a parameter or a global. Its name has no sigil.
type Variable struct {
	Name string
	Type Type
}

type Function struct {
	Name       string
	Parameters []Variable
	Result     Type
	Registers  []Variable
	Body       []Line
}

// Line is a Label, a Location or an Instruction.
type Line interface{ write(b *strings.Builder) }

type Label string

// Location says which source line the instructions after it come from.
type Location struct{ File, Line int }

type Instruction struct {
	Name     string
	Operands []Operand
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
	registers := make([]string, len(arguments))
	for i, argument := range arguments {
		registers[i] = "%" + argument
	}
	return Operand(target + "(" + strings.Join(registers, ", ") + ")")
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

func (f *Function) write(b *strings.Builder) {
	parameters := make([]string, len(f.Parameters))
	for i, parameter := range f.Parameters {
		parameters[i] = fmt.Sprintf("%%%s: %s", parameter.Name, parameter.Type)
	}
	fmt.Fprintf(b, ".func @%s(%s) -> %s\n", f.Name, strings.Join(parameters, ", "), f.Result)
	for _, register := range f.Registers {
		fmt.Fprintf(b, "  .reg %%%s: %s\n", register.Name, register.Type)
	}
	for _, line := range f.Body {
		line.write(b)
	}
	b.WriteString(".end\n")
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
	b.WriteByte('\n')
}
