package main

import "testing"

// Nobody runs the benchmarks often, so this notices when a change of the
// language breaks one.
func TestBenchmarksCompile(t *testing.T) {
	t.Chdir("..") // It expects the root of the repository.
	if _, err := prepare(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
