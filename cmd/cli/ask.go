package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/project"

	"github.com/spf13/cobra"
)

// NewAskCmd creates the 'ask' command. It asks a script what an executable of
// it could be asked too, without building one.
func NewAskCmd() (*cobra.Command, error) {
	cmd := &cobra.Command{
		Use:   "ask [flags] <question>",
		Short: "ask a script about its domains",
		Long: `Ask a script about the domains that it makes with @caja/domain:

  caja ask -f shop.caja describe
  caja ask -f shop.caja verify Order '{"total": 5}'
  caja ask -f shop.caja run totalOf '{"order": {"total": 5}}'
  caja ask -f shop.caja generate Order --count 3
  caja ask -f shop.caja --universe data.json universe

'caja ask -f shop.caja help' shows all of their options. An executable from
'caja build' answers the same questions: ./shop describe`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			filePath, _ := cmd.Flags().GetString("file")
			filePath, _, err := resolveProjectContext(filePath)
			if err != nil {
				return err
			}
			if filePath == "" {
				_ = cmd.Help()
				return fmt.Errorf("the --file flag is required to ask a script (or run this from a directory containing %s)", project.ManifestFile)
			}
			if universe, _ := cmd.Flags().GetString("universe"); universe != "" {
				args = append([]string{"--universe", universe}, args...)
			}
			options := ilruntime.Options{Args: args}
			if isWatching, _ := cmd.Flags().GetBool("watch"); isWatching {
				if slices.Contains(args, "-") {
					return fmt.Errorf("standard input can only be read once. Suggestion: use --file for the data with --watch")
				}
				return watchScript(filePath, options, compileOracle)
			}
			module, err := compileOracle(filePath, os.Stdout)
			if err != nil {
				return err
			}
			return runProgram(context.Background(), filePath, []byte(module.String()), options)
		},
	}
	cmd.Flags().StringP("file", "f", "", "File path of the script to ask")
	cmd.Flags().BoolP("watch", "w", false, "Ask again when the script or a module that it imports changes")
	cmd.Flags().String("universe", "", "File path of a universe, to check it: a list for each concept, as JSON")
	// What comes after the question belongs to it, such as --json.
	cmd.Flags().SetInterspersed(false)
	return cmd, nil
}

// compileOracle compiles a script that has domains.
func compileOracle(filePath string, report io.Writer) (*il.Module, error) {
	module, err := compileWith(filePath, report)
	if err != nil {
		return nil, err
	}
	if module.Oracle == "" {
		return nil, fmt.Errorf("%s has no domains to ask about. A domain is a constant with the result of domain(...), from @caja/domain", filePath)
	}
	return module, nil
}
