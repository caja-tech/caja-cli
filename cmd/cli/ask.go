package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"

	"caja-cli/internal/ilruntime"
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
  caja ask -f shop.caja mcp
  caja ask -f shop.caja serve --port 8080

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
			// These stay, and always answer from the current code.
			switch args[0] {
			case "mcp":
				return askMCP(filePath, args)
			case "serve":
				return askServe(filePath, args)
			}
			options := ilruntime.Options{Args: args}
			if isWatching, _ := cmd.Flags().GetBool("watch"); isWatching {
				if slices.Contains(args, "-") {
					return fmt.Errorf("standard input can only be read once. Suggestion: use --file for the data with --watch")
				}
				return watchScript(filePath, options, compileOracle)
			}
			program, err := compileOracle(filePath)
			if err != nil {
				return err
			}
			return runProgram(context.Background(), filePath, program, options)
		},
	}
	cmd.Flags().StringP("file", "f", "", "File path of the script to ask")
	cmd.Flags().BoolP("watch", "w", false, "Ask again when the script or a module that it imports changes")
	// What comes after the question belongs to it, such as --json.
	cmd.Flags().SetInterspersed(false)
	return cmd, nil
}

// compileOracle compiles a script that has domains.
func compileOracle(filePath string) ([]byte, error) {
	return compileOracleWith(filePath, os.Stdout)
}

func compileOracleWith(filePath string, report io.Writer) ([]byte, error) {
	module, err := compileWith(filePath, report)
	if err != nil {
		return nil, err
	}
	if module.Oracle == "" {
		return nil, fmt.Errorf("%s has no domains to ask about. A domain is a constant with the result of domain(...), from @caja/domain", filePath)
	}
	return []byte(module.String()), nil
}
