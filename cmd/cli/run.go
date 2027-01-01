package main

import (
	"caja-cli/internal/project"
	"fmt"

	"github.com/spf13/cobra"
)

// NewRunCmd creates and returns the 'run' command, which compiles a script to
// IL and runs that on the Caja runtime. It leaves no file behind.
func NewRunCmd() (*cobra.Command, error) {
	cmd := &cobra.Command{
		Use:   "run",
		Short: "run a caja language script file.",
		Long:  "parse and evaluate a caja script file in order to run it.",
		Example: `  caja run -f shop.caja
  caja run -f shop.caja -- --universe data.json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			filePath, err := cmd.Flags().GetString("file")
			if err != nil {
				_ = cmd.Help()
				return fmt.Errorf("failed to retrieve 'file' flag: %w", err)
			}

			filePath, _, err = resolveProjectContext(filePath)
			if err != nil {
				return err
			}
			if filePath == "" {
				_ = cmd.Help()
				return fmt.Errorf("the --file flag is required to run a script (or run this from a directory containing %s)", project.ManifestFile)
			}

			exportPath, err := cmd.Flags().GetString("export")
			if err != nil {
				return fmt.Errorf("failed to retrieve 'export' flag: %w", err)
			}
			options := debugOptions(cmd)
			options.ExportPath = exportPath
			return runScript(cmd, filePath, options)
		},
	}

	cmd.Flags().StringP("file", "f", "", "File path of the script to run")
	cmd.Flags().StringP("export", "e", "", "File name to export log values to (e.g. data.csv)")
	addTraceFlags(cmd)
	addRecordFlags(cmd)
	addWatchFlag(cmd)
	// A replay writes no files.
	cmd.MarkFlagsMutuallyExclusive("replay", "export")

	return cmd, nil
}
