package environment

import (
	"caja-cli/internal/pipeline/ast"
)

// EnvConfig holds the configuration for an environment,
// such as its base directory and whether it represents a module.
type EnvConfig struct {
	BaseDir  string
	FileName string
	IsModule bool
}

// EnvRegistry tracks module resolution state shared by the analyzer and
// the IL generator for a single top-level script and everything it imports.
type EnvRegistry struct {
	ModuleASTs      map[string]*ast.Program // ASTs parsed during semantic analysis
	ModuleAnalyzers map[string]interface{}
	ModuleFilePaths map[string]string // resolved on-disk path per module, for source-location reporting
	// ModuleIDs names each module file: it maps the file's real path to the
	// key the three maps above use for it. A key is an import specifier, but
	// specifiers don't identify files: "./helper" means a different file in
	// each folder.
	ModuleIDs map[string]string
}

// Environment carries a script or module's base directory, file identity,
// and the module-resolution registries the analyzer and IL generator
// populate and read as imports are processed.
type Environment struct {
	EnvConfig
	EnvRegistry
}

// NewEnvironment creates and returns a new top-level environment with
// no outer scope.
func NewEnvironment(baseDir string, fileName string, isModule bool) *Environment {
	return &Environment{
		EnvConfig: EnvConfig{
			BaseDir:  baseDir,
			FileName: fileName,
			IsModule: isModule,
		},
		EnvRegistry: EnvRegistry{
			ModuleASTs:      make(map[string]*ast.Program),
			ModuleAnalyzers: make(map[string]interface{}),
			ModuleFilePaths: make(map[string]string),
			ModuleIDs:       make(map[string]string),
		},
	}
}
