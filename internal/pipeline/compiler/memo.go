package compiler

import (
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
)

// memoCapture is a variable of the code around a function that the function reads.
type memoCapture struct {
	code   string // reads it
	goType string
}

// changingCaptures returns what the memo function name captures that may have
// another value in a later call, which makes it a part of the cache key.
func changingCaptures(name string, function *ast.FunctionLiteral, ctx *transpileContext) ([]memoCapture, error) {
	var captures []memoCapture
	seen := map[definition]bool{}
	written := writtenVariables(ctx)
	unknown := ctx.currentFunctionBody == nil // in a block of the top level
	variables, generics := capturedLocals(function, ctx)
	for _, generic := range generics {
		for _, captured := range generic.captures {
			variables = append(variables, captured.variable)
		}
	}
	for _, variable := range variables {
		token, file, _ := ctx.analyzer.GetDefinition(variable)
		place := definition{token, file}
		sym, _ := ctx.analyzer.GetSymbol(variable)
		if seen[place] || variable.Value == name || !unknown && !written[place] && !isActive(sym) {
			continue
		}
		seen[place] = true
		code, err := transpileExpression(variable, ctx, "")
		if err != nil {
			return nil, err
		}
		captures = append(captures, memoCapture{code, ctx.mapSymbolToGoType(symbol.WithoutActive(sym))})
	}
	return captures, nil
}

// writtenVariables returns the variables that the function being transpiled
// writes to after declaring them.
func writtenVariables(ctx *transpileContext) map[definition]bool {
	written := map[definition]bool{}
	if ctx.currentFunctionBody == nil {
		return written
	}
	var visit func(node ast.Node)
	visit = func(node ast.Node) {
		var target ast.Expression
		switch n := node.(type) {
		case *ast.AssignStatement:
			target = n.Name
		case *ast.IndexAssignmentStatement:
			target = n.Left
		case *ast.PropertyAssignmentStatement:
			target = n.Object
		}
		if root := pathRoot(target); root != nil {
			if token, file, ok := ctx.analyzer.GetDefinition(root); ok {
				written[definition{token, file}] = true
			}
		}
		for _, child := range ast.Children(node) {
			visit(child)
		}
	}
	visit(ctx.currentFunctionBody)
	return written
}

// pathRoot returns the variable that a path like `a.b[0]` starts at, or nil.
func pathRoot(path ast.Expression) *ast.Identifier {
	switch e := path.(type) {
	case *ast.Identifier:
		return e
	case *ast.PropertyExpression:
		return pathRoot(e.Object)
	case *ast.IndexExpression:
		return pathRoot(e.Left)
	}
	return nil
}

const memoKeyRuntime = `
// cajaMemoEntry is a result kept by a memo function. A key has the addresses of
// functions in it, so the entry keeps those from being used for others.
type cajaMemoEntry struct {
	result any
	keep   []any
}

// caja_memo_key writes values in a way that is only the same for equal ones,
// where functions and tasks are equal if they are the same one.
func caja_memo_key(values ...any) (string, []any) {
	var key strings.Builder
	var keep []any
	for _, v := range values {
		caja_write_key(&key, reflect.ValueOf(v), &keep)
	}
	return key.String(), keep
}

func caja_write_key(key *strings.Builder, v reflect.Value, keep *[]any) {
	v = caja_plain(v)
	switch v.Kind() {
	case reflect.Invalid:
		key.WriteString("nil;")
	case reflect.Slice:
		fmt.Fprintf(key, "[%d:", v.Len())
		for i := 0; i < v.Len(); i++ {
			caja_write_key(key, v.Index(i), keep)
		}
	case reflect.Map:
		pairs := make([]string, 0, v.Len())
		for _, k := range v.MapKeys() {
			var pair strings.Builder
			caja_write_key(&pair, k, keep)
			caja_write_key(&pair, v.MapIndex(k), keep)
			pairs = append(pairs, pair.String())
		}
		sort.Strings(pairs)
		fmt.Fprintf(key, "{%d:%s", len(pairs), strings.Join(pairs, ""))
	case reflect.Struct:
		if t, ok := v.Interface().(time.Time); ok {
			fmt.Fprintf(key, "time %d %d;", t.Unix(), t.Nanosecond())
			return
		}
		fmt.Fprintf(key, "%s(", v.Type())
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				caja_write_key(key, v.Field(i), keep)
			}
		}
	case reflect.Func:
		*keep = append(*keep, v.Interface())
		fmt.Fprintf(key, "fn %p;", caja_function_id(v))
	case reflect.String:
		fmt.Fprintf(key, "%d\"%s", v.Len(), v.String())
	case reflect.Float64:
		n := v.Float() + 0 // -0 is equal to 0
		key.WriteByte('n')
		key.Write((*[8]byte)(unsafe.Pointer(&n))[:])
	case reflect.Pointer:
		*keep = append(*keep, v.Interface())
		fmt.Fprintf(key, "task %p;", v.Interface())
	default:
		fmt.Fprintf(key, "%s %v;", v.Type(), v.Interface())
	}
}
`
