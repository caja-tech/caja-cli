package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildCmd_ILBackendWritesIL(t *testing.T) {
	source := filepath.Join(t.TempDir(), "sum.caja")
	if err := os.WriteFile(source, []byte("return 1 + 2\n"), 0644); err != nil {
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
	if err := build("--backend", "il"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(strings.TrimSuffix(source, ".caja") + ".cajail")
	if err != nil || !strings.HasPrefix(string(got), ".il 1\n") {
		t.Errorf("got %q, %v", got, err)
	}
	if err := build("--backend", "il", "--os", "linux"); err == nil {
		t.Error("--os was accepted, but it has no effect on IL")
	}
	if err := build("--backend", "jvm"); err == nil || !strings.Contains(err.Error(), "unknown backend 'jvm'") {
		t.Errorf("got %v", err)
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
