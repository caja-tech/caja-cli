package symbol

import "caja-cli/internal/pipeline/environment"

// RestartModule lets a program leave texts for the one that takes over when its
// source changes, with caja run --watch. Without that, nothing is kept.
const RestartModule = "restart"

func restartModule() (map[string]Symbol, map[string]Symbol, bool) {
	texts := NewArraySymbol(textSymbol)
	nothing := NewBasicSymbol(environment.NULL_OBJ)
	return map[string]Symbol{
		"kept":    NewFunctionSymbol(RestartModule, "kept", []string{"name"}, nil, 1, []Symbol{textSymbol}, texts),
		"keep":    NewFunctionSymbol(RestartModule, "keep", []string{"name", "text"}, nil, 2, []Symbol{textSymbol, textSymbol}, nothing),
		"replace": NewFunctionSymbol(RestartModule, "replace", []string{"name", "texts"}, nil, 2, []Symbol{textSymbol, texts}, nothing),
		"tell":    NewFunctionSymbol(RestartModule, "tell", []string{"message"}, nil, 1, []Symbol{textSymbol}, nothing),
	}, nil, true
}
