package compiler

import (
	"fmt"

	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
)

// goComparable are the Go types whose == compares what Caja's does. Go compares
// pointers, which most other values are, by address, and functions not at all.
var goComparable = map[string]bool{"float64": true, "string": true, "bool": true, "time.Duration": true}

// transpileEquality transpiles `left == right`.
func transpileEquality(e *ast.InfixExpression, left, right string, ctx *transpileContext) string {
	leftType, rightType := operandType(e.Left, ctx), operandType(e.Right, ctx)
	_, leftIsNil := e.Left.(*ast.NilLiteral)
	_, rightIsNil := e.Right.(*ast.NilLiteral)
	native := goComparable[leftType] && goComparable[rightType] ||
		rightIsNil && !leftIsNil && canBeNil(leftType) ||
		leftIsNil && !rightIsNil && canBeNil(rightType)
	if native {
		return fmt.Sprintf("(%s == %s)", left, right)
	}
	ctx.usedModules["equal"] = true
	enableInspection(ctx)
	return fmt.Sprintf("caja_equal(%s, %s)", left, right)
}

func operandType(operand ast.Expression, ctx *transpileContext) string {
	sym, _ := ctx.analyzer.GetSymbol(operand)
	return ctx.mapSymbolToGoType(symbol.WithoutActive(sym))
}

func canBeNil(goType string) bool {
	return len(goType) > 0 && goType[0] == '*' || len(goType) > 4 && goType[:5] == "func("
}

// enableInspection requests the runtime that looks into values of any type.
func enableInspection(ctx *transpileContext) {
	for _, module := range []string{"inspect", "reflect", "time", "unsafe"} {
		ctx.usedModules[module] = true
	}
}

const inspectionRuntime = `
// caja_plain returns the value behind the pointers and containers that v is
// wrapped in, or the zero Value for nil. A task stays a pointer.
func caja_plain(v reflect.Value) reflect.Value {
	for {
		switch v.Kind() {
		case reflect.Interface:
			v = v.Elem()
		case reflect.Pointer:
			if v.IsNil() || v.Type().Elem().Name() == "asyncTask" {
				if v.IsNil() {
					return reflect.Value{}
				}
				return v
			}
			if c, ok := v.Interface().(cajaContainer); ok {
				return reflect.ValueOf(c.cajaRawData())
			}
			v = v.Elem()
		case reflect.Func:
			if v.IsNil() {
				return reflect.Value{}
			}
			return v
		default:
			return v
		}
	}
}

// caja_function_id tells functions apart. reflect only gives the address of
// the code, which every closure of a function literal shares.
func caja_function_id(v reflect.Value) unsafe.Pointer {
	f := v.Interface()
	return (*[2]unsafe.Pointer)(unsafe.Pointer(&f))[1]
}
`

const equalityRuntime = `
// caja_equal compares values by content, and functions and tasks by identity.
func caja_equal(a, b any) bool {
	return caja_equal_values(reflect.ValueOf(a), reflect.ValueOf(b))
}

func caja_equal_values(a, b reflect.Value) bool {
	a, b = caja_plain(a), caja_plain(b)
	if !a.IsValid() || !b.IsValid() {
		return a.IsValid() == b.IsValid()
	}
	if a.Kind() != b.Kind() {
		return false
	}
	switch a.Kind() {
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := 0; i < a.Len(); i++ {
			if !caja_equal_values(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Map:
		if a.Len() != b.Len() {
			return false
		}
		values := map[any]reflect.Value{}
		for _, key := range b.MapKeys() {
			values[key.Interface()] = b.MapIndex(key)
		}
		for _, key := range a.MapKeys() {
			value, ok := values[key.Interface()]
			if !ok || !caja_equal_values(a.MapIndex(key), value) {
				return false
			}
		}
		return true
	case reflect.Struct:
		if a.Type() != b.Type() {
			return false
		}
		if t, ok := a.Interface().(time.Time); ok {
			return t.Equal(b.Interface().(time.Time))
		}
		for i := 0; i < a.NumField(); i++ {
			if a.Type().Field(i).IsExported() && !caja_equal_values(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Func:
		return caja_function_id(a) == caja_function_id(b)
	}
	return a.Interface() == b.Interface()
}
`
