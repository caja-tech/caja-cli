package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
)

const (
	releasedProgram = `import "log"
import "program"
import "./price"
log.info("total", price.total(2, 3))
log.info("test files", program.testFiles())
`
	goodTest = `import "program"
import "./price"
if (price.total(2, 3) != 6) { program.fail("wrong total") }
`
)

func TestReleaseCmd(t *testing.T) {
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
	const broken = "failed  b.test.caja\n    Semantic errors found:\n    \t- [Line 1, Column 9] semantic error: undeclared variable 'y'. Use 'let' to declare it.\n" +
		"    errors found while performing semantical analysis on input\n"
	const notAll = "nothing was built, because not all tests pass"
	for name, test := range map[string]struct {
		// files are the tests, besides the program and its module.
		files map[string]string
		args  string
		// printed is all of it if problem is empty, but for where the result is.
		printed, problem string
		testFiles        string
	}{
		"no tests": {nil, "", "", "nothing was built, because this program has no tests", ""},
		"only tests of others": {map[string]string{
			"a.test.caja":              "import \"program\"\nprogram.fail(\"no\")\n",
			"node_modules/b.test.caja": strings.Replace(goodTest, "./", "../", 1),
		}, "", "", "nothing was built, because this program has no tests", ""},
		"one": {map[string]string{"a.test.caja": goodTest}, "", "ok      a.test.caja\n\n1 file passed\n", "", "1"},
		"two, one through another module": {map[string]string{
			"a.test.caja":      goodTest,
			"more/twice.caja":  "import \"../price\"\nlet twice = fn(n: Number) -> Number { return price.total(n, 2) }\n",
			"more/b.test.caja": "import \"program\"\nimport \"./twice\"\nif (twice.twice(2) != 4) { program.fail(\"no\") }\n",
			"c.test.caja":      "import \"program\"\nprogram.fail(\"not about this program\")\n",
		}, "", "ok      a.test.caja\nok      more/b.test.caja\n\n2 files passed\n", "", "2"},
		"one fails": {map[string]string{"a.test.caja": goodTest, "b.test.caja": strings.Replace(goodTest, "!=", "==", 1)}, "",
			"ok      a.test.caja\nfailed  b.test.caja\n    error: wrong total\n\n1 of 2 files failed\n", notAll, ""},
		"one doesn't compile": {map[string]string{"b.test.caja": "let x = y\n"}, "", broken + "\n1 of 1 file failed\n", notAll, ""},
		"one can't fail": {map[string]string{"a.test.caja": "import \"./price\"\nlet x = price.total(1, 2)\n"}, "",
			"failed  a.test.caja\n    error: this test can't fail, because it never gets to program.fail. Suggestion: end it with report([...]) of @caja/test\n\n1 of 1 file failed\n", notAll, ""},
		"one depends on the time": {map[string]string{"a.test.caja": "import \"time\"\n" + goodTest + "let now = time.now()\n"}, "",
			"failed  a.test.caja\n    error: a release can't rely on this test, because it can depend on what is outside:\n      time  a.test.caja:5\n" +
				"    Suggestion: keep what it tests in a module that doesn't need this\n\n1 of 1 file failed\n", notAll, ""},
		"one doesn't end": {map[string]string{
			"a.test.caja": goodTest + "let spin = fn(n: Number) -> Number {\n\tif (n < 0) { return 0 }\n\treturn spin(n + 1)\n}\nspin(0)\n",
		}, "--timeout 300ms", "stopped a.test.caja\n", "nothing was built, because the tests took longer than 300ms. --timeout gives them more", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			files := map[string]string{"shop.caja": releasedProgram, "price.caja": "let total = fn(price: Number, count: Number) -> Number { return price * count }\n"}
			for name, source := range test.files {
				files[name] = source
			}
			for name, source := range files {
				path := filepath.FromSlash(name)
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(source), 0644); err != nil {
					t.Fatal(err)
				}
			}
			cmd, err := NewReleaseCmd()
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			cmd.SetOut(&output)
			cmd.SetErr(&output)
			cmd.SetArgs(append([]string{"-f", "shop.caja"}, strings.Fields(test.args)...))
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			err = cmd.ExecuteContext(t.Context())
			if got := filepath.ToSlash(output.String()); got != test.printed {
				t.Errorf("--- got\n%s--- want\n%s", got, test.printed)
			}
			executable := "./shop"
			if runtime.GOOS == "windows" {
				executable += ".exe"
			}
			if test.problem != "" {
				if err == nil || !strings.HasPrefix(err.Error(), test.problem) {
					t.Errorf("got %v", err)
				}
				if _, err := os.Stat(executable); err == nil {
					t.Error("there is an executable")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := exec.Command(executable).CombinedOutput()
			if want := "[INFO] total 6\n[INFO] test files " + test.testFiles + "\n"; err != nil || string(got) != want {
				t.Errorf("%v\n--- got\n%s--- want\n%s", err, got, want)
			}
		})
	}
}

// TestProjectRoot finds the tests of a program in a folder of its own.
func TestProjectRoot(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "src")
	if err := os.Mkdir(source, 0755); err != nil {
		t.Fatal(err)
	}
	expect := func(want string) {
		t.Helper()
		if got, err := projectRoot(filepath.Join(source, "main.caja")); err != nil || got != want {
			t.Errorf("got %s, %v, want %s", got, err, want)
		}
	}
	expect(source)
	if err := os.WriteFile(filepath.Join(root, "cajaproj.yml"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	expect(root)
}
