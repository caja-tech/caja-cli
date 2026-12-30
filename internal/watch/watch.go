// Package watch notices when the source of a program changes: its main file, or
// a module that it imports.
//
// It looks at the files several times a second. Notifications of the system
// would need code for each system, and they lose a file that an editor replaces.
package watch

import (
	"crypto/sha256"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"caja-cli/internal/file"
	"caja-cli/internal/pipeline/analyzer/symbol"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/lexer"
	"caja-cli/internal/pipeline/modules"
	"caja-cli/internal/pipeline/parser"
)

const (
	// quiet is how long the files must stay the same after a change, because
	// an editor may save several, or write one in parts.
	quiet = 100 * time.Millisecond
	// patience is how long a file may be missing, or files may keep changing,
	// before that counts as the new state.
	patience = time.Second
)

// Source is the source of a program, as it was when New or Changed last looked.
type Source struct {
	main  string
	known map[string]content
	// read has each file that was read, so that only changed ones are again.
	read map[string]readFile
}

// content identifies what a file contains. A missing file has the zero value.
type content [sha256.Size]byte

type readFile struct {
	info    os.FileInfo
	content content
	imports []string
}

// New looks at a program. Do that before compiling it, so that a change during
// that is noticed.
func New(main string) *Source {
	s := &Source{main: filepath.Clean(main), read: make(map[string]readFile)}
	s.known = s.look()
	return s
}

// Changed returns the files that are different since the last call, sorted, or
// none. If there are any, it first waits until they are complete.
func (s *Source) Changed() []string {
	now := s.look()
	if maps.Equal(now, s.known) {
		return nil
	}
	for deadline := time.Now().Add(patience); time.Now().Before(deadline); {
		time.Sleep(quiet)
		before := now
		now = s.look()
		if maps.Equal(now, before) && !s.hasLost(now) {
			break
		}
	}
	changed := s.difference(now)
	s.known = now
	return changed
}

// hasLost tells whether a file is missing that wasn't before.
func (s *Source) hasLost(now map[string]content) bool {
	for path, found := range now {
		if before, isKnown := s.known[path]; found == (content{}) && (!isKnown || before != found) {
			return true
		}
	}
	return false
}

func (s *Source) difference(now map[string]content) []string {
	var changed, added []string
	for path, found := range now {
		if before, isKnown := s.known[path]; !isKnown {
			added = append(added, path)
		} else if before != found {
			changed = append(changed, path)
		}
	}
	// A new import is the change of another file, except if a module is now
	// found in another place.
	if len(changed) == 0 {
		changed = added
	}
	slices.Sort(changed)
	return changed
}

// look finds all files of the program. An import that leads nowhere counts as a
// missing file, so that creating it is a change.
func (s *Source) look() map[string]content {
	found := make(map[string]content)
	pending := []string{s.main}
	for len(pending) > 0 {
		path := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if _, isDone := found[path]; isDone {
			continue
		}
		current := s.readFile(path)
		found[path] = current.content
		for _, name := range current.imports {
			folder := filepath.Dir(path)
			target, err := modules.Resolve(folder, name)
			if err != nil {
				target = filepath.Join(folder, filepath.FromSlash(name)+file.EXTENSION)
			}
			pending = append(pending, target)
		}
	}
	return found
}

func (s *Source) readFile(path string) readFile {
	info, err := os.Stat(path)
	if err != nil {
		return readFile{}
	}
	last, isKnown := s.read[path]
	if isKnown && os.SameFile(info, last.info) && info.Size() == last.info.Size() && info.ModTime().Equal(last.info.ModTime()) {
		return last
	}
	source, err := os.ReadFile(path)
	if err != nil {
		return readFile{}
	}
	current := readFile{info: info, content: sha256.Sum256(source), imports: imports(string(source))}
	s.read[path] = current
	return current
}

// imports returns what a file imports, without the built-in modules. If the
// file has a syntax error, it returns what can be read.
func imports(source string) []string {
	var names []string
	for _, statement := range parser.New(lexer.New(source)).Parse().Statements {
		statement, isImport := statement.(*ast.ImportStatement)
		if !isImport {
			continue
		}
		if _, _, isBuiltIn := symbol.GetStandardModule(statement.Path); !isBuiltIn {
			names = append(names, statement.Path)
		}
	}
	return names
}
