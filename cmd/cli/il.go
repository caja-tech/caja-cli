package main

import (
	"caja-cli/internal/bundle"
	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime"
	"caja-cli/internal/pipeline/analyzer"
	"caja-cli/internal/pipeline/ast"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/project"
	"caja-cli/internal/script"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
)

// generateIL compiles a .caja script to the text of its IL.
func generateIL(filePath string) ([]byte, error) {
	module, err := compile(filePath)
	if err != nil {
		return nil, err
	}
	return []byte(module.String()), nil
}

// compile compiles a .caja script to IL.
func compile(filePath string) (*il.Module, error) {
	return compileWith(filePath, os.Stdout)
}

// compileWith is compile for a caller that wants the errors in the source
// somewhere else than on standard output.
func compileWith(filePath string, report io.Writer) (*il.Module, error) {
	return compileBy(filePath, report, il.Generate)
}

func compileBy(filePath string, report io.Writer, generate func(*ast.Program, *analyzer.Analyzer) (*il.Module, error)) (*il.Module, error) {
	if ext := filepath.Ext(filePath); ext != file.EXTENSION {
		return nil, fmt.Errorf("invalid file type: expected a %s file, but got '%s'", file.EXTENSION, ext)
	}
	source, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read file '%s': %w", filePath, err)
	}
	program, _, analyzed, err := script.Parse(string(source), filepath.Dir(filePath), filePath, report)
	if err != nil {
		return nil, err
	}
	return generate(program, analyzed)
}

// runProgram runs a program in IL on the Caja runtime, connected to this
// terminal, until it ends or the context is canceled. The name is for the errors
// of the runtime.
func runProgram(ctx context.Context, name string, program []byte, options ilruntime.Options) error {
	options.Stdin, options.Stdout, options.Stderr = os.Stdin, os.Stdout, os.Stderr
	return runProgramWith(ctx, name, program, options)
}

// runProgramWith is runProgram for one that isn't connected to this terminal.
func runProgramWith(ctx context.Context, name string, program []byte, options ilruntime.Options) error {
	dir, err := os.MkdirTemp("", "caja-run-*")
	if err != nil {
		return fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, strings.TrimSuffix(filepath.Base(name), file.EXTENSION)+file.IL_EXTENSION)
	if err := os.WriteFile(path, program, 0644); err != nil {
		return err
	}
	return ilruntime.Run(ctx, path, options)
}

// runIL compiles a .caja script and runs it.
func runIL(filePath string, options ilruntime.Options) error {
	program, err := generateIL(filePath)
	if err != nil {
		return err
	}
	return runProgram(context.Background(), filePath, program, options)
}

// buildWebApp generates a web app's files with the Caja runtime.
func buildWebApp(filePath, projectDir string) error {
	if err := runIL(filePath, ilruntime.Options{Dir: projectDir}); err != nil {
		return err
	}
	return copyWebAppAssets(projectDir)
}

// build makes an executable for a script, out of the Caja runtime and the
// script's IL. A web app has none: its files are the result.
func build(cmd *cobra.Command, filePath string, manifest *project.Manifest, compile func(filePath string) (*il.Module, error)) error {
	targetOS, _ := cmd.Flags().GetString("os")
	targetArch, _ := cmd.Flags().GetString("arch")
	emitIL, _ := cmd.Flags().GetBool("emit-il")
	isWebApp := manifest != nil && manifest.Type == project.TypeWebApp
	if isWebApp && (targetOS != "" || targetArch != "") {
		return fmt.Errorf("--os and --arch don't apply to a web app: its files are the same for every system")
	}
	module, err := compile(filePath)
	if err != nil {
		return err
	}
	program := []byte(module.String())
	if emitIL {
		output := strings.TrimSuffix(filePath, filepath.Ext(filePath)) + file.IL_EXTENSION
		if err := os.WriteFile(output, program, 0644); err != nil {
			return err
		}
		fmt.Printf("Wrote the IL to %s\n", output)
	}
	if isWebApp {
		projectDir := filepath.Dir(filePath)
		if err := runProgram(cmd.Context(), filePath, program, ilruntime.Options{Dir: projectDir}); err != nil {
			return err
		}
		if err := copyWebAppAssets(projectDir); err != nil {
			return err
		}
		fmt.Printf("Successfully built %s\n", filepath.Join(projectDir, project.OutputDir))
		return nil
	}

	output, targetOS, targetArch, err := resolveOutputBin(filePath, targetOS, targetArch, runtime.GOOS, runtime.GOARCH)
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
			options := debugOptions(cmd)
			options.Args = args[1:]
			options.Stdin, options.Stdout, options.Stderr = os.Stdin, os.Stdout, os.Stderr
			return ilruntime.Run(cmd.Context(), args[0], options)
		},
	}
	addTraceFlags(cmd)
	addRecordFlags(cmd)
	// Everything after the file is the program's, even if it looks like a flag.
	cmd.Flags().SetInterspersed(false)
	return cmd, nil
}
