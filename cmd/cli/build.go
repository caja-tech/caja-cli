package main

import (
	"caja-cli/internal/project"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// resolveOutputBin returns the absolute path of the executable for a source
// file, and what it is built for: the host, unless targetOS or targetArch say
// otherwise. Only then, the name ends in "-{os}-{arch}". The host is an
// argument so that tests give the same result everywhere.
func resolveOutputBin(filePath, targetOS, targetArch, hostOS, hostArch string) (outBin, resolvedOS, resolvedArch string, err error) {
	crossCompiling := targetOS != "" || targetArch != ""
	resolvedOS, resolvedArch = targetOS, targetArch
	if resolvedOS == "" {
		resolvedOS = hostOS
	}
	if resolvedArch == "" {
		resolvedArch = hostArch
	}

	base := filepath.Base(filePath)
	outName := strings.TrimSuffix(base, filepath.Ext(base))
	if crossCompiling {
		outName = fmt.Sprintf("%s-%s-%s", outName, resolvedOS, resolvedArch)
	}
	outBin, err = filepath.Abs(filepath.Join(filepath.Dir(filePath), outName))
	if err != nil {
		return "", "", "", err
	}
	if resolvedOS == "windows" && !strings.HasSuffix(outBin, ".exe") {
		outBin += ".exe"
	}
	return outBin, resolvedOS, resolvedArch, nil
}

// NewBuildCmd creates and returns the 'build' command, responsible for compiling a .caja script.
func NewBuildCmd() (*cobra.Command, error) {
	cmd := &cobra.Command{
		Use:   "build",
		Short: "Compile a caja script to a native executable binary",
		RunE: func(cmd *cobra.Command, args []string) error {
			filePath, err := cmd.Flags().GetString("file")
			if err != nil {
				return fmt.Errorf("failed to retrieve 'file' flag: %w", err)
			}

			filePath, manifest, err := resolveProjectContext(filePath)
			if err != nil {
				return err
			}
			if filePath == "" {
				_ = cmd.Help()
				return fmt.Errorf("the --file flag is required to compile a script (or run this from a directory containing %s)", project.ManifestFile)
			}

			return build(cmd, filePath, manifest, compile)
		},
	}

	addBuildFlags(cmd)

	return cmd, nil
}

func addBuildFlags(cmd *cobra.Command) {
	cmd.Flags().StringP("file", "f", "", "File path of the script to compile")
	cmd.Flags().Bool("emit-il", false, "Also write the program's IL, a .cajail file that 'caja start' runs")
	cmd.Flags().String("os", "", "Target OS for cross-compilation (linux, darwin or windows); defaults to the host OS when omitted")
	cmd.Flags().String("arch", "", "Target architecture for cross-compilation (amd64 or arm64); defaults to the host architecture when omitted")
}
