package conformance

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

const optionsProgram = `import "options"
import "log"
const unused = fn() -> String? { return options.file("never") }
const read = fn(text: String?) -> String {
	if (text == nil) { return "nothing" }
	if (text == "bad") { options.refuse("data", "it is bad") }
	return text
}
log.info("data", read(options.file("data")))
log.info("start with", read(options.file("start-with")))
`

// TestOptions starts a program with files.
func TestOptions(t *testing.T) {
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
	folder := t.TempDir()
	path := compile(t, folder, optionsProgram)
	for name, text := range map[string]string{"good": "good", "bad": "bad"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(options ilruntime.Options) (string, int) {
		var output bytes.Buffer
		options.Dir, options.Stdout, options.Stderr = folder, &output, &output
		err := ilruntime.Run(t.Context(), path, options)
		var exit *ilruntime.ExitError
		if errors.As(err, &exit) {
			return output.String(), exit.Code
		}
		if err != nil {
			t.Fatal(err)
		}
		return output.String(), 0
	}
	const has = "There is: --data, --start-with\n"
	for _, test := range []struct {
		options string
		code    int
		want    string
	}{
		{"", 0, "[INFO] data nothing\n[INFO] start with nothing\n"},
		{"--data good", 0, "[INFO] data good\n[INFO] start with nothing\n"},
		{"--start-with=good --data good", 0, "[INFO] data good\n[INFO] start with good\n"},
		{"--data bad", 1, "error: --data bad: it is bad\n"},
		{"--data", 2, "error: --data needs a file\n"},
		{"--data good --data good", 2, "error: give --data only once\n"},
		{"--data none", 2, "error: cannot read 'none': No such file or directory (os error 2)\n"},
		{"good", 2, "error: unknown argument 'good'\n"},
		// Nothing calls the function with this one.
		{"--never good", 2, "error: this program has no option '--never'. " + has},
	} {
		if got, code := run(ilruntime.Options{ProgramOptions: strings.Fields(test.options)}); got != test.want || code != test.code {
			t.Errorf("%q gives code %d and\n%s\nnot %d and\n%s", test.options, code, got, test.code, test.want)
		}
	}
	// A replay needs no file.
	want, _ := run(ilruntime.Options{ProgramOptions: []string{"--data", "good"}, Record: "recording"})
	if got, code := run(ilruntime.Options{Replay: "recording"}); got != want || code != 0 {
		t.Errorf("a replay gives code %d and\n%s\nnot\n%s", code, got, want)
	}
}

func TestRefusedOptions(t *testing.T) {
	const fixed = "the name of an option has to be a text without variables, as in options.file(\"data\")"
	for source, want := range map[string]string{
		"const name = \"a\"\noptions.file(name)":     fixed,
		"options.file(\"${1}\")":                     fixed,
		"options.file(\"Data\")":                     "invalid name of an option 'Data'",
		"options.file(\"--data\")":                   "invalid name of an option '--data'",
		"options.file(\"\")":                         "invalid name of an option ''",
		"options.refuse(\"a b\", \"it is wrong\")\n": "invalid name of an option 'a b'",
	} {
		_, err := compileWithDomains(t, t.TempDir(), map[string]string{"main.caja": "import \"options\"\n" + source})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %s", source, err, want)
		}
	}
}
