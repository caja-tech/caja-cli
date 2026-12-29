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
	flags.String("trace-file", "", "File to write the trace to, instead of standard error")
	flags.String("trace-only", "", "Only trace what happens in the function with this name")
	flags.String("trace-limit", "", "The highest number of events in the trace (default 10000)")
}

func traceOptions(cmd *cobra.Command) ilruntime.Trace {
	get := func(name string) string {
		value, _ := cmd.Flags().GetString(name)
		return value
	}
	return ilruntime.Trace{
		Format: get("trace"), File: get("trace-file"), Only: get("trace-only"), Limit: get("trace-limit"),
	}
}
