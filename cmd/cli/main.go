package main

import (
	"caja-cli/internal/ilruntime"
	"errors"
	"fmt"
	"os"
)

var Version = "dev" // Overridden at build time

func main() {
	root, err := NewRootCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	run, err := NewRunCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	lsp, err := NewLspCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	build, err := NewBuildCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	listen, err := NewListenCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	serve, err := NewServeCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	initCmd, err := NewInitCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	start, err := NewStartCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	check, err := NewCheckCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	ask, err := NewAskCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	test, err := NewTestCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	release, err := NewReleaseCmd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	root.AddCommand(run)
	root.AddCommand(test)
	root.AddCommand(ask)
	root.AddCommand(check)
	root.AddCommand(start)
	root.AddCommand(lsp)
	root.AddCommand(build)
	root.AddCommand(release)
	root.AddCommand(listen)
	root.AddCommand(serve)
	root.AddCommand(initCmd)

	if err := root.Execute(); err != nil {
		var exit *ilruntime.ExitError
		if errors.As(err, &exit) {
			os.Exit(exit.Code)
		}
		fmt.Println(err)
		os.Exit(1)
	}
}
