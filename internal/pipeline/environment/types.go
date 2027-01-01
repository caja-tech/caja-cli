package environment

// ObjectType tags the kind of a type. The analyzer and the IL generator share
// it (see symbol.Symbol.Type()).
type ObjectType string

const (
	ANY_OBJ          ObjectType = "Any"
	GENERIC_OBJ      ObjectType = "a type parameter"
	NUMBER_OBJ       ObjectType = "Number"
	STRING_OBJ       ObjectType = "String"
	BOOLEAN_OBJ      ObjectType = "Boolean"
	DATE_OBJ         ObjectType = "Date"
	INSTANT_OBJ      ObjectType = "Instant"
	DURATION_OBJ     ObjectType = "Duration"
	SCRIPT_OBJ       ObjectType = "Script"
	FUNCTION_OBJ     ObjectType = "Function"
	BUILTIN_OBJ      ObjectType = "Builtin"
	ARRAY_OBJ        ObjectType = "Array"
	MAP_OBJ          ObjectType = "Map"
	RETURN_VALUE_OBJ ObjectType = "RETURN_VALUE"
	MODULE_OBJ       ObjectType = "MODULE"
	NULL_OBJ         ObjectType = "NULL"
	ASYNC_OBJ        ObjectType = "Async"
	SHARED_OBJ       ObjectType = "Shared"
)

// IsReferenceType reports whether a value of the given type is passed/shared
// by reference rather than by value.
func IsReferenceType(t ObjectType) bool {
	switch t {
	case NUMBER_OBJ, STRING_OBJ, BOOLEAN_OBJ, DATE_OBJ, INSTANT_OBJ, DURATION_OBJ, SCRIPT_OBJ:
		return false
	}
	return true
}
