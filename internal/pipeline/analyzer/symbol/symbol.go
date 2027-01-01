package symbol

import (
	"caja-cli/internal/pipeline/environment"
)

// Symbol is the interface representing a type or object in semantic analysis.
// All specific symbol types must implement this interface.
type Symbol interface {
	Equals(Symbol) bool
	Type() environment.ObjectType
	String() string
}

var anySymbol = &BasicSymbol{symbolType: environment.ANY_OBJ}

// AnySymbol returns a generic symbol representing ANY_OBJ.
// It is used as a fallback for dynamic types or when a semantic error prevents type determination.
func AnySymbol() *BasicSymbol {
	return anySymbol
}

// GetStandardModule retrieves the symbols exported by a standard builtin module by its name.
func GetStandardModule(moduleName string) (map[string]Symbol, map[string]Symbol, bool) {
	switch moduleName {
	case "array":
		tSym := NewGenericSymbol("T")
		arrTSym := NewArraySymbol(tSym)
		numSym := NewBasicSymbol(environment.NUMBER_OBJ)

		return map[string]Symbol{
			"len":   NewFunctionSymbol(moduleName, "len", []string{"arr"}, []string{"T"}, 1, []Symbol{arrTSym}, numSym),
			"push":  NewFunctionSymbol(moduleName, "push", []string{"arr", "item"}, []string{"T"}, 2, []Symbol{arrTSym, tSym}, arrTSym),
			"pop":   NewFunctionSymbol(moduleName, "pop", []string{"arr"}, []string{"T"}, 1, []Symbol{arrTSym}, arrTSym),
			"head":  NewFunctionSymbol(moduleName, "head", []string{"arr"}, []string{"T"}, 1, []Symbol{arrTSym}, tSym),
			"tail":  NewFunctionSymbol(moduleName, "tail", []string{"arr"}, []string{"T"}, 1, []Symbol{arrTSym}, arrTSym),
			"last":  NewFunctionSymbol(moduleName, "last", []string{"arr"}, []string{"T"}, 1, []Symbol{arrTSym}, tSym),
			"copy":  NewFunctionSymbol(moduleName, "copy", []string{"arr"}, []string{"T"}, 1, []Symbol{arrTSym}, arrTSym),
			"slice": NewFunctionSymbol(moduleName, "slice", []string{"arr", "start", "end"}, []string{"T"}, 3, []Symbol{arrTSym, numSym, numSym}, arrTSym),
			"join":  NewFunctionSymbol(moduleName, "join", []string{"arr", "other"}, []string{"T"}, 2, []Symbol{arrTSym, arrTSym}, arrTSym),
		}, nil, true

	case "date":
		return map[string]Symbol{
			"year":     NewBuiltinSymbol(moduleName, 1, "year(d: Date) -> Number", "d: Date"),
			"month":    NewBuiltinSymbol(moduleName, 1, "month(d: Date) -> Number", "d: Date"),
			"day":      NewBuiltinSymbol(moduleName, 1, "day(d: Date) -> Number", "d: Date"),
			"weekday":  NewBuiltinSymbol(moduleName, 1, "weekday(d: Date) -> Number", "d: Date"),
			"today":    NewBuiltinSymbol(moduleName, 0, "today() -> Date"),
			"parse":    NewBuiltinSymbol(moduleName, 1, "parse(dateStr: String) -> Date", "dateStr: String"),
			"addDays":  NewBuiltinSymbol(moduleName, 2, "addDays(d: Date, days: Number) -> Date", "d: Date", "days: Number"),
			"diffDays": NewBuiltinSymbol(moduleName, 2, "diffDays(start: Date, end: Date) -> Number", "start: Date", "end: Date"),
			"new":      NewBuiltinSymbol(moduleName, 3, "new(year: Number, month: Number, day: Number) -> Date", "year: Number", "month: Number", "day: Number"),
		}, nil, true

	case "string":
		strSym := NewBasicSymbol(environment.STRING_OBJ)
		numSym := NewBasicSymbol(environment.NUMBER_OBJ)
		boolSym := NewBasicSymbol(environment.BOOLEAN_OBJ)
		strArrSym := NewArraySymbol(strSym)

		return map[string]Symbol{
			"join":       NewFunctionSymbol(moduleName, "join", []string{"elements", "separator"}, nil, 2, []Symbol{strArrSym, strSym}, strSym),
			"charAt":     NewFunctionSymbol(moduleName, "charAt", []string{"str", "index"}, nil, 2, []Symbol{strSym, numSym}, strSym),
			"substring":  NewFunctionSymbol(moduleName, "substring", []string{"str", "start", "end"}, nil, 3, []Symbol{strSym, numSym, numSym}, strSym),
			"concat":     NewFunctionSymbol(moduleName, "concat", []string{"str1", "str2"}, nil, 2, []Symbol{strSym, strSym}, strSym),
			"split":      NewFunctionSymbol(moduleName, "split", []string{"str", "separator"}, nil, 2, []Symbol{strSym, strSym}, strArrSym),
			"contains":   NewFunctionSymbol(moduleName, "contains", []string{"str", "search"}, nil, 2, []Symbol{strSym, strSym}, boolSym),
			"startsWith": NewFunctionSymbol(moduleName, "startsWith", []string{"str", "prefix"}, nil, 2, []Symbol{strSym, strSym}, boolSym),
			"endsWith":   NewFunctionSymbol(moduleName, "endsWith", []string{"str", "suffix"}, nil, 2, []Symbol{strSym, strSym}, boolSym),
			"replace":    NewFunctionSymbol(moduleName, "replace", []string{"str", "search", "replace"}, nil, 3, []Symbol{strSym, strSym, strSym}, strSym),
			"toUpper":    NewFunctionSymbol(moduleName, "toUpper", []string{"str"}, nil, 1, []Symbol{strSym}, strSym),
			"toLower":    NewFunctionSymbol(moduleName, "toLower", []string{"str"}, nil, 1, []Symbol{strSym}, strSym),
			"trim":       NewFunctionSymbol(moduleName, "trim", []string{"str"}, nil, 1, []Symbol{strSym}, strSym),
			"len":        NewFunctionSymbol(moduleName, "len", []string{"str"}, nil, 1, []Symbol{strSym}, numSym),
			"format":     NewFunctionSymbol(moduleName, "format", []string{"fmt", "value"}, nil, 2, []Symbol{strSym, AnySymbol()}, strSym),
		}, nil, true

	case "math":
		numSym := NewBasicSymbol(environment.NUMBER_OBJ)
		return map[string]Symbol{
			"abs":    NewFunctionSymbol(moduleName, "abs", []string{"num"}, nil, 1, []Symbol{numSym}, numSym),
			"sqrt":   NewFunctionSymbol(moduleName, "sqrt", []string{"num"}, nil, 1, []Symbol{numSym}, numSym),
			"pow":    NewFunctionSymbol(moduleName, "pow", []string{"base", "exp"}, nil, 2, []Symbol{numSym, numSym}, numSym),
			"floor":  NewFunctionSymbol(moduleName, "floor", []string{"num"}, nil, 1, []Symbol{numSym}, numSym),
			"ceil":   NewFunctionSymbol(moduleName, "ceil", []string{"num"}, nil, 1, []Symbol{numSym}, numSym),
			"round":  NewFunctionSymbol(moduleName, "round", []string{"num"}, nil, 1, []Symbol{numSym}, numSym),
			"min":    NewFunctionSymbol(moduleName, "min", []string{"a", "b"}, nil, 2, []Symbol{numSym, numSym}, numSym),
			"max":    NewFunctionSymbol(moduleName, "max", []string{"a", "b"}, nil, 2, []Symbol{numSym, numSym}, numSym),
			"log":    NewFunctionSymbol(moduleName, "log", []string{"num", "base"}, nil, 2, []Symbol{numSym, numSym}, numSym),
			"rand":   NewFunctionSymbol(moduleName, "rand", nil, nil, 0, nil, numSym),
			"PI":     &BasicSymbol{symbolType: environment.NUMBER_OBJ},
			"E":      &BasicSymbol{symbolType: environment.NUMBER_OBJ},
			"SQRT2":  &BasicSymbol{symbolType: environment.NUMBER_OBJ},
			"LN2":    &BasicSymbol{symbolType: environment.NUMBER_OBJ},
			"LN10":   &BasicSymbol{symbolType: environment.NUMBER_OBJ},
			"LOG2E":  &BasicSymbol{symbolType: environment.NUMBER_OBJ},
			"LOG10E": &BasicSymbol{symbolType: environment.NUMBER_OBJ},
		}, nil, true

	case "log":
		return map[string]Symbol{
			"info":   NewBuiltinSymbol(moduleName, 2, "info(message: String, args: Any) -> Nil", "message: String", "args: Any"),
			"warn":   NewBuiltinSymbol(moduleName, 2, "warn(message: String, args: Any) -> Nil", "message: String", "args: Any"),
			"error":  NewBuiltinSymbol(moduleName, 2, "error(message: String, args: Any) -> Nil", "message: String", "args: Any"),
			"export": NewBuiltinSymbol(moduleName, 1, "export(data: Any) -> Nil", "data: Any"),
		}, nil, true

	case "map":
		kSym := NewGenericSymbol("K")
		vSym := NewGenericSymbol("V")
		mapKV := NewMapSymbol(kSym, vSym)
		boolSym := NewBasicSymbol(environment.BOOLEAN_OBJ)

		return map[string]Symbol{
				"containsKey": NewFunctionSymbol(moduleName, "containsKey", []string{"map", "key"}, []string{"K", "V"}, 2, []Symbol{mapKV, kSym}, boolSym),
				"delete":      NewFunctionSymbol(moduleName, "delete", []string{"map", "key"}, []string{"K", "V"}, 2, []Symbol{mapKV, kSym}, mapKV),
				"keys":        NewFunctionSymbol(moduleName, "keys", []string{"map"}, []string{"K", "V"}, 1, []Symbol{mapKV}, NewArraySymbol(kSym)),
				"values":      NewFunctionSymbol(moduleName, "values", []string{"map"}, []string{"K", "V"}, 1, []Symbol{mapKV}, NewArraySymbol(vSym)),
			}, map[string]Symbol{
				"KeyFunc": NewFunctionSymbol(moduleName, "KeyFunc", nil, nil, 0, nil, NewBasicSymbol(environment.STRING_OBJ)),
			}, true
	case "cast":
		return map[string]Symbol{
			"to": NewFunctionSymbol(moduleName, "to", []string{"value", "fallback"}, []string{"T", "R"}, 2, []Symbol{NewGenericSymbol("T"), NewGenericSymbol("R")}, NewGenericSymbol("R")),
		}, nil, true

	case "time":
		return map[string]Symbol{
				"now":            NewBuiltinSymbol(moduleName, 0, "now() -> Instant"),
				"sleep":          NewBuiltinSymbol(moduleName, 1, "sleep(d: Duration) -> Nothing", "d: Duration"),
				"since":          NewBuiltinSymbol(moduleName, 1, "since(t: Instant) -> Duration", "t: Instant"),
				"format":         NewBuiltinSymbol(moduleName, 2, "format(t: Instant, layout: String) -> String", "t: Instant", "layout: String"),
				"add":            NewBuiltinSymbol(moduleName, 2, "add(t: Instant, d: Duration) -> Instant", "t: Instant", "d: Duration"),
				"sub":            NewBuiltinSymbol(moduleName, 2, "sub(a: Instant, b: Instant) -> Duration", "a: Instant", "b: Instant"),
				"milliseconds":   NewBuiltinSymbol(moduleName, 1, "milliseconds(n: Number) -> Duration", "n: Number"),
				"seconds":        NewBuiltinSymbol(moduleName, 1, "seconds(n: Number) -> Duration", "n: Number"),
				"parse":          NewBuiltinSymbol(moduleName, 2, "parse(layout: String, value: String) -> Instant?", "layout: String", "value: String"),
				"parseDuration":  NewBuiltinSymbol(moduleName, 1, "parseDuration(s: String) -> Duration?", "s: String"),
				"unix":           NewBuiltinSymbol(moduleName, 2, "unix(sec: Number, nsec: Number) -> Instant", "sec: Number", "nsec: Number"),
				"unixSeconds":    NewBuiltinSymbol(moduleName, 1, "unixSeconds(t: Instant) -> Number", "t: Instant"),
				"unixMilli":      NewBuiltinSymbol(moduleName, 1, "unixMilli(t: Instant) -> Number", "t: Instant"),
				"before":         NewBuiltinSymbol(moduleName, 2, "before(a: Instant, b: Instant) -> Boolean", "a: Instant", "b: Instant"),
				"after":          NewBuiltinSymbol(moduleName, 2, "after(a: Instant, b: Instant) -> Boolean", "a: Instant", "b: Instant"),
				"equal":          NewBuiltinSymbol(moduleName, 2, "equal(a: Instant, b: Instant) -> Boolean", "a: Instant", "b: Instant"),
				"hour":           NewBuiltinSymbol(moduleName, 1, "hour(t: Instant) -> Number", "t: Instant"),
				"minute":         NewBuiltinSymbol(moduleName, 1, "minute(t: Instant) -> Number", "t: Instant"),
				"second":         NewBuiltinSymbol(moduleName, 1, "second(t: Instant) -> Number", "t: Instant"),
				"nanosecond":     NewBuiltinSymbol(moduleName, 1, "nanosecond(t: Instant) -> Number", "t: Instant"),
				"minutes":        NewBuiltinSymbol(moduleName, 1, "minutes(n: Number) -> Duration", "n: Number"),
				"hours":          NewBuiltinSymbol(moduleName, 1, "hours(n: Number) -> Duration", "n: Number"),
				"toMilliseconds": NewBuiltinSymbol(moduleName, 1, "toMilliseconds(d: Duration) -> Number", "d: Duration"),
				"toSeconds":      NewBuiltinSymbol(moduleName, 1, "toSeconds(d: Duration) -> Number", "d: Duration"),
				"toMinutes":      NewBuiltinSymbol(moduleName, 1, "toMinutes(d: Duration) -> Number", "d: Duration"),
				"toHours":        NewBuiltinSymbol(moduleName, 1, "toHours(d: Duration) -> Number", "d: Duration"),
			}, map[string]Symbol{
				"Instant":  NewBasicSymbol(environment.INSTANT_OBJ),
				"Duration": NewBasicSymbol(environment.DURATION_OBJ),
			}, true

	case "http":
		return getHTTPStandardModule(moduleName)
	case MCPModule:
		return mcpModule()
	case OptionsModule:
		return optionsModule()
	case ProgramModule:
		return programModule()
	case RestartModule:
		return restartModule()
	case SharedModule:
		return sharedModule()
	case ReflectionModule:
		return map[string]Symbol{
				"annotation": NewBuiltinSymbol(moduleName, 1, "annotation::<T>(of: Shape | FunctionShape | Field | Constant) -> T?", "of: Shape | FunctionShape | Field | Constant"),
				"constants":  NewBuiltinSymbol(moduleName, 0, "constants::<T>() -> [Constant<T>]"),
			}, map[string]Symbol{
				"Shape":         shapeSymbol,
				"FunctionShape": functionShapeSymbol,
				"Field":         fieldSymbol,
				"Reading":       readingSymbol,
				"Part":          partSymbol,
				"Constant":      constantSymbol,
				"Value":         valueSymbol,
				"JSON":          jsonSymbol,
			}, true
	case "doc":
		return map[string]Symbol{
			// write is the whole of the doc module for now: writes content
			// (a document — HTML, CSS, anything textual) to path, creating
			// parent directories as needed. Used by static-page projects to
			// produce their dist/ output when the program runs once
			// at `caja build` time. The module was renamed from `page` so the
			// name says what the call does (write a document) and leaves
			// "page" free to mean an actual page of a site.
			"write": NewBuiltinSymbol(moduleName, 2, "write(path: String, content: String) -> Nothing", "path: String", "content: String"),
		}, nil, true

	case "js":
		return map[string]Symbol{
				// raw is the only way to get a Script, and a Script is the only
				// thing @caja/ui will emit as JavaScript — so every script in a
				// page is forced through the validation below.
				//
				// Two things make this a builtin rather than an ordinary library
				// function. First, the argument must be a string LITERAL: the
				// analyzer reads it straight off the AST (see
				// analyzeJsRawFunction) and hands it to a real JavaScript parser,
				// which is only possible for source that exists at compile time.
				// Second, the validator has to run inside the caja binary, since
				// the runtime has no JavaScript parser.
				//
				// The consequence worth stating plainly: a script assembled at
				// runtime by interpolation cannot be validated, and so cannot be
				// expressed here at all. That is the deliberate trade — an
				// unchecked script string is exactly the failure this module
				// exists to prevent.
				"raw": NewBuiltinSymbol(moduleName, 1, "raw(code: String) -> Script", "code: String"),
			}, map[string]Symbol{
				// Script is opaque and distinct from String on purpose: if it
				// were an alias, any String would satisfy a Script parameter and
				// the validation would be advisory rather than enforced. It
				// erases to a String when the program runs.
				"Script": NewBasicSymbol(environment.SCRIPT_OBJ),
			}, true

	}

	return nil, nil, false
}

// getHTTPStandardModule builds the "http" builtin module's exported symbols.
// Router is modeled as an opaque struct whose only Caja-visible members are
// function-typed fields (get/post/put/delete/patch/use) rather than
// "http.get(router, path, handler)" module-level calls: a call on a
// struct-field-of-function-type needs no rules of its own in the analyzer. The
// IL generator turns these fields into calls of built-ins (see il/http.go).
func getHTTPStandardModule(moduleName string) (map[string]Symbol, map[string]Symbol, bool) {
	numSym := NewBasicSymbol(environment.NUMBER_OBJ)
	strSym := NewBasicSymbol(environment.STRING_OBJ)
	boolSym := NewBasicSymbol(environment.BOOLEAN_OBJ)
	strMapSym := NewMapSymbol(strSym, strSym)
	strArrMapSym := NewMapSymbol(strSym, NewArraySymbol(strSym))
	// A function returning nothing must resolve here as NULL_OBJ specifically
	// (not a nil ReturnType, and not the surface "Nothing" struct type Caja
	// uses for user-declared `-> Nothing` functions, which has a distinct
	// Type() of "Nothing" rather than "NULL") — matching log.info/map.delete's
	// convention. analyzeCallExpression's generic FunctionSymbol path falls
	// back to AnySymbol() when ReturnType() is nil, which would let a program
	// use the result.
	nothingSym := NewBasicSymbol(environment.NULL_OBJ)

	requestSym := NewStructDefSymbol("Request", nil, map[string]StructFieldSymbol{
		"method":     {Type: strSym},
		"path":       {Type: strSym},
		"pathParams": {Type: strMapSym},
		"query":      {Type: strMapSym},
		"headers":    {Type: strMapSym},
		"body":       {Type: strSym},
		"ip":         {Type: strSym},
		"queryAll":   {Type: strArrMapSym},
		"headersAll": {Type: strArrMapSym},
	}, "")

	responseSym := NewStructDefSymbol("Response", nil, map[string]StructFieldSymbol{
		"status":  {Type: numSym},
		"headers": {Type: strMapSym},
		"body":    {Type: strSym},
	}, "")

	handlerSym := NewFunctionSymbol(moduleName, "Handler", []string{"req"}, nil, 1, []Symbol{requestSym}, responseSym)
	middlewareSym := NewFunctionSymbol(moduleName, "Middleware", []string{"next"}, nil, 1, []Symbol{handlerSym}, handlerSym)
	keyFuncSym := NewFunctionSymbol(moduleName, "keyFunc", []string{"req"}, nil, 1, []Symbol{requestSym}, strSym)

	routeRegister := func(name string) *FunctionSymbol {
		return NewFunctionSymbol(moduleName, name, []string{"path", "handler"}, nil, 2, []Symbol{strSym, handlerSym}, nothingSym)
	}

	routerSym := NewStructDefSymbol("Router", nil, map[string]StructFieldSymbol{
		"get":    {Type: routeRegister("get")},
		"post":   {Type: routeRegister("post")},
		"put":    {Type: routeRegister("put")},
		"delete": {Type: routeRegister("delete")},
		"patch":  {Type: routeRegister("patch")},
		"static": {Type: NewFunctionSymbol(moduleName, "static", []string{"prefix", "dir"}, nil, 2, []Symbol{strSym, strSym}, nothingSym)},
		"use":    {Type: NewFunctionSymbol(moduleName, "use", []string{"middleware"}, nil, 1, []Symbol{middlewareSym}, nothingSym)},
	}, "")

	// Client mirrors Router's own opaque-struct-with-function-fields design
	// (see the doc comment above this function) — get/post/put/delete/patch
	// are plain function-typed fields, so client.get(...) works
	// like router.get(...).
	nullableResponseSym := &NullableSymbol{Underlying: responseSym}
	clientVerb := func(name string, hasBody bool) *FunctionSymbol {
		if hasBody {
			return NewFunctionSymbol(moduleName, name, []string{"endpoint", "body"}, nil, 2, []Symbol{strSym, strSym}, nullableResponseSym)
		}
		return NewFunctionSymbol(moduleName, name, []string{"endpoint"}, nil, 1, []Symbol{strSym}, nullableResponseSym)
	}

	clientSym := NewStructDefSymbol("Client", nil, map[string]StructFieldSymbol{
		"get":    {Type: clientVerb("get", false)},
		"post":   {Type: clientVerb("post", true)},
		"put":    {Type: clientVerb("put", true)},
		"delete": {Type: clientVerb("delete", false)},
		"patch":  {Type: clientVerb("patch", true)},
	}, "")

	return map[string]Symbol{
			"newRouter":              NewFunctionSymbol(moduleName, "newRouter", nil, nil, 0, nil, routerSym),
			"listen":                 NewFunctionSymbol(moduleName, "listen", []string{"router", "port", "host", "tokenVariable", "isPublic", "onlyOwnSite"}, nil, 6, []Symbol{routerSym, numSym, strSym, strSym, boolSym, boolSym}, nothingSym),
			"reportErrors":           NewFunctionSymbol(moduleName, "reportErrors", []string{"timeoutSeconds"}, nil, 1, []Symbol{numSym}, middlewareSym),
			"ok":                     NewFunctionSymbol(moduleName, "ok", []string{"body"}, nil, 1, []Symbol{strSym}, responseSym),
			"text":                   NewFunctionSymbol(moduleName, "text", []string{"status", "body"}, nil, 2, []Symbol{numSym, strSym}, responseSym),
			"json":                   NewFunctionSymbol(moduleName, "json", []string{"status", "value"}, []string{"T"}, 2, []Symbol{numSym, NewGenericSymbol("T")}, responseSym),
			"parseJSON":              NewFunctionSymbol(moduleName, "parseJSON", []string{"body"}, nil, 1, []Symbol{strSym}, NewMapSymbol(strSym, AnySymbol())),
			"tryParseJSON":           NewFunctionSymbol(moduleName, "tryParseJSON", []string{"body"}, nil, 1, []Symbol{strSym}, &NullableSymbol{Underlying: NewMapSymbol(strSym, AnySymbol())}),
			"toJSON":                 NewFunctionSymbol(moduleName, "toJSON", []string{"value"}, []string{"T"}, 1, []Symbol{NewGenericSymbol("T")}, strSym),
			"notFound":               NewFunctionSymbol(moduleName, "notFound", []string{"body"}, nil, 1, []Symbol{strSym}, responseSym),
			"badRequest":             NewFunctionSymbol(moduleName, "badRequest", []string{"body"}, nil, 1, []Symbol{strSym}, responseSym),
			"serverError":            NewFunctionSymbol(moduleName, "serverError", []string{"body"}, nil, 1, []Symbol{strSym}, responseSym),
			"rateLimiter":            NewFunctionSymbol(moduleName, "rateLimiter", []string{"requestsPerSecond", "burst", "keyFunc"}, nil, 3, []Symbol{numSym, numSym, keyFuncSym}, middlewareSym),
			"concurrencyLimiter":     NewFunctionSymbol(moduleName, "concurrencyLimiter", []string{"maxConcurrent", "keyFunc"}, nil, 2, []Symbol{numSym, keyFuncSym}, middlewareSym),
			"distributedRateLimiter": NewFunctionSymbol(moduleName, "distributedRateLimiter", []string{"maxRequests", "windowSeconds", "keyFunc"}, nil, 3, []Symbol{numSym, numSym, keyFuncSym}, middlewareSym),
			"newClient":              NewFunctionSymbol(moduleName, "newClient", []string{"baseUrl", "defaultHeaders"}, nil, 2, []Symbol{strSym, strMapSym}, clientSym),
		}, map[string]Symbol{
			"Request":    requestSym,
			"Response":   responseSym,
			"Router":     routerSym,
			"Handler":    handlerSym,
			"Middleware": middlewareSym,
			"Client":     clientSym,
		}, true
}
