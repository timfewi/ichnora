//go:build (linux && !android) || (darwin && !ios)

// Command ichnora is the single executable: service, CLI and MCP bridge.
package main

import (
	"os"

	"github.com/timfewi/ichnora/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
