package main

import (
	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/script"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

func addBackendFlag(cmd *cobra.Command) {
	cmd.Flags().String("backend", "go", "How to compile the script: go, or il (experimental)")
}

func usesILBackend(cmd *cobra.Command) (bool, error) {
	backend, err := cmd.Flags().GetString("backend")
	if err != nil {
		return false, fmt.Errorf("failed to retrieve 'backend' flag: %w", err)
	}
	switch backend {
	case "go":
		return false, nil
	case "il":
		return true, nil
	}
	return false, fmt.Errorf("unknown backend '%s': expected go or il", backend)
}

// writeIL compiles a .caja script and writes its IL to output.
func writeIL(filePath, output string) error {
	if ext := filepath.Ext(filePath); ext != file.EXTENSION {
		return fmt.Errorf("invalid file type: expected a %s file, but got '%s'", file.EXTENSION, ext)
	}
	source, err := os.ReadFile(filePath)
	if err != nil {
		return fmt.Errorf("failed to read file '%s': %w", filePath, err)
	}
	program, _, analyzed, err := script.ParseWithDir(string(source), filepath.Dir(filePath), filePath)
	if err != nil {
		return err
	}
	module, err := il.Generate(program, analyzed)
	if err != nil {
		return err
	}
	return os.WriteFile(output, []byte(module.String()), 0644)
}

// runIL compiles a .caja script and runs it on the Caja runtime. exportPath is
// where the values of log.export go, if anywhere.
func runIL(filePath, exportPath string) error {
	dir, err := os.MkdirTemp("", "caja-run-*")
	if err != nil {
		return fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer os.RemoveAll(dir)
	name := strings.TrimSuffix(filepath.Base(filePath), file.EXTENSION) + file.IL_EXTENSION
	output := filepath.Join(dir, name)
	if err := writeIL(filePath, output); err != nil {
		return err
	}
	return ilruntime.Run(output, ilruntime.Options{
		ExportPath: exportPath, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
	})
}

// NewStartCmd creates the 'start' command, which runs a compiled program on
// the Caja runtime.
func NewStartCmd() (*cobra.Command, error) {
	cmd := &cobra.Command{
		Use:   "start <file" + file.IL_EXTENSION + "> [arguments]",
		Short: "run a compiled caja program",
		Long:  "run a program compiled with 'caja build --backend il'. Arguments after the file are passed to the program.",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if ext := filepath.Ext(args[0]); ext != file.IL_EXTENSION {
				return fmt.Errorf("invalid file type: expected a %s file, but got '%s'", file.IL_EXTENSION, ext)
			}
			return ilruntime.Run(args[0], ilruntime.Options{
				Args: args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
			})
		},
	}
	// Everything after the file is the program's, even if it looks like a flag.
	cmd.Flags().SetInterspersed(false)
	return cmd, nil
}
