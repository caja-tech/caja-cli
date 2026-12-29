package main

import (
	"caja-cli/internal/bundle"
	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/project"
	"caja-cli/internal/script"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
)

func addBackendFlag(cmd *cobra.Command) {
	cmd.Flags().String("backend", "il", "How to compile the script: il, or go for the old backend, which the next release removes")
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
	return false, fmt.Errorf("unknown backend '%s': expected il or go", backend)
}

// generateIL compiles a .caja script to IL.
func generateIL(filePath string) ([]byte, error) {
	if ext := filepath.Ext(filePath); ext != file.EXTENSION {
		return nil, fmt.Errorf("invalid file type: expected a %s file, but got '%s'", file.EXTENSION, ext)
	}
	source, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read file '%s': %w", filePath, err)
	}
	program, _, analyzed, err := script.ParseWithDir(string(source), filepath.Dir(filePath), filePath)
	if err != nil {
		return nil, err
	}
	module, err := il.Generate(program, analyzed)
	if err != nil {
		return nil, err
	}
	return []byte(module.String()), nil
}

// runProgram runs a program in IL on the Caja runtime, connected to this
// terminal. The name is for the errors of the runtime.
func runProgram(name string, program []byte, options ilruntime.Options) error {
	dir, err := os.MkdirTemp("", "caja-run-*")
	if err != nil {
		return fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, strings.TrimSuffix(filepath.Base(name), file.EXTENSION)+file.IL_EXTENSION)
	if err := os.WriteFile(path, program, 0644); err != nil {
		return err
	}
	options.Stdin, options.Stdout, options.Stderr = os.Stdin, os.Stdout, os.Stderr
	return ilruntime.Run(path, options)
}

// runIL compiles a .caja script and runs it.
func runIL(filePath string, options ilruntime.Options) error {
	program, err := generateIL(filePath)
	if err != nil {
		return err
	}
	return runProgram(filePath, program, options)
}

// buildWebAppOnIL generates a web app's files with the Caja runtime.
func buildWebAppOnIL(filePath, projectDir string) error {
	if err := runIL(filePath, ilruntime.Options{Dir: projectDir}); err != nil {
		return err
	}
	return copyWebAppAssets(projectDir)
}

// buildOnIL makes an executable for a script, out of the Caja runtime and the
// script's IL. A web app has none: its files are the result.
func buildOnIL(cmd *cobra.Command, filePath string, manifest *project.Manifest) error {
	targetOS, _ := cmd.Flags().GetString("os")
	targetArch, _ := cmd.Flags().GetString("arch")
	emitIL, _ := cmd.Flags().GetBool("emit-il")
	if cmd.Flags().Changed("emit-go") {
		return fmt.Errorf("--emit-go needs --backend go; --emit-il writes the IL")
	}
	isWebApp := manifest != nil && manifest.Type == project.TypeWebApp
	if isWebApp && (targetOS != "" || targetArch != "") {
		return fmt.Errorf("--os and --arch don't apply to a web app: its files are the same for every system")
	}
	program, err := generateIL(filePath)
	if err != nil {
		return err
	}
	if emitIL {
		output := strings.TrimSuffix(filePath, filepath.Ext(filePath)) + file.IL_EXTENSION
		if err := os.WriteFile(output, program, 0644); err != nil {
			return err
		}
		fmt.Printf("Wrote the IL to %s\n", output)
	}
	if isWebApp {
		projectDir := filepath.Dir(filePath)
		if err := runProgram(filePath, program, ilruntime.Options{Dir: projectDir}); err != nil {
			return err
		}
		if err := copyWebAppAssets(projectDir); err != nil {
			return err
		}
		fmt.Printf("Successfully built %s\n", filepath.Join(projectDir, project.OutputDir))
		return nil
	}

	output, targetOS, targetArch, _, err := resolveOutputBin(filePath, targetOS, targetArch, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	content, err := ilruntime.ForTarget(bundle.Target{OS: targetOS, Arch: targetArch}, Version)
	if err != nil {
		return err
	}
	if err := bundle.Write(output, content, program); err != nil {
		return fmt.Errorf("failed to write %s: %w", output, err)
	}
	fmt.Printf("Successfully built %s\n", output)
	return nil
}

// NewStartCmd creates the 'start' command, which runs a compiled program on
// the Caja runtime.
func NewStartCmd() (*cobra.Command, error) {
	cmd := &cobra.Command{
		Use:   "start <file" + file.IL_EXTENSION + "> [arguments]",
		Short: "run a compiled caja program",
		Long:  "run a program compiled with 'caja build --emit-il'. Arguments after the file are passed to the program.",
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
