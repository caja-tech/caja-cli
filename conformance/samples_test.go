package conformance

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime/runtimetest"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/script"
)

// run runs a program in its folder. The error is about analyzing it, about
// generating IL, or the exit of the runtime.
func run(t *testing.T, path string) (stdout, stderr string, err error) {
	t.Helper()
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	folder, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	program, _, analyzed, err := script.ParseWithDir(string(source), folder, path)
	if err != nil {
		t.Fatalf("analysis failed: %v", err)
	}
	module, err := il.Generate(program, analyzed)
	if err != nil {
		return "", "", err
	}
	ilFile := filepath.Join(t.TempDir(), "main"+file.IL_EXTENSION)
	if err := os.WriteFile(ilFile, []byte(module.String()), 0644); err != nil {
		t.Fatal(err)
	}
	var out, failure strings.Builder
	command := exec.Command(runtimetest.Build(t), ilFile)
	command.Dir, command.Stdout, command.Stderr = folder, &out, &failure
	err = command.Run()
	return out.String(), failure.String(), err
}

// runSource runs a program that is in no file yet.
func runSource(t *testing.T, folder, source string) (stdout, stderr string, err error) {
	t.Helper()
	path := filepath.Join(folder, file.MAIN_FILE)
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	return run(t, path)
}

func samplePath(name string) string { return filepath.Join(samplesDir, name, name+file.EXTENSION) }

// TestSamplesCompile runs the samples that need no server, and only generates
// IL for the others. The small programs check results.
func TestSamplesCompile(t *testing.T) {
	folders, err := os.ReadDir(samplesDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range folders {
		t.Run(folder.Name(), func(t *testing.T) {
			t.Parallel()
			if strings.HasPrefix(folder.Name(), "http") {
				if _, err := il.Generate(parse(t, samplePath(folder.Name()))); err != nil {
					t.Error(err)
				}
				return
			}
			if _, stderr, err := run(t, samplePath(folder.Name())); err != nil {
				t.Errorf("%v\n%s", err, stderr)
			}
		})
	}
}
