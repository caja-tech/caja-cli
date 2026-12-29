package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
)

func TestBuildCmd_MakesAProgram(t *testing.T) {
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
	source := filepath.Join(t.TempDir(), "sum.caja")
	if err := os.WriteFile(source, []byte("import \"log\"\nlog.info(\"sum\", 0.1 + 0.2)\n"), 0644); err != nil {
		t.Fatal(err)
	}
	build := func(args ...string) error {
		cmd, err := NewBuildCmd()
		if err != nil {
			t.Fatal(err)
		}
		cmd.SetArgs(append([]string{"-f", source}, args...))
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		return cmd.Execute()
	}
	name := strings.TrimSuffix(source, ".caja")
	if err := build(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(name + ".cajail"); err == nil {
		t.Error("it wrote the IL although nobody asked for that")
	}
	program := name
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	command := exec.Command(program)
	// It needs nothing but itself.
	command.Env = []string{}
	command.Dir = t.TempDir()
	if output, err := command.CombinedOutput(); err != nil || string(output) != "[INFO] sum 0.3\n" {
		t.Errorf("got %q, %v", output, err)
	}

	if err := build("--emit-il"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(name + ".cajail"); err != nil || !strings.HasPrefix(string(got), ".il 1\n") {
		t.Errorf("got %q, %v", got, err)
	}
	for want, args := range map[string][]string{
		"is a runtime for": {"--os", "windows", "--arch", "arm64"},
	} {
		if err := build(args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: got %v", args, err)
		}
	}
}

func TestStartCmd_RejectsOtherFiles(t *testing.T) {
	cmd, err := NewStartCmd()
	if err != nil {
		t.Fatal(err)
	}
	cmd.SetArgs([]string{"main.caja"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "expected a .cajail file") {
		t.Errorf("got %v", err)
	}
}
