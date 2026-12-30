package conformance

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
	"caja-cli/internal/pipeline/il"
)

// TestWebAppTemplate builds the project that `caja init --type web-app` makes,
// which uses all the UI packages.
func TestWebAppTemplate(t *testing.T) {
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))

	project := t.TempDir()
	copyFolder(t, filepath.Join("..", "cmd", "cli", "templates", "web-app"), project)
	for _, name := range []string{"ui", "js", "siriguela"} {
		copyFolder(t, filepath.Join("..", name), filepath.Join(project, "node_modules", "@caja", name))
	}
	program, analyzed := parse(t, filepath.Join(project, file.MAIN_FILE))

	// The program writes to dist/ in the folder it starts in.
	output := t.TempDir()
	module, err := il.Generate(program, analyzed)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, "main"+file.IL_EXTENSION)
	if err := os.WriteFile(path, []byte(module.String()), 0644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if err := ilruntime.Run(path, ilruntime.Options{Dir: output, Stderr: &stderr}); err != nil {
		t.Fatalf("%v\n%s", err, &stderr)
	}

	files := readFolder(t, output)
	for name, texts := range map[string][]string{
		"dist/index.html":           {"<!doctype html>", "href='style.css'", "href='about.html'", "</html>"},
		"dist/about.html":           {"<!doctype html>", "</html>"},
		"dist/style.css":            {"{", "}"},
		"dist/sw.js":                {"index.html", "about.html", "style.css"},
		"dist/manifest.webmanifest": {`"name":`, "icon-192.png"},
	} {
		for _, text := range texts {
			if !strings.Contains(files[name], text) {
				t.Errorf("%s doesn't have %q:\n%s", name, text, files[name])
			}
		}
		delete(files, name)
	}
	for name := range files {
		t.Errorf("it also wrote %s", name)
	}
}

// TestJsLibraryRejectsUnsafeIdentifiers checks that @caja/js never writes a
// name that isn't a plain JavaScript identifier. One such as "semi;colon"
// would end the statement early, and put any code into a page.
func TestJsLibraryRejectsUnsafeIdentifiers(t *testing.T) {
	const placeholder = "__caja_invalid_identifier__"
	tests := []struct{ code, contains, notContains string }{
		{`renderExpr(jsIdent("bad name"))`, placeholder, "bad name"},
		{`renderExpr(jsIdent("2legit"))`, placeholder, "2legit"},
		{`renderExpr(jsIdent(""))`, placeholder, ""},
		{`renderExpr(jsIdent("semi;colon"))`, placeholder, "semi;colon"},
		{`renderExpr(jsIdent("ok_$1"))`, "ok_$1", placeholder},
		{`renderStmt(jsConst("semi;colon", jsNum(1)))`, "const " + placeholder, "semi;colon"},
		{`renderStmt(jsLet("bad name", jsNum(2)))`, "let " + placeholder, "bad name"},
		{`renderStmt(jsFunction("2legit", noNames, nothing))`, "function " + placeholder, "2legit"},
		{`renderStmt(jsForOf("semi;colon", jsIdent("xs"), nothing))`, "const " + placeholder, "semi;colon"},
	}
	source := "import \"log\"\nimport * from \"@caja/js\"\nlet nothing: [JsStmt] = []\nlet noNames: [String] = []\n"
	for _, tt := range tests {
		source += "log.info(\"code\", " + tt.code + ")\n"
	}

	project := t.TempDir()
	copyFolder(t, filepath.Join("..", "js"), filepath.Join(project, "node_modules", "@caja", "js"))
	stdout, stderr, err := runSource(t, project, source)
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(lines) != len(tests) {
		t.Fatalf("got %d lines, want %d:\n%s", len(lines), len(tests), stdout)
	}
	for i, tt := range tests {
		if !strings.Contains(lines[i], tt.contains) {
			t.Errorf("%s has no %q: %s", tt.code, tt.contains, lines[i])
		}
		if tt.notContains != "" && strings.Contains(lines[i], tt.notContains) {
			t.Errorf("%s has %q: %s", tt.code, tt.notContains, lines[i])
		}
	}
}

// copyFolder copies the files of a template or a package, without what npm
// installed there.
func copyFolder(t *testing.T, from, to string) {
	t.Helper()
	for name, text := range readFolder(t, from) {
		if slices.Contains(strings.Split(name, "/"), "node_modules") {
			continue
		}
		path := filepath.Join(to, strings.TrimSuffix(name, ".tmpl"))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		text = strings.ReplaceAll(text, "{{.Name}}", "demo")
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

// readFolder returns the text of every file by its path in the folder.
func readFolder(t *testing.T, folder string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(folder, path)
		files[filepath.ToSlash(name)] = string(text)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
