package symbol

import "caja-cli/internal/pipeline/environment"

// OptionsModule reads files that whoever starts a program names, as in
// ./shop --universe data.json.
const OptionsModule = "options"

func optionsModule() (map[string]Symbol, map[string]Symbol, bool) {
	return map[string]Symbol{
		"file":   NewFunctionSymbol(OptionsModule, "file", []string{"name"}, nil, 1, []Symbol{textSymbol}, &NullableSymbol{Underlying: textSymbol}),
		"refuse": NewFunctionSymbol(OptionsModule, "refuse", []string{"name", "reason"}, nil, 2, []Symbol{textSymbol, textSymbol}, NewBasicSymbol(environment.NULL_OBJ)),
	}, nil, true
}
