package symbol

import "caja-cli/internal/pipeline/environment"

// IsVague reports whether sym is the type of an array or a map that has an
// empty literal in it, so a part of the type is unknown.
func IsVague(sym Symbol) bool {
	switch s := sym.(type) {
	case *ArraySymbol:
		return isUnknown(s.ElementSymbol()) || IsVague(s.ElementSymbol())
	case *MapSymbol:
		return isUnknown(s.Value) || IsVague(s.Value)
	}
	return false
}

func isUnknown(sym Symbol) bool {
	basic, ok := sym.(*BasicSymbol)
	return ok && basic.Type() == environment.ANY_OBJ
}
