package watch

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func write(t *testing.T, folder, name, source string) {
	t.Helper()
	path := filepath.Join(folder, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, folder, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(folder, name)); err != nil {
		t.Fatal(err)
	}
}

func TestChanged(t *testing.T) {
	folder := t.TempDir()
	write(t, folder, "main.caja", "import \"log\"\nimport \"./lib/a\"\nimport \"@x/pack\"\n")
	write(t, folder, "lib/a.caja", "import \"./b\"\n")
	write(t, folder, "lib/b.caja", "import \"./a\"\nconst b = 1\n")
	write(t, folder, "other.caja", "const c = 1\n")
	write(t, folder, "node_modules/@x/pack/index.caja", "const p = 1\n")
	source := New(filepath.Join(folder, "main.caja"))

	for _, step := range []struct {
		name string
		do   func()
		want []string
	}{
		{"nothing", func() {}, nil},
		{"a file that isn't imported", func() { write(t, folder, "other.caja", "const c = 2\n") }, nil},
		{"the same text again", func() { write(t, folder, "lib/b.caja", "import \"./a\"\nconst b = 1\n") }, nil},
		{"a module of a module", func() { write(t, folder, "lib/b.caja", "import \"./a\"\nconst b = 2\n") }, []string{"lib/b.caja"}},
		{"a package", func() { write(t, folder, "node_modules/@x/pack/index.caja", "const p = 2\n") }, []string{"node_modules/@x/pack/index.caja"}},
		{"another main file in a package", func() {
			write(t, folder, "node_modules/@x/pack/new.caja", "const p = 3\n")
			write(t, folder, "node_modules/@x/pack/package.json", `{"main": "new.caja"}`)
		}, []string{"node_modules/@x/pack/new.caja"}},
		{"a new import", func() { write(t, folder, "main.caja", "import \"./lib/a\"\nimport \"./other\"\n") }, []string{"main.caja"}},
		{"what is imported now", func() { write(t, folder, "other.caja", "const c = 3\n") }, []string{"other.caja"}},
		{"what isn't anymore", func() { write(t, folder, "node_modules/@x/pack/new.caja", "const p = 4\n") }, nil},
		{"two files", func() {
			write(t, folder, "other.caja", "const c = 4\n")
			write(t, folder, "lib/a.caja", "const a = 4\n")
		}, []string{"lib/a.caja", "other.caja"}},
		{"broken code", func() { write(t, folder, "main.caja", "import \"./other\"\nconst = = {\n") }, []string{"main.caja"}},
		{"an import of broken code", func() { write(t, folder, "other.caja", "const c = 5\n") }, []string{"other.caja"}},
		{"a deleted module", func() { remove(t, folder, "other.caja") }, []string{"other.caja"}},
		{"a deleted main file", func() { remove(t, folder, "main.caja") }, []string{"main.caja"}},
		{"it is back", func() { write(t, folder, "main.caja", "import \"./other\"\n") }, []string{"main.caja"}},
		{"the module is back", func() { write(t, folder, "other.caja", "const c = 5\n") }, []string{"other.caja"}},
	} {
		step.do()
		var got []string
		for _, path := range source.Changed() {
			name, err := filepath.Rel(folder, path)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, filepath.ToSlash(name))
		}
		if !slices.Equal(got, step.want) {
			t.Errorf("%s: got %v, want %v", step.name, got, step.want)
		}
		if again := source.Changed(); again != nil {
			t.Errorf("%s: it is reported twice: %v", step.name, again)
		}
	}
}

// TestChangedWaits checks that a file which is missing or empty for a moment
// only counts once it is complete.
func TestChangedWaits(t *testing.T) {
	folder := t.TempDir()
	write(t, folder, "main.caja", "const a = 1\n")
	source := New(filepath.Join(folder, "main.caja"))
	for i, test := range []struct {
		text  string
		count int
	}{{"const a = 1\n", 0}, {"const a = 2\n", 1}} {
		remove(t, folder, "main.caja")
		wrote := make(chan struct{})
		go func() {
			defer close(wrote)
			time.Sleep(3 * quiet)
			write(t, folder, "main.caja", test.text)
		}()
		got := source.Changed()
		<-wrote
		if len(got) != test.count {
			t.Errorf("%d: got %v", i, got)
		}
		if again := source.Changed(); again != nil {
			t.Errorf("%d: it isn't complete: %v", i, again)
		}
	}
}
