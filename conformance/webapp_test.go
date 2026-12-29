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
