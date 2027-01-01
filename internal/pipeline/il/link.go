package il

import (
	"path/filepath"
	"strings"

	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/environment"
)

// unit is one source file of the program.
type unit struct {
	variables
	program  *ast.Program
	analyzer *analyzer.Analyzer
	// index is the file's position in the module's list, and file its name
	// there.
	index int
	file  string
	// moduleName starts the name of everything the file declares.
	moduleName string
	// scope holds the file's top-level names.
	scope map[string]binding
	// compiled is set once the entry function runs its statements.
	compiled bool
}

// load collects the files of a program. Each comes after those it imports, so
// the entry file is the last.
func (g *generator) load(program *ast.Program, a *analyzer.Analyzer) []*unit {
	env := a.GlobalEnv()
	if env == nil {
		env = &environment.Environment{}
	}
	entryFile := "main.caja"
	if env.FileName != "" {
		entryFile = filepath.Base(env.FileName)
	}
	var files []*unit

	var add func(program *ast.Program, a *analyzer.Analyzer, file string) *unit
	add = func(program *ast.Program, a *analyzer.Analyzer, file string) *unit {
		u := &unit{
			variables:  findVariables(program, a),
			program:    program,
			analyzer:   a,
			index:      len(g.module.Files),
			file:       file,
			moduleName: unique(g.moduleNames, moduleName(filepath.Base(file))),
			scope:      map[string]binding{},
		}
		g.module.Files = append(g.module.Files, file)
		for _, statement := range program.Statements {
			s, ok := statement.(*ast.ImportStatement)
			if !ok {
				continue
			}
			if _, _, builtin := symbol.GetStandardModule(s.Path); builtin {
				continue
			}
			id := a.ImportedModuleID(s)
			if _, ok := g.units[id]; !ok {
				moduleAnalyzer := env.ModuleAnalyzers[id].(*analyzer.Analyzer)
				g.units[id] = add(env.ModuleASTs[id], moduleAnalyzer, relative(env.BaseDir, env.ModuleFilePaths[id]))
			}
		}
		files = append(files, u)
		return u
	}
	g.units[env.FileName] = add(program, a, entryFile)
	return files
}

func absolute(path string) string {
	if full, err := filepath.Abs(path); err == nil {
		return full
	}
	return path
}

// relative names a file as seen from a folder.
func relative(folder, path string) string {
	name, err := filepath.Rel(absolute(folder), absolute(path))
	if err != nil {
		return filepath.Base(path)
	}
	return filepath.ToSlash(name)
}

// importAll compiles the files that a file imports, unless that is already
// done, and binds the imported names. Like everything at the top level of the
// program, their statements become a part of the entry function.
func (g *generator) importAll(program *ast.Program) {
	for _, statement := range program.Statements {
		s, ok := statement.(*ast.ImportStatement)
		if !ok {
			continue
		}
		id := g.analyzer.ImportedModuleID(s)
		imported, ok := g.units[id]
		if !ok {
			continue
		}
		g.compile(imported)
		g.at(s.Token.Line)
		for _, name := range s.NamedImports {
			// Types have no binding.
			if found, ok := imported.scope[name.Value]; ok {
				g.bindImported(imported, name.Value, found)
			}
		}
		if s.IsWildcard {
			for name, entry := range g.analyzer.GlobalScope() {
				found, ok := imported.scope[name]
				if ok && len(entry.WildcardModules) > 0 && entry.FilePath == id {
					g.bindImported(imported, name, found)
				}
			}
		}
	}
}

// bindImported binds a name of another file, and the functions that compute
// the default values for it.
func (g *generator) bindImported(file *unit, name string, value binding) {
	g.bind(name, value)
	for other, found := range file.scope {
		if strings.HasPrefix(other, ast.DefaultName(name, "")) {
			g.bind(other, found)
		}
	}
}

func (g *generator) compile(file *unit) {
	if file.compiled {
		return
	}
	file.compiled = true
	importing, scope, line := g.unit, g.current.scopes[0], g.current.line
	g.unit, g.current.scopes[0] = file, file.scope
	g.importAll(file.program)
	g.statements(file.program.Statements)
	g.unit, g.current.scopes[0], g.current.line = importing, scope, line
}

// exported returns what a name of another file stands for.
func (g *generator) exported(path, name string) binding {
	if file, ok := g.units[path]; ok {
		return file.scope[name]
	}
	return binding{}
}

// member reads a variable or a function of another file.
func (g *generator) member(path, name string, target func(Type) string) string {
	found := g.exported(path, name)
	if found == (binding{}) {
		g.unsupported(path + "." + name + " as a value")
	}
	if g.current.outer != nil && found.function == nil {
		found.global = g.globals[found.register]
	}
	return g.contents(g.local(found), target)
}
