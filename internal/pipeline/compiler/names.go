package compiler

import "strings"

// reservedNames are the names a Caja program may use but the generated Go
// can't: Go's keywords, and what the code around a user's variable refers to.
var reservedNames = wordSet(`
	break case chan const continue default defer else fallthrough for func go
	goto if import interface map package range return select struct switch type
	var

	any append bool byte cap clear close comparable complex complex64
	complex128 copy delete error false float32 float64 imag int int8 int16
	int32 int64 iota len make max min new nil panic print println real recover
	rune string true uint uint8 uint16 uint32 uint64 uintptr

	bufio context csv filepath fmt fnv http io json math net os rand reflect
	runtime signal sort strconv strings sync syscall time unsafe utf8

	asyncTask init main parseDate
`)

func wordSet(words string) map[string]bool {
	set := make(map[string]bool)
	for _, word := range strings.Fields(words) {
		set[word] = true
	}
	return set
}

// goName returns the Go name for a Caja name. Every use of a user's name that
// isn't prefixed with its module has to go through it, except for structs and
// unions: those start with a capital letter, and no reserved name does. The names it changes
// get an underscore at the end, and so do those that would then be the same:
// go becomes go_, and go_ becomes go__.
func goName(name string) string {
	if reservedNames[strings.TrimRight(name, "_")] {
		return name + "_"
	}
	return name
}
