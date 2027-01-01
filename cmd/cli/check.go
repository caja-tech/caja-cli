package main

import (
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/project"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// report is what 'caja check' tells about a program, and its form in JSON.
type report struct {
	// Repeatable is set if the program learns nothing from outside.
	Repeatable bool     `json:"repeatable"`
	Effects    []effect `json:"effects"`
}

// effect is a line that does or learns something outside of the program.
type effect struct {
	Name string `json:"effect"`
	// File is relative to the folder of the program.
	File   string `json:"file"`
	Line   int    `json:"line"`
	Source string `json:"source"`
}

// NewCheckCmd creates the 'check' command, which shows what a script does and
// learns outside of itself. It doesn't run the script.
func NewCheckCmd() (*cobra.Command, error) {
	cmd := &cobra.Command{
		Use:   "check",
		Short: "show what a script touches outside of itself, without running it",
		Long: `Show each line of a script, and of the modules it imports, that does or learns
something outside of the script, without running it:

  log       prints something
  time      reads the clock, or waits
  rand      gets random numbers
  fs.read   reads files
  fs.write  writes files
  http      answers or sends requests
  redis     connects to Redis
  mcp       offers tools to agents
  program   ends the script with a failure

It only reports. To run a script that you don't trust, use a container or
another sandbox.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			filePath, _ := cmd.Flags().GetString("file")
			filePath, _, err := resolveProjectContext(filePath)
			if err != nil {
				return err
			}
			if filePath == "" {
				_ = cmd.Help()
				return fmt.Errorf("the --file flag is required to check a script (or run this from a directory containing %s)", project.ManifestFile)
			}
			found, err := check(filePath)
			if err != nil {
				return err
			}
			if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetEscapeHTML(false)
				encoder.SetIndent("", "  ")
				return encoder.Encode(found)
			}
			return found.write(cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringP("file", "f", "", "File path of the script to check")
	cmd.Flags().Bool("json", false, "Write the result as JSON")
	return cmd, nil
}

func check(filePath string) (*report, error) {
	module, err := compile(filePath)
	if err != nil {
		return nil, err
	}
	uses := module.Uses()
	found := &report{Repeatable: il.IsRepeatable(uses), Effects: []effect{}}
	sources := make([][]string, len(module.Files))
	for i, name := range module.Files {
		content, err := os.ReadFile(filepath.Join(filepath.Dir(filePath), filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		sources[i] = strings.Split(string(content), "\n")
	}
	for _, use := range uses {
		source := ""
		if lines := sources[use.File]; use.Line >= 1 && use.Line <= len(lines) {
			source = strings.TrimSpace(lines[use.Line-1])
		}
		found.Effects = append(found.Effects, effect{use.Effect, module.Files[use.File], use.Line, source})
	}
	return found, nil
}

// write shows the report to people.
func (r *report) write(w io.Writer) error {
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	var others []string
	for _, e := range r.Effects {
		_, _ = fmt.Fprintf(table, "%s\t%s:%d\t%s\n", e.Name, e.File, e.Line, e.Source)
		if il.LearnsFromOutside(e.Name) && !slices.Contains(others, e.Name) {
			others = append(others, e.Name)
		}
	}
	if err := table.Flush(); err != nil {
		return err
	}
	if len(r.Effects) > 0 {
		_, _ = fmt.Fprintln(w)
	}
	summary := "It learns nothing from outside, so its result is the same each time."
	if !r.Repeatable {
		summary = "Its result can depend on what is outside: " + strings.Join(others, ", ") + "."
	}
	_, err := fmt.Fprintln(w, summary)
	return err
}
