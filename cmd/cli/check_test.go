package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCheck(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd, err := NewCheckCmd()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs(args)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err = cmd.Execute()
	return output.String(), err
}

func TestCheckCmd(t *testing.T) {
	folder := t.TempDir()
	write := func(name, source string) string {
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("prices.caja", "import \"math\"\nlet price = fn() -> Number { return math.rand() * 10 }\n")
	main := write("main.caja", "import \"log\"\nimport \"./prices\"\nif (true) {\n\tlog.info(\"<price>\", prices.price())\n}\n")
	quiet := write("quiet.caja", "let x = 1\n")
	pure := write("pure.caja", "import \"log\"\nimport \"doc\"\nlog.info(\"a\", 1)\ndoc.write(\"a\", \"b\")\n")
	broken := write("broken.caja", "let x = y\n")

	const same = "It learns nothing from outside, so its result is the same each time.\n"
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"-f", main}, "log   main.caja:4    log.info(\"<price>\", prices.price())\n" +
			"rand  prices.caja:2  let price = fn() -> Number { return math.rand() * 10 }\n\n" +
			"Its result can depend on what is outside: rand.\n"},
		{[]string{"-f", quiet}, same},
		{[]string{"-f", pure}, "fs.write  pure.caja:4  doc.write(\"a\", \"b\")\nlog       pure.caja:3  log.info(\"a\", 1)\n\n" + same},
		{[]string{"--json", "-f", quiet}, "{\n  \"repeatable\": true,\n  \"effects\": []\n}\n"},
		{[]string{"--json", "-f", main}, `{
  "repeatable": false,
  "effects": [
    {
      "effect": "log",
      "file": "main.caja",
      "line": 4,
      "source": "log.info(\"<price>\", prices.price())"
    },
    {
      "effect": "rand",
      "file": "prices.caja",
      "line": 2,
      "source": "let price = fn() -> Number { return math.rand() * 10 }"
    }
  ]
}
`},
	} {
		if got, err := runCheck(t, test.args...); err != nil || got != test.want {
			t.Errorf("%v: %v\n--- got\n%s--- want\n%s", test.args, err, got, test.want)
		}
	}
	if _, err := runCheck(t, "-f", broken); err == nil || !strings.Contains(err.Error(), "semantical") {
		t.Errorf("a broken program: got %v", err)
	}
	if entries, _ := os.ReadDir(folder); len(entries) != 5 {
		t.Errorf("it left files behind: %v", entries)
	}
}
