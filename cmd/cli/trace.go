package main

import (
	"caja-cli/internal/ilruntime"

	"github.com/spf13/cobra"
)

// addTraceFlags adds the flags that show what a program does. The runtime
// checks their values.
func addTraceFlags(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.String("trace", "", "Show what the program does, as text or as json. It can include private data")
	flags.Lookup("trace").NoOptDefVal = "text"
	flags.String("explain", "", "Show only what led to each logged value and to a failure, as text or as json")
	flags.Lookup("explain").NoOptDefVal = "text"
	flags.String("trace-file", "", "File to write the trace or the explanations to, instead of standard error")
	flags.String("trace-only", "", "Only trace what happens in the function with this name")
	flags.String("trace-limit", "", "The highest number of events (default 10000, or 200000 with --explain)")
}

// addRecordFlags adds the flags that keep what a program learns from outside,
// and that run it with that again.
func addRecordFlags(cmd *cobra.Command) {
	cmd.Flags().String("record", "", "File to keep what the program learns from outside, such as the time and answers from the network. It can include private data")
	cmd.Flags().String("replay", "", "Run with what this file from --record has, and touch nothing outside. Exits with 3 if anything is different")
	cmd.MarkFlagsMutuallyExclusive("record", "replay")
}

// debugOptions returns the options for all flags in this file.
func debugOptions(cmd *cobra.Command) ilruntime.Options {
	record, _ := cmd.Flags().GetString("record")
	replay, _ := cmd.Flags().GetString("replay")
	options := ilruntime.Options{Trace: traceOptions(cmd), Record: record, Replay: replay}
	if after := cmd.ArgsLenAtDash(); after >= 0 {
		options.ProgramOptions = cmd.Flags().Args()[after:]
	}
	return options
}

func traceOptions(cmd *cobra.Command) ilruntime.Trace {
	get := func(name string) string {
		value, _ := cmd.Flags().GetString(name)
		return value
	}
	return ilruntime.Trace{
		Format: get("trace"), Explain: get("explain"), File: get("trace-file"), Only: get("trace-only"), Limit: get("trace-limit"),
	}
}
