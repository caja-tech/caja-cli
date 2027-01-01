package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
)

func TestTestCmd(t *testing.T) {
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
	t.Chdir(t.TempDir())
	const good = "import \"log\"\nlog.info(\"ok\", 1)\n"
	for name, source := range map[string]string{
		"a.test.caja":                      good,
		"a.caja":                           "let x = y\n",
		"b/broken.test.caja":               "let x = y\n",
		"b/fails.test.caja":                "import \"log\"\nimport \"program\"\nlog.info(\"a\", 1)\nlog.error(\"b\", 2)\nprogram.fail(\"it is wrong\")\n",
		"b/stops.test.caja":                "let x = [1][5]\n",
		"c/d/good.test.caja":               good,
		"empty/other.caja":                 good,
		"c/node_modules/x/other.test.caja": "let x = y\n",
		"c/dist/other.test.caja":           "let x = y\n",
		".hidden/other.test.caja":          "let x = y\n",
	} {
		path := filepath.FromSlash(name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	const broken = "failed  b/broken.test.caja\n    Semantic errors found:\n    \t- [Line 1, Column 9] semantic error: undeclared variable 'y'. Use 'let' to declare it.\n" +
		"    errors found while performing semantical analysis on input\n"
	const fails = "failed  b/fails.test.caja\n    [INFO] a 1\n    [ERROR] b 2\n    error: it is wrong\n"
	const stops = "failed  b/stops.test.caja\n    error: index out of range: 5 of 1 item\n        at main (stops.test.caja:1)\n"
	for _, test := range []struct {
		args, want string
		code       int
	}{
		{"", "ok      a.test.caja\n" + broken + fails + stops + "ok      c/d/good.test.caja\n\n3 of 5 files failed\n", 1},
		{"c a.test.caja c/d/good.test.caja", "ok      a.test.caja\nok      c/d/good.test.caja\n\n2 files passed\n", 0},
		{"-v a.test.caja", "ok      a.test.caja\n    [INFO] ok 1\n\n1 file passed\n", 0},
		{"b/fails.test.caja", fails + "\n1 of 1 file failed\n", 1},
	} {
		got, err := runTestCmd(t, strings.Fields(test.args)...)
		var exit *ilruntime.ExitError
		if code := 0; errors.As(err, &exit) {
			code = exit.Code
			err = nil
			if code != test.code {
				t.Errorf("%q: code %d", test.args, code)
			}
		} else if test.code != 0 {
			t.Errorf("%q didn't fail", test.args)
		}
		if got = filepath.ToSlash(got); err != nil || got != test.want {
			t.Errorf("%q: %v\n--- got\n%s--- want\n%s", test.args, err, got, test.want)
		}
	}
	for args, want := range map[string]string{
		"empty":  "there are no tests here",
		"absent": "absent",
	} {
		if _, err := runTestCmd(t, args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", args, err)
		}
	}
}

func runTestCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd, err := NewTestCmd()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs(append([]string{}, args...))
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err = cmd.ExecuteContext(t.Context())
	return output.String(), err
}
