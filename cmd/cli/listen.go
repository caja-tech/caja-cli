package main

import (
	"caja-cli/internal/file"
	"caja-cli/internal/project"
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"
)

// standardHTTPPort is the well-known default port for plain (non-TLS) HTTP.
// Binding to it typically requires elevated privileges on Unix-like systems
// (ports below 1024 are privileged) — that's expected OS behavior, not
// something this command works around.
const standardHTTPPort = 80

// NewListenCmd creates and returns the 'listen' command: it runs a script as an
// HTTP server, on a port that whoever runs it chooses. The runtime gets that
// port in CAJA_HTTP_PORT, and prefers it over the one that the script passes to
// http.listen.
func NewListenCmd() (*cobra.Command, error) {
	cmd := &cobra.Command{
		Use:   "listen",
		Short: "Run a caja http server script locally",
		Long:  "Run a caja script that uses the http builtin module as a live local server, optionally choosing the port it listens on.",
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

			ext := filepath.Ext(filePath)
			if ext != file.EXTENSION {
				return fmt.Errorf("invalid file type: expected a %s file, but got '%s'", file.EXTENSION, ext)
			}

			port, err := cmd.Flags().GetInt("port")
			if err != nil {
				return fmt.Errorf("failed to retrieve 'port' flag: %w", err)
			}
			if port < 1 || port > 65535 {
				return fmt.Errorf("invalid port %d: must be between 1 and 65535", port)
			}

			options := debugOptions(cmd)
			options.Port = port
			if options.Replay == "" {
				fmt.Printf("Listening on port %d...\n", port)
			}
			return runScript(cmd, filePath, options)
		},
	}

	cmd.Flags().StringP("file", "f", "", "File path of the http server script to run")
	cmd.Flags().IntP("port", "p", standardHTTPPort, "Port for the server to listen on")
	addTraceFlags(cmd)
	addRecordFlags(cmd)
	addWatchFlag(cmd)

	return cmd, nil
}
