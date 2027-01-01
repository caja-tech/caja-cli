package symbol

import "caja-cli/internal/pipeline/environment"

// ProgramModule is about the program itself.
const ProgramModule = "program"

func programModule() (map[string]Symbol, map[string]Symbol, bool) {
	return map[string]Symbol{
		"fail": NewFunctionSymbol(ProgramModule, "fail", []string{"reason"}, nil, 1, []Symbol{textSymbol}, NewBasicSymbol(environment.NULL_OBJ)),
		"testFiles": NewFunctionSymbol(ProgramModule, "testFiles", nil, nil, 0, nil, &NullableSymbol{Underlying: NewBasicSymbol(environment.NUMBER_OBJ)}),
	}, nil, true
}
