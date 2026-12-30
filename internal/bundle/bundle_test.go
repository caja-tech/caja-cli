package bundle_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"caja-cli/internal/bundle"
	"caja-cli/internal/ilruntime/runtimetest"
)

const program = `.il 1
.needs log
.entry @main

.func @main() -> Nothing
  .reg %name: String
  .reg %value: String
  const %name, "hello"
  const %value, "é"
  sys _, log.info(%name, %value)
  ret
.end
`

func TestWriteMakesAProgram(t *testing.T) {
	caja, err := os.ReadFile(runtimetest.Build(t))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "a program.exe")
	// The second one is written over a program that ran, which macOS minds.
	for _, comment := range []string{"", strings.Repeat("; a longer program\n", 10_000)} {
		if err := bundle.Write(path, caja, []byte(comment+program)); err != nil {
			t.Fatal(err)
		}
		// It isn't an option of the runtime any more.
		output, err := exec.Command(path, "--version").CombinedOutput()
		if err != nil || string(output) != "[INFO] hello é\n" {
			t.Errorf("got %q, %v", output, err)
		}
		made, _ := os.ReadFile(path)
		if got, err := bundle.Read(made); err != nil || string(got) != comment+program {
			t.Errorf("got %d bytes back, %v", len(got), err)
		}
		if err := bundle.Write(path+"2", made, []byte(program)); err == nil {
			t.Error("a program was put into a program")
		}
	}
	if runtime.GOOS != "darwin" {
		return
	}
	sign := func(arguments ...string) {
		t.Helper()
		if output, err := exec.Command("codesign", append(arguments, path)...).CombinedOutput(); err != nil {
			t.Errorf("codesign %v: %v\n%s", arguments, err, output)
		}
	}
	sign("--verify", "--strict")
	// Whoever publishes a program can put a signature of their own.
	sign("--force", "--options", "runtime", "--sign", "-")
	sign("--verify", "--strict")
	if output, err := exec.Command(path).CombinedOutput(); err != nil || string(output) != "[INFO] hello é\n" {
		t.Errorf("after signing again, got %q, %v", output, err)
	}
}

func TestReadRejectsOtherFiles(t *testing.T) {
	caja, err := os.ReadFile(runtimetest.Build(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bundle.Read(caja); err == nil {
		t.Error("the runtime itself counts as a program")
	}
	if err := bundle.Write(filepath.Join(t.TempDir(), "a"), []byte("#!/bin/sh"), nil); err == nil {
		t.Error("a script was accepted as the runtime")
	}
	if target, err := bundle.TargetOf(caja); err != nil || target.OS != runtime.GOOS || target.Arch != runtime.GOARCH {
		t.Errorf("got %v, %v", target, err)
	}
	if bytes.Count(caja, []byte("caja program at\x00")) != 1 {
		t.Error("the runtime needs exactly one slot")
	}
}

// TestOtherSystems uses a program in Go in place of the runtime, since Go can
// compile it for every system. It checks that the result is still an
// executable for that system.
func TestOtherSystems(t *testing.T) {
	const source = `package main

import ("bytes"; "encoding/binary"; "os")

var slot = []byte("caja program at\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00")

func main() {
	path, _ := os.Executable()
	file, _ := os.ReadFile(path)
	start := binary.LittleEndian.Uint64(slot[16:])
	os.Stdout.Write(bytes.ToUpper(file[start:start+binary.LittleEndian.Uint64(slot[24:])]))
}
`
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "main.go"), []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	for _, target := range []bundle.Target{{"linux", "amd64"}, {"linux", "arm64"}, {"windows", "amd64"}, {"windows", "arm64"}, {"darwin", "amd64"}, {"darwin", "arm64"}} {
		t.Run(target.String(), func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(folder, target.OS+"-"+target.Arch)
			command := exec.Command("go", "build", "-o", path, filepath.Join(folder, "main.go"))
			command.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+target.OS, "GOARCH="+target.Arch)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
			built, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := bundle.TargetOf(built); err != nil || got != target {
				t.Errorf("got %v, %v", got, err)
			}
			if err := bundle.Write(path, built, []byte("it works")); err != nil {
				t.Fatal(err)
			}
			made, _ := os.ReadFile(path)
			if got, err := bundle.Read(made); err != nil || string(got) != "it works" {
				t.Errorf("got %q, %v", got, err)
			}
			if target.OS != runtime.GOOS || target.Arch != runtime.GOARCH {
				return
			}
			if output, err := exec.Command(path).CombinedOutput(); err != nil || string(output) != "IT WORKS" {
				t.Errorf("got %q, %v", output, err)
			}
		})
	}
}
